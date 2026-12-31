# createEvidence and createCertification ask the object store outside the idempotency transaction (CI-B-032 (a))
- agent, PR: b-content (a2), PR of this batch
- kind: batch (§15 (d): the PR says requests are no longer held up; round trips over real connections)
- commits: before 9c6fc7d → after f5f21ca (the "before" runs: the handler file of 9c6fc7d with the tests of f5f21ca)
- machine: sandbox a2 (24 CPUs; the shared dev PostgreSQL and Redis of the owner's host, other agents' namespaces on them)
- data: own namespace database: 71 396 `claims`, 15 887 `evidences`, 982 `certifications`, 179 203 `idempotency_keys` (left by earlier test runs); each test adds its own rows
- command: `go test -tags integration -count=1 -v -run TestFR_CL_5_EvidenceStoreHangPool_Integration ./internal/claim/` and `-run TestFR_AC_2_CertificationStoreHangPool_Integration ./internal/account/` (the `t.Logf` line); normal path and statements: one throw-away test per package (not committed): 30 sequential requests on the harness pool, the p50, and `testenv.Statements` around one first request and its replay
- runs: hang tests 5 before and 5 after, median of the 5 run medians; normal path 3 after, 3 before, 3 after again (order control), median of the 3 p50

Object store hangs, pool of 2: 2 requests with materials wait in the store, then 6 other requests are sent at once, each with a 5 s deadline. createEvidence: 6 link-only `createEvidence`. createCertification (every request carries materials): 3 replays of an earlier certification and 3 `getMe`.

| | Before | After | Ratio |
|---|---|---|---|
| createEvidence: the 6 that finish | 0 of 6 (all 500 at the deadline) | 6 of 6 (201) | — |
| createEvidence: their time, median of run medians | 5.005 s (the deadline) | 31.5 ms | ≈ 1/160 (bounded by the deadline before) |
| createEvidence: worst max | 5.013 s | 42.8 ms | |
| createCertification: the 6 that finish | 0 of 6 (all 500 at the deadline) | 6 of 6 (3 × 201 replay, 3 × 200) | — |
| createCertification: their time, median of run medians | 5.001 s (the deadline) | 13.2 ms | ≈ 1/380 (bounded by the deadline before) |
| createCertification: worst max | 5.003 s | 16.3 ms | |
| the 2 waiting requests, after the store answers | 201 | 201 | |

Normal path (store answers at once):

| | Before | After (again) | Ratio |
|---|---|---|---|
| createEvidence with a material, p50 (ms) | 10.279 | 11.109 (10.600) | 1.08 (1.03) |
| createEvidence link only, p50 (ms) | 8.920 | 9.920 (9.600) | 1.11 (1.08) |
| createCertification, p50 (ms) | 8.893 | 9.172 (9.595) | 1.03 (1.08) |
| statements per first request: evidence with material / link only / certification | 9 / 8 / 8 | 10 / 9 / 9 | +1 (the `Lookup`) |
| statements per replay: evidence with material / link only / certification | 5 / 4 / 5 | 2 / 1 / 2 | ≈ 0.3 |
| plan (node, index) | `uq_idempotency_keys` (insert conflict) | `uq_idempotency_keys` (the `Lookup` reads by the same expression) | |

- not collected: buffers and rows of the `Lookup` read (a single-row read by the unique index, not timed separately); route timings with `make perf-compare`: neither route is in `perf/config.json`.
- reading: before the change, each request waiting on the store held one pool connection, so 2 of them starved a pool of 2 and every other request on that pool failed at its deadline; after it, only the requests with materials wait. A first request pays one more round trip (the `Lookup`): about +0.3 to +1 ms at p50 here, seen in both "after" sittings for createEvidence, inside run-to-run noise for createCertification. A replay is cheaper (no transaction). The second replay statement is, for an evidence with materials, the read of its material rows to re-sign the links (`ListEvidenceMaterials`), and for a certification the account-status read of the test's `Active` gate; both are the same before and after.
- limits: sandbox run on a shared database; the numbers compare before with after and say nothing about capacity. The hang is simulated by the test object store (it waits until released or the request's context ends).
