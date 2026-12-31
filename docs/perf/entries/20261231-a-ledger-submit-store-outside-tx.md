# Bounty submission asks the object store outside the idempotency transaction (CI-B-032 (a))
- agent, PR: a-ledger (a1), PR of this batch
- kind: batch (§15 (d): the PR says requests are no longer held up; round trips over real connections)
- commits: before f41e88b → after 70d2b2e
- machine: sandbox a1 (24 CPUs, 19 GB shown; the shared dev PostgreSQL and Redis of the owner's host, other agents' namespaces on them)
- data: own namespace database: 76 898 `bounties`, 34 083 `bounty_submissions`, 216 376 `idempotency_keys` (left by earlier test runs); each test adds its own bounties
- command: `go test -tags integration -count=1 -run TestFR_BT_4_SubmitStoreHangPool_Integration ./internal/bounty/ -v` (the `t.Logf` line); normal path and statements: two throw-away tests in the same package (not committed), 30 + 30 sequential submits on a pool of 4, and `testenv.Statements` around one first submit and one replay
- runs: hang test 5 before and 5 after, median of the 5 run medians shown; normal path 3 before and 3 after, median of the 3 p50

Object store hangs, pool of 2: 2 submissions with materials wait in the store, then 6 submissions without materials are sent at once (each with a 5 s deadline).

| | Before | After | Ratio |
|---|---|---|---|
| submissions without materials that finish | 0 of 6 (all 500 at their 5 s deadline) | 6 of 6 (200) | — |
| their time, median of run medians | 5.004 s (the deadline) | 50.4 ms | ≈ 1/100 (bounded by the deadline before) |
| their time, worst max | 5.007 s | 75.0 ms | |
| the 2 with materials, after the store answers | 200 | 200 | |

Normal path (store answers at once):

| | Before | After | Ratio |
|---|---|---|---|
| submit with a material, p50 (ms, median of 3) | 17.192 | 16.955 | 0.99 |
| submit with a source only, p50 (ms, median of 3) | 17.268 | 16.877 | 0.98 |
| statements per first submit (with material / source only) | 15 / 14 | 16 / 15 | +1 (the `Lookup`) |
| statements per replay | 4 (BEGIN, insert attempt, read, COMMIT) | 1 (the `Lookup`) | 0.25 |
| plan (node, index) | `uq_idempotency_keys` (insert conflict) | `uq_idempotency_keys` (the `Lookup` reads by the same expression) | |

- not collected: buffers and rows of the `Lookup` read: it is a single-row read by the unique index, not timed separately; route timings with `make perf-compare`: `submitBountyEvidence` is not in `perf/config.json`.
- reading: before the change a store that hangs held one pool connection per waiting submission, so 2 of them starved the whole pool of 2; after it, only the submissions with materials wait. The extra statement on a first submit does not show in the p50 (differences within run-to-run noise); a replay is cheaper.
- limits: sandbox run on a shared database; the numbers compare before with after and say nothing about capacity. The hang is simulated by the test object store (it waits until released or the request's context ends).
