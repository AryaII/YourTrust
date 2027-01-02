# Phase 1 agent brief — B: accounts, claims, votes and page lookup (milestone M2)

You are **agent a2** (role **B** in `AGENTS.md`). The contracts (OpenAPI, SQL migrations, event schemas, conventions, state machines, feature list) and the Phase 0 skeleton exist. **Your job is the M2 business logic: register and login, claims, evidence, comments, votes, the URL lookup and binding, the hot list, keyword search, and the cache and security baseline.** Do not edit contract files. If a contract is wrong or blocks you, append an entry to `docs/contract-issues.md` and work around it with a stub.

Read first: `AGENTS.md` (§0 priority order, §1 loop, §3 ownership, §4 dependencies, §6 definition of done, §8, §9, §10), `docs/conventions.md` (§4 errors, §5 pagination, §6 idempotency, §7 authentication, §11 testing, §13 dev namespaces), `docs/journal/README.md`, `db/schema-overview.md`, `events/README.md`, `events/topics.yaml`, `testdata/url_normalize.json` (the URL normalisation rules; CI-035 says B implements against this file), and in `docs/spec/prd-v1.4.md`: 3.1, 3.2, 3.7 (FR-AC-1, FR-AC-8), 8, 9, 11.3, 13.1, 13.2, 13.3. In `docs/spec/architecture.md`: 6 (Redis), 9.6 (page lookup), 11.1 (security), 11.3 (degradation). Also the M2 rows of `docs/spec/milestone-plan.md` (milestone table and interview-points table); its header lists two rules that are stale. Where documents disagree, follow `AGENTS.md` §0; the contract files rank above PRD and plan text.

## Update (owner, 2027-01-02, 3): #311 is merged (FR-MD-1 and FR-MD-3 pass); CI-B-037 waits for the owner — one investigation meanwhile
CI-B-037 has ten points and the owner has not decided them yet; `contactModerators` and `createAppeal` wait on point (1), so PR 2 of the update below does not start. The decisions and the migration they need (the text of an inquiry and of an appeal, `idx_tickets_creator`) come in the owner's next contract patch. Contract 50 (a1's admin foundation) is merged with this update; your admin routes wait for a1's PR 2, whose report will show the calls you need.
1. One investigation now, in your own modules. In the owner's load runs of 2027-01-02 the queries `HotClaims`, `HotInputs` and `VoteActivity` each ran about 68 480 times, about the number of writes of S2 and S3 together (`docs/perf/entries/20270102-d-ai-nfr-perf-owner-runs.md`). Read the code and say in the report which call path runs them once per write and whether the hot list needs that. If a cheaper way gives the same answers the contract describes (for example recomputing on the `hot.recompute_seconds` schedule only), change it and give before-and-after numbers as `docs/conventions.md` §15 asks; if the behaviour would change, do not change it: write the options into a contract issue. No feature flip.
2. In the same report: which parts of FR-MD-4 and FR-MD-5 can be built and tested before the admin routes exist, once CI-B-037 (1) is decided, so the next update can name them.

## Update (owner, 2027-01-02, 2): #306 is merged; your eleven postponed features are restored — the user side first, the admin side after a1's sign-in
Owner decision of 2027-01-02: the eleven postponed features of B are back in scope (deferred row 13): FR-MD-1, FR-MD-3, FR-MD-4, FR-MD-5, FR-MD-6, FR-AD-1, FR-AD-2, FR-AD-3, FR-AD-4, FR-AD-5, FR-AD-9. This replaces item 3 of the update below.
Facts from the host: the owner ran the three load scenarios twice with #306 on main (2027-01-02, 13:23 and 16:01). `lookupClaims` answered 503 zero times in both runs (61 in the third rerun), P99 11.9 and 9.6 ms, and the server logged no ERROR line.
The order is fixed; one PR per batch, the usual batch sizes:
1. **PR 1 — the user side, which needs no admin sign-in**: FR-MD-1 (`createReport`), FR-MD-3 and FR-MD-6 (`listMyTickets`, `contactModerators`). Build to the contract and PRD 3.6. a4 builds the pages against the mock server at the same time, so the shape of these operations does not change in your PR: a gap is a `CI-B-*` entry.
2. **PR 2**: FR-MD-5, the user half (`createAppeal`), and of FR-MD-4 what needs no admin route (the penalty table and the functions that apply a penalty and undo it after a successful appeal, with their tests). At most two items: they move reputation. If a part cannot be built or tested without the admin side, leave it and say so.
3. **After a1's admin sign-in and roles are on main** (PR 2 of CI-A-038; an owner update will say so): FR-AD-1 and FR-AD-2 (`adminListTickets` to `adminResolveTicket`, `adminViewReporter`), then the admin half of FR-MD-4 and FR-MD-5, then FR-AD-3 and FR-AD-9, then FR-AD-4 and FR-AD-5. Do not build an admin sign-in, a role table or a test-only way in of your own: the gate is a1's `AdminOp` (#299). The approvals operations are a1's now (CI-A-035); FR-AD-3 uses them.
A feature flips when the tests of its own layer pass (AGENTS.md §6); FR-MD-4 and FR-MD-5 do not flip before their admin half is built. In the report of PR 1, list what the admin-side items need from a1's sign-in and from the contract (tables, columns, operations, state-machine steps), so the owner can put it into a contract patch before you get there. FR-MD-2 (the AI pre-screen, D) is restored too and a3 plans it first; until it is built, answer without a suggestion where the contract shows one.

## Update (owner, 2027-01-02): #296 is merged and the third S1 rerun passed; CI-B-036 is decided — one change in lookup
The owner's third S1 rerun (2027-01-02 01:29, main `62bb4c5`, large seed, skewed pick): every threshold passed. `lookupClaims` 674 313 requests, 61 answered 503, P99 11.3 ms; `getClaim` P99 4.7 ms; `getHotClaims` 3.7 ms; `searchClaims` 7.9 ms; 0 dropped iterations; `claim_page` hit rate 93.20 %; `SimilarClaims` 5 294 calls with a mean of 101.6 ms; pool acquired up to 5. Your fix holds on the host. The limit you named stays on record (CI-O-016, `docs/deferred.md` row 63): S1's misses are nearly all answered from the 60 s cache.
1. **CI-B-036 (1)**: `LookupResponse.similar_unavailable` is in the contract. When the gate is full or the similarity query times out, answer 200: `exact` as usual, `candidates` empty, `similar_unavailable=true`, `result_type` from the exact match (`exact` if there is one, else `none`), `can_create` unchanged. No 503 from this path any more; a lookup that cannot read the bound claims at all still answers 503. Do not cache an answer with the flag set as a negative result. Tests for the gate-full and the timeout case, and a run like your pressure test with the status counts.
2. CI-B-036 (2): accepted. (3): not now, row 63. (4): a1 changes the log level. (5): the gate stays at 4.
3. After this there is no task for B in scope: the 11 postponed features of your module stay postponed until the owner restores them. Say in your report which of them you could start without the admin sign-in (a1 builds it), in what order, and what each needs from the contract.
No feature flips.

## Update (owner, 2027-01-01, 2): #285 and #287 are merged; the second S1 rerun did not pass — the lookup miss now fills the pool (NFR-PERF)
If the owner already pasted this task into your window and you started, carry on; this is the same text.

The owner's S1 rerun on the host, 2027-01-01 20:41, main `0ae159e` (#281, #282, #285, #287, #289 in), large seed (100 500 claims), `full` profile, 750 s. Six thresholds failed.

| route | requests | errors | P50 ms | P99 ms |
|---|---|---|---|---|
| lookupClaims | 386 140 | 340 124 (503) | 2001 | 2010 |
| getClaim | 193 973 | 0 | 1543 | 4064 |
| getHotClaims | 116 030 | 0 | 1406 | 2145 |
| searchClaims | 77 016 | 39 065 (503) | 1006 | 2032 |

Dropped iterations 576 840. Pool acquired up to 24 of 24. Server CPU 2.1 cores. `claim_page` hit rate 13 to 15 %, `claim_counts` 92 to 95 %.
`pg_stat_statements` by total time: `SimilarClaims` 17 645 calls, mean 190.6 ms, 3 362 s in total; `ClaimSummariesByIDs` 282 661 × 0.29 ms (82 s); everything else below 30 s. `SetSimilarityThreshold` ran 140 157 times, so about 122 000 `SimilarClaims` were started and did not complete (inference: cancelled at the 2 s lookup timeout). `SearchClaims` is not in the list and "primary failed" was logged 0 times: your fix of the search fallback holds on the host. "claim search: reading the rows of the hits failed" was logged 11 134 times. Log lines at level error: 200 653. Three statements ran 12 times each and read about 100 000 rows every time: `ReviewEntryCandidates` (mean 2.4 s), `HotInputs` (1.4 s), `VoteActivity` (0.7 s).

Reading (an inference, yours to confirm or refute): the lookup miss now fills the pool. S1 offers 600 lookup misses a second at the hold (weight 30 of 100); each runs `SimilarClaims`, 190 ms on 100 000 claims; 24 connections can finish at most about 126 a second, and 23.5 a second were finished. Every other read then waits for a connection.
1. **Measure first**, at this size: `SimilarClaims` alone and under 24 concurrent callers, `EXPLAIN (ANALYZE, BUFFERS)`, how many chunks a lookup sends.
2. **Protect the other routes**: a limit on concurrent similarity queries, below the pool, as for the search fallback (#281). Say what a refused lookup answers. If that needs a contract change (for example 200 without candidates and a flag, instead of 503), write a CI-B entry and do not build that part.
3. **Then the cost itself**: what would bring one lookup miss near the 200 ms P99 target at 600 a second on this machine, and what cannot. Options with numbers: fewer or shorter chunks, a GiST index with a nearest-neighbour order, Elasticsearch for the similar step, a short cache of the result. Build what needs no contract change and no new dependency; entries for the rest.
4. The 503 of a refused or timed-out request is logged at level error (200 653 lines in 12 minutes). Propose the level, with A.
5. The three once-a-minute statements above are not today's bottleneck; say in the PR what each one is and whether it grows with the number of claims (architecture 13.4 expects the hot list to become incremental). No change needed in this batch.
Before-and-after numbers as `docs/conventions.md` §15 asks. No feature flips.

## Update (owner, 2027-01-01): #281 is merged; CI-B-035 is decided — one change in search, then the refresh grace time
1. CI-B-035 (1): a full or timed-out fallback answers **503 `SERVICE_UNAVAILABLE`** with `Retry-After: 1`, not 429. 503 is a common code now (CI-A-034 (1), `docs/conventions.md` §4), so `searchClaims` declares nothing new. Change `ErrSearchBusy` and its tests; 429 stays for the rate limit only.
2. CI-B-035 (2): not now; row 62 of `docs/deferred.md`.
3. Then the refresh grace time (CI-O-014) as in the update below, if it is not sent yet. The two may share one PR.
4. The owner reruns S1 on the host with #281 and #282; the result comes in the next update. No feature flips.

## Update (owner, 2026-12-31, 3): two PRs — first the search fallback that took S1 down (CI-O-016), then the refresh grace time (CI-O-014)
CI-B-034 is decided: the texts change (`logout`'s description, `docs/conventions.md` §7), your code stays. Nothing to do.

**PR 1: the search fallback (this blocks NFR-PERF, the last open feature).** The owner's retest on the large seed (100 500 claims): S1 failed. `pg_stat_statements`: `SearchClaims` 14 456 calls at 636 ms on average, `CountSearchClaims` 14 456 calls at 532 ms, together about 96 % of the time of the 15 statements listed; 14 456 of the 17 861 search requests went to PostgreSQL. All 24 pool connections were acquired for the whole run, and the other read routes waited for one (`lookupClaims` 503 at its 2 s, `getClaim` 500). CI-O-016 has all numbers. What the code says: `ESSearcher` has 500 ms for ES and the reading of the rows together; above it `FallbackSearcher` trips the breaker and every search goes to pg_trgm for 10 s; one pg_trgm search at this size holds a connection for about 1.17 s; S1 offers about 200 searches a second and 24 connections serve about 20. With the pool full, the row reading of an ES search times out as well, so the breaker never closes again.
1. **Measure first** (your namespace has enough claims; say how many): both statements with `EXPLAIN (ANALYZE, BUFFERS)` for a common word and a rare one; the time of an ES search and of its row reading, separately.
2. **The fallback must not be able to take the pool:** bound how many searches may be in the fallback at one time (a small number, far below the pool size) and the time of each fallback statement. When the bound is reached, the request fails fast. Use what the contract already gives `searchClaims` for that; if it gives nothing that fits, write a `CI-B` entry with your proposal and build the rest.
3. **Do not open the fallback for the wrong reason:** a slow or failed reading of the rows from PostgreSQL is not Elasticsearch failing. Look at which errors trip the breaker (a deadline that passes while the rows are read does today), and keep the breaker for failures of ES itself.
4. **Make the fallback cheaper if the plans show how** (an index that is not used, the count costing as much as the page). E36 says the page still answers and is sorted by similarity; stay inside it, or write the entry.
5. **What tripped it first is not known.** If your measurements show it (ES slower than 500 ms on common words at this size, or the row reading), say so; if not, say what the owner should look at in the server log of the next run (the line `claim search: primary failed, using PostgreSQL` carries the error).
6. Before-and-after numbers in a perf entry (§15), with a test that keeps other routes answering while searches are slow (a small pool, as your hang tests do). No feature flips: the owner runs S1 again.

**PR 2: a refresh token is accepted again within 10 seconds after a refresh first used it** (CI-O-014; `docs/conventions.md` §7, `refreshToken`'s description). Why: when a refresh is sent and its answer never reaches the client (a reload or a closed page while it loads, a dropped connection), the server has spent the token and the client still holds it; the next refresh is 401 and the user is signed out.
1. First a test that fails today: a refresh whose answer the client never uses, then a second refresh with the same token → today 401, wanted 200 with a new pair. Both modes; in cookie mode the second answer sets the cookie.
2. The change: the denylist must tell "used by a refresh at time T" from "revoked by logout". Used by a refresh and `now - T <= 10 s`: issue a new pair again. Later, or revoked by logout: 401 as today (cookie mode does not clear the cookie on it, CI-B-033 (4)). The 10 seconds are a named constant in your code, not a configuration parameter.
3. Tests: at 10 s it still passes and just after it does not (the test clock); a token revoked by logout is refused at once, also within 10 s of an earlier refresh; two refreshes at the same moment both succeed now (the test of CI-B-033 (4) that expects one 401 changes: say so in the PR); a banned user is refused in the grace time too.
4. A request the client gave up on: look at what happens when the request's context is cancelled between spending the token and issuing the pair, and say in the PR what you found.
5. README of the module, the comment of `Refresh`. No feature flips.

## Update (owner, 2026-12-31, 2): CI-B-033 is decided; one small PR after PR B
(2) and (4) are confirmed as you built them. (1) and (3) change, with one rule for both: **`logout` always revokes the access token of the request and answers 200.** The caller is known from the access token, so a missing refresh token is no reason to do nothing.
1. `logout` without `X-YT-Client: web` and with an empty body or an empty `refresh_token`: 200, the access token is revoked, the cookie is neither read nor touched (CI-043 as before; the extension does not change).
2. `logout` with the header but without a cookie: 200, the access token is revoked, the answer carries the clearing header.
3. `logout` with the header and a cookie, or with a non-empty body token: as you built it. A 503 still keeps the cookie.
4. `refreshToken` does not change: cookie mode without the header or without a cookie answers 401.
5. Tests for 1 and 2 (the access token is refused afterwards; `TestFR_AC_1_Logout_Integration` goes back to 200), the `logout` comment in `handlers.go`, the account README. The contract text is in `logout`'s description and `docs/conventions.md` §7. One PR after PR B, no feature flips.

## Update (owner, 2026-12-31): your queue — three items the owner decided to do now (CI-O-012), CI-B-032, and the transition counters
The cache counters of the update of 2026-12-29 come first if they are not merged yet. Then two PRs.

**PR A (can start now): logout, the refresh cookie on the server, the transition counters.**
1. **Logout is not rate limited** (CI-O-012 (1), row 21 of `docs/deferred.md`): give `logout` a verifier without the per-user limit; every other check stays. A test: a user whose bucket is full can still log out, and the token is revoked.
2. **The refresh token by cookie, server side** (CI-O-012 (2); the rules are in `docs/conventions.md` §7 and in the descriptions of `login`, `register`, `refreshToken`, `logout`). The generated types do not change: `refresh_token` stays a required string and the empty string means "in the cookie". Build both modes so that today's website and the extension keep working until a4 switches the website:
   - `login`, `register` with `X-YT-Client: web`: set the cookie `yt_rt` (`HttpOnly`, `Secure`, `SameSite=Strict`, `Path=/api/v1/auth`, `Max-Age` = the refresh lifetime) and return `refresh_token: ""`. Without the header or with `plugin`: as today, no cookie.
   - `refreshToken`, `logout`: a non-empty `refresh_token` in the body is body mode and the cookie is not read. Empty or no body is cookie mode: the header `X-YT-Client: web` is required (401 `UNAUTHENTICATED` without it, and without a cookie), the cookie is rotated on a successful refresh, and cleared on logout and on a refused refresh.
   - A token that came by cookie is never written into a response body or a log line. Rotation, the denylist, bans and reuse handling stay as they are in both modes.
   - Tests for each line above, and these: a cookie-mode refresh without the header is refused; a request that carries both a non-empty body token and a cookie uses the body and leaves the cookie alone; the `Set-Cookie` attributes are exactly the five listed; a banned user's cookie-mode refresh clears the cookie.
   - `Secure` with `https://localhost` works in the browser; say in the PR how your tests and the dev server over plain HTTP deal with it, and do not weaken the attribute outside tests.
3. **Transition counters** (CI-A-033, `docs/conventions.md` §8): call `metrics.StateTransitionFailure` for the 409 `ILLEGAL_STATE_TRANSITION` refusals of the claim and review machines, where a trigger has one target state. Same exclusions as a1's.

**PR B (after a1's PR with `idempotency.Lookup` is merged): CI-B-032 and the clean-up job.**
4. **CI-B-032 (a), your two sites**: `createEvidence` and `createCertification` call `Lookup`, verify the materials outside any transaction, then `Run`, in the order a1's README gives. For each site first a test that fails today (a small pool, an object store that blocks, requests without materials must still finish), then the change, with before-and-after numbers by §15. Row 4 closes with this PR.
5. **The clean-up job for unused uploads** (CI-O-012 (3), row 5): an hourly job in the worker. It lists the objects under `evidence/` and `certification/`, and deletes an object only when its last modification is older than 24 hours and no record refers to its key: your claim evidence materials, `material_keys` of certifications, and bounty submission materials through the function a1 exports. If any of the three reference queries fails, the run deletes nothing. One instance at a time, a cap per run, both numbers as constants; one counter for deleted objects (labels from a closed set: the prefix); the log holds counts, never keys of other users' files beyond what an operator needs to trace one deletion. Tests: a referenced old object stays; an unreferenced old one goes; an unreferenced young one stays; a failing reference query deletes nothing; two runs at once do not both delete.
No feature flips in either PR. Each one lists what it could not verify in the sandbox.

## Update (owner, 2026-12-30, 2): CI-B-031 is decided; a small batch while the metrics package is on its way
1. **CI-B-031** is decided as you built it: submission materials stay `evidence/`; "each key at most once" means once within one request, and a rejected user may reuse an earlier certification material. Nothing to change.
2. **Row 56 (a) of `docs/deferred.md`, the preparation.** `server/internal/account/certify_integration_test.go` still selects `material_ref` and asserts it is NULL. Remove the column from that select and the assertion, so that the owner's next migration can drop the column without turning main red. Search your modules and tests for any other reader of the column and say in the PR that there is none.
3. **Row 56 (b), the same PR.** The owner's next migration also adds the partial unique index `(user_id, type, coalesce(domain::text, '')) WHERE status IN ('pending','approved')`. Check every test and seed that inserts into `certifications`: none may insert two `pending` or `approved` rows with the same user, type and domain. Fix the data where one does and list the places in the PR. Keep your per-user lock; the index is the backstop.
4. **Row 4 of `docs/deferred.md` (`createEvidence` calls MinIO inside the database transaction): check, do not assume.** A comment in `server/internal/claim/evidence.go` says the materials are verified before the claim row is locked. Read the code path of `createEvidence` and of the bounty submission and report in the PR: is any object-storage call still made while a transaction is open or a row lock is held? If none, name the function and the PR that moved it, and the owner closes the row. If one is left, do not fix it in this PR: log a contract issue with the call site.
5. **Then, when a1's `platform/metrics` is on main:** the cache counters of the update of 2026-12-29, 6 below. That update still holds.
One PR for items 2 to 4, a small one. No feature flips.

## Update (owner, 2026-12-30): CI-B-030 is decided — build `createCertification` and flip FR-AC-2
Read the decision in `docs/contract-issues.md` first; three points differ from your proposal ((1) two steps, (3) no ticket, (4) no index yet). One PR, an ordinary feature.
1. **The request.** `POST /api/v1/certifications` creates a `pending` row. `domain` is required when `type=domain` and must be absent otherwise: 400 `VALIDATION_FAILED` with the field. The caller already has a `pending` or `approved` row with the same `(type, domain)`: 409 `CERTIFICATION_EXISTS`, message 「你已有相同的认证申请或认证」. A `rejected` row does not block a new request. 422 is not used.
2. **Materials.** `material_keys` (1 to 5) go into the new column `certifications.material_keys` (migration 0021); do not write `material_ref` any more, and take it out of the test that still inserts it. `PresignRequest.purpose`: `evidence` (the default) or `certification`, another value 400; a certification key is `certification/<user_id>/<ulid>`. `createCertification` accepts only the caller's own `certification/` keys, verified like the materials of `createEvidence` (the object exists, size, mime), each key at most once; `createEvidence` accepts `evidence/` keys only; a download link is signed for `evidence/` only. Say in the PR which module holds the shared check, and tell a1 through a `CI-B-*` entry if the bounty submission needs the same prefix rule.
3. **`detail`.** AES-256-GCM with the standard library; stored as one version byte, the random nonce, the ciphertext; an empty or absent `detail` is NULL. The key is `YT_CERT_DETAIL_KEY` (32 bytes, base64). **You add this one field to `platform/config` yourself** (an exception to module ownership, CI-B-030 (2)): empty with `YT_ENV` dev or ci → a fixed development key that is a constant in the code, with one WARN at start; empty or not 32 bytes in any other environment → the process refuses to start. The key and the plain text never reach a log line, an error or a response; a test reads the log of one request.
4. **No ticket.** `ticket_id` stays NULL. Keep the seam arbitration has (`arbitration.NoTickets{}`): a small interface in your module with a no-op implementation, so that the back office can plug in later. No domain event.
5. **Two requests at once.** Not a unique index for now (it would break `TestFR_AC_7_PublicProfile_Integration`, which inserts two approved rows of the same type and domain). Serialise per user inside the transaction (a lock on the user's row or an advisory lock: your call, with the reason), then check, then insert; a test fires two identical requests together: one 201, one 409, one row. Change the data of that FR-AC-7 test so that no user has two live rows of the same type and domain: the owner adds the index as a backstop afterwards (row 56 of `docs/deferred.md`).
6. Idempotency as every state-changing POST (the same key returns the same row). Then `make test-fr FR=FR-AC-2` and flip.
After that: the cache counters, once a1's `platform/metrics` is on main (the update below).

## Update (owner, 2026-12-29, 6): CI-B-029 is decided; the lookup miss at 100 000 claims; cache counters after a1's metrics package (CI-O-010)
**CI-B-029**: both proposals are accepted and both are a3's work (evidence in the large seed; `make perf-compare` without the order bias). §15 of `docs/conventions.md` now asks every route comparison for one same-commit control, as your entry of 2026-12-29 did. Nothing for you to change.
**The lookup miss at 100 000 claims (NFR-PERF).** a3 ran the read mix on the large seed after your #235 (`perf/README.md`, "What 100 000 claims show"; its sandbox, 200 QPS, one run): the lookup miss is at P50 187 ms and **P99 374 ms**, the one route left over the 200 ms target; every other route is under 60 ms. The owner's retest runs on the large seed, so this route decides NFR-PERF. Your entry `20261229-b-content-similar-claims-query.md` already says where the time goes at that size: the `similarity()` recheck of about 20 000 candidates. Make the similar step read fewer candidates, or run less often: your call, with the reason (for example an index-ordered nearest-neighbour query with a `LIMIT`, a higher threshold, a short-lived answer for a miss). Do not change what a user sees without a `CI-B-*` entry first. Numbers as §15 asks: `make perf-queries` at 100 000 claims, and the route under `make perf-compare` with a same-commit control.
Your order: `PublicProfile.service_rating` (a1's `bounty.ServiceRatingOf` is on main since #237), the lookup miss above, the rest of FR-AC-2, then, **after a1's `platform/metrics` is on main** (not before): call `metrics.CacheResult(cache, hit)` at every cache read in your modules (claim, lookup, vote, account, review), with one fixed name per cache, listed in the module README. One hit and one miss per cache in a test. No before-and-after entry is needed for a counter; if a1's entry shows that the counter costs something measurable, say so.

## Update (owner, 2026-12-29, 5): the baseline passed on the host — the reason for item 1 below changes (CI-O-009 (5))
The owner ran the k6 scenarios on the host at `59a51e9` (`docs/perf/entries/20261229-owner-baseline.md`): the read scenario passed at 2 000 QPS, P99 at most 5.0 ms. So the two sequential scans are **not** "the reason the read scenario fails", as item 1 of the update below says. That run had only 500 claims, where a sequential scan costs nothing. Item 1 stays, with this reason: the scans get slow as the tables grow. Show it with `make perf-queries` on many rows (100 000, the size of the existing entries), before and after, and say from what size each fix matters. If a scan turns out not to matter at 100 000 rows either, say so and leave the statement alone: "no gain" is a result. The order of the update below is unchanged.

## Update (owner, 2026-12-29, 4): CI-D-017 is decided — two sequential scans are your next item (NFR-PERF)
One PR, in this order.
1. **The two sequential scans a3 found** (CI-D-017 (4); the most likely reason the read scenario fails at 2 000 QPS, and NFR-PERF is P1). In a3's trial runs `evidences` had about 1.5 sequential scans per claim detail of a logged-in user, and `claims` about one per lookup miss. Find the statement behind each (`make perf-compare` prints `seq_scan` per table; `EXPLAIN` the statements of the two handlers), fix it (an index, a rewritten statement, or the result of a miss kept for a short time: your call, say why), and bring before-and-after numbers as `docs/conventions.md` §15 asks: a script in your module's `testdata/` in the shape `make perf-queries` reads, one entry per fix in `docs/perf/entries/`, and the two routes under `make perf-compare`. If the cause is not what a3 guessed, say what it is.
2. **The test against N+1 on the favourites list** (the update below): a1's helper is on main, `testenv.Statements(t, fn)`.
3. **CI-D-017 (1)**: the markers a3's tool needs in `explain_my_claims.sql` and `explain_reopen_candidates.sql` (the entry lists them).
4. **CI-D-017 (7)**, small: the comment of `TestNfrSec_SQLIsParameterised` says "every non-test Go file of the server" but the test scans `internal/` and `cmd/`, the code of the two shipped binaries; make the comment state that scope and that `server/tools/` holds development tools that never ship. Do not change what the test scans.
5. `PublicProfile.service_rating` (CI-O-008) is new in the contract: a1 exports a function that returns it for a user id with FR-BT-8; add it to the profile when that function is on main, not before.
Then the rest of FR-AC-2.

## Update (owner, 2026-12-29, 3): one test against N+1 on the favourites list (CI-O-007 (3))
Small, after a1's PR with the statement counter in `platform/testenv` is on main: an integration test of `listFavourites` that runs it for a page with 1 bounty row and for a page with 50, and asserts that both send the same number of statements. It is the regression test for CI-B-027 (the per-row lookup that `bounty.ClaimIDsOf` replaced): compare the two counts, do not assert an absolute number. If another list of yours fills a field per row from another module, name it in the PR; do not add tests for them yet.

## Update (owner, 2026-12-29, 2): before-and-after numbers are part of "done" (CI-O-006)
`docs/conventions.md` §15 and one new bullet in `AGENTS.md` §6: a PR that adds or changes an index, a query on a loaded route, a batch or a cache, or that says something got faster, carries before-and-after numbers in its description and in one file under `docs/perf/entries/`. You did this for migrations 0014 and 0016; the rule makes it standing and gives it one format. a3 builds `make perf-queries` and `make perf-compare`; until they are on main, measure as you did then.
Small, with your next PR: copy your existing measurements into entries (the template is in `docs/perf/README.md`; keep the day each was measured, and name the script): the reopen scan (migration 0014, `explain_reopen_candidates.sql`), `idx_claims_creator` (migration 0016, `explain_my_claims.sql`), and `idx_notifications_user_read` (your README has the "after" only: write "before: not collected"; a3 measures it with the tool). The favourites list (`bounty.ClaimIDsOf`, CI-B-027) is measured by a3.

## Update (owner, 2026-12-29): CI-B-028 and CI-A-030 (2) are decided — what is left of FR-AC-5
1. (1) `arbitration.statement_requested` is in the contract. (2) `events/topics.yaml`: `notifier-claims` now lists `review.arbitration_status_changed`; on `to_status=awaiting_statements` notify `arbitrator_ids` (`arbitration.assigned`) and the dissenter (`arbitration.statement_requested`); add it to `EventsOf`. (4) When a reviewer is replaced, write a `notification.requested` (`type=review.assigned`) on the same transaction; the writer makes the text from the template. These two need nothing from a1: do them now.
2. (3) After a1's PR (it exports `bounty.PartiesOf` for any state and fills the optional `taker_id` of `bounty.status_changed`): notify the poster for `no_taker`, `reopened` and `ai_failed`, and the taker of the event for `precheck_failed` (use the event's `taker_id`, never the taker read at consume time; skip when it is absent).
3. (5) `python` left `FR-AC-5.test_pattern`. Flip FR-AC-5 when 1 and 2 are merged and a4's page shows them. The producer of "moderation result" comes with the moderation module (`docs/deferred.md` row 47); say so in the evidence.
4. **CI-A-030 (2).** Export a read-only `claim.VerifyFacts(ctx, q, claimID) (title string, evidenceHash string, err error)` in `claim/api.go` (the hash from the function `getClaimEvidenceSnapshot` uses; on the caller's transaction or the pool; no lock). A small item, in your next PR, so that a1 can delete its temporary reads.
5. Still open from the update below: `PendingCounts` (a1 merged the split in #219): fill `pending_as_arbitrator` and `pending_as_party`.

## Update (owner, 2026-12-28, 6): CI-B-027 and CI-C-017 (5) are decided
Small items, with your next PR.
1. **CI-B-027.** a1 exported `bounty.ClaimIDsOf(ctx, q, bountyIDs)` in #214 (any state, read-only, no lock). Change `BountyClaims` in `cmd/api/claim_bounties.go` to one call of it (no `TakerOf` per row): every bounty row of `listFavourites` gets its `title`, the ones without a taker included. Add a test with an `open` bounty that nobody took. The rule for a folded claim's title stays as built.
2. **CI-C-017 (5).** `UserMe` has `pending_as_arbitrator` and `pending_as_party` now; `pending_arbitrations` stays their sum. When a1's `PendingCount` returns the two numbers, change `PendingArbitrations` in `account/api.go` to return both and fill the three fields; if arbitration is not wired or its read fails, all three are absent, as today.

## Update (owner, 2026-12-28, 5): CI-O-005 — `getRoleEligibility`, and two PRD conditions postponed
1. **`getRoleEligibility`** (`GET /api/v1/settings/eligibility`, `RoleEligibility`), a small item with your next PR. For each role return every condition the switch checks, with `met`, `required`, `current` (and `domain` for `reputation`: the caller's best domain): `reviewer` → `reputation`; `arbitrator` → `reviewer`, `reputation`, `reviews`. Use the code the switches use (one function that computes the conditions; the switch refuses when one is not met and builds `details.gaps` from the same list), so the two can never disagree: add a test that says so. Read-only, no lock. An AI account: both `eligible=false`.
2. **Not built, on purpose:** the PRD's two further conditions for a reviewer (real-name certification; no removed content or restriction in the last 30 days) wait for certification review and moderation (`docs/deferred.md` row 46). Do not add them. The owner should have seen this gap when confirming CI-B-024; next time a rule of the PRD is left out, say so in the entry.

## Update (owner, 2026-12-28, 4): CI-B-026 and CI-C-016 are decided — notifications and "my certifications"
1. **CI-B-026.** (1) Option (a): migration 0017 adds `review_panels.dissent_upheld_at`; `FlipVerdict` writes it on its transaction, and `previousRound` then reads every round from the panels (the ledger fallback stays only for panels with `verdict_seq` NULL). `overturn_evidence_author` keeps the panel's close as its time. (2) Confirmed as built, the asymmetry included. Small item.
2. **FR-AC-5, the notification module** (CI-C-016 (4)(5)); an ordinary feature, your main work of the next batch. Types are `<category>.<event>`: `bounty.status_changed`, `claim.status_changed`, `review.assigned`, `arbitration.assigned`, `moderation.result`, `certification.result`. The consumer of `notification.requested` stores a row; `title`, `body` (Chinese plain text, body at most 200 characters) and `link` (`{kind, id}`) live in `notifications.payload` and are served as the top-level fields of `Notification` (no migration). The text is written where the row is made, from a table of templates in your module keyed by type, never by the client. `listNotifications` takes `unread_only`; `UserMe.unread_notifications` is the caller's unread count (served by `idx_notifications_user_read`: show the plan). Which producer emits which type: write the list in your PR; for an event of another module (a bounty or an arbitration changed), consume its domain event and make the notification yourself: do not ask a1 to emit `notification.requested`. Start with the three kinds of FR-AC-5's acceptance: a status change, an assignment (reviewer, arbitrator), a moderation result.
3. **FR-AC-2**: `listMyCertifications` (`GET /api/v1/certifications`, the caller's requests in every status, newest first). `presignUpload` serves certification materials too (visible to moderators only).

## Update (owner, 2026-12-28, 3): CI-B-023, CI-B-024, CI-B-025 are decided; FR-AC-7 can be finished
All confirmed as built; the descriptions are in the contract. What changes for you, one PR (small items), after the follow-up PR of the update below (panel round, excluded reviewers, index plan, `url_hash`):
1. **FR-AC-7**: `listMyClaims` (`GET /api/v1/me/claims`, the caller's own claims, folded ones included, newest first; migration 0016 adds `idx_claims_creator (creator_id, status, created_at DESC)`: show the plan of `claims_count` and of the list before and after). `UserMe.pending_arbitrations` from a1's read-only function (an interface in your `api.go`, adapter in `cmd/api`; until a1's function is on main return nothing for it). `PublicProfile.certification_details` (`{type, domain}`): fill it, and keep filling the deprecated `certifications` until the owner deletes it (`docs/deferred.md` row 42). Flip FR-AC-7 when a4's profile page uses them and a1's `listMyArbitrations` is merged.
2. `FavouritePage` rows get `title` (CI-B-023 (4)): the claim's title, or the title of the bounty's claim (through a1's interface, not by reading `bounties`).
3. From CI-A-027: export the two read-only functions a1 asked for in `review/api.go` (the claim's newest closed panel; the panel's facts without a lock), and add `acceptedAt` to `ResumeObservation` and `FlipVerdict` with the C5 branch of CI-B-020 (6).
`python` left the `test_pattern` of FR-CL-7, FR-AC-6 and FR-AC-7.

## Update (owner, 2026-12-28): CI-B-021 and CI-B-022 are decided; one follow-up PR, then the small items
CI-B-021: (1)(2)(3)(5)(6)(7) confirmed as built and written into `docs/state-machines.md`. Three changes, one PR:
1. (4) Migration 0014 adds `review_panels.verdict_seq` and `closed_at` (the sqlc files of `reviewdb` are regenerated in the owner's PR). Write both (a panel takes the claim's `verdict_seq` when it opens; `closed_at` when it closes) and read the previous round's deciding panel, its verdict and its cut-off from the panels instead of from `reputation_events`. Old panels have `verdict_seq` NULL: keep the present reading as the fallback for them and say so in the README.
2. (8) The members of the previous round's deciding panel are left out of the draw of the next round (C5 and C6); with fewer than 3 eligible reviewers nothing is written and the scan tries again.
3. (9) Migration 0014 adds `idx_claims_final_due (due_at, id) WHERE verdict_state = 'final' AND status = 'normal'`. Put the plan of `ReopenCandidates` before and after into the PR (EXPLAIN ANALYZE on a table with enough final claims, as a1 did for the bounty list in #168); if the OR keeps the planner off the two partial indexes, split the query into its provisional and final halves.
CI-B-022: `JudgeRequest.url_hash` (optional) is in the contract: validate it (64 lower-case hex, else 400) and pass it to ai-service as is; the description now holds your mapping and 3 s; `AI_UNAVAILABLE` left the operation's `x-errors`. Same PR.
Then: FR-AC-2, FR-AC-5, FR-AC-6, FR-AC-7 and FR-CL-7 (small items, up to five per batch under the line limit; a4 builds the pages against the mock at the same time). FR-AC-5 first: today an arbitrator can reach a bounty case only by its URL, because nothing tells them they were assigned. The notification 「你被指派为仲裁员」 (from `arbitration.status_changed` with `to_status=awaiting_statements`, one per id in `arbitrator_ids`, linking to the case) and 「你的案件请你陈述」 for the two parties are the first two notification kinds to build; `docs/prototype/Notice.dc.html` shows them.

## Update (owner, 2026-12-27, 5): batch sizes
Batch sizes changed (read `.claude/commands/next-feature.md` step 3): up to two items that move points, change a state machine or need a new table; up to three ordinary features; up to five small items; at most about 2 500 changed lines. For you: FR-RV-5 alone or with the server half of FR-PL-6 (FR-RV-5 changes a state machine: at most two); then FR-AC-2, FR-AC-5, FR-AC-6, FR-AC-7 and FR-CL-7 may be one batch of small items if they stay under the line limit, otherwise two batches.

## Update (owner, 2026-12-27, 4): CI-B-020 is decided
(1)–(5) and (7) are confirmed as built and are now in `docs/state-machines.md` (§8 table; the note "Observation and settlement"). (6): a1 passes the time the arbitration was accepted to `ResumeObservation` and `FlipVerdict`; active evidence created after the deciding panel closed and before that time sends the claim to C5; build it with FR-RV-5. Next: FR-RV-5 (C6 settles round n before `verdict_seq+1`; replay the `kind=recompute` messages from the dead-letter queue), then the server half of FR-PL-6 (pass `verdict` through).
From now on the owner starts your next batch as soon as your PR is merged, without waiting for the decisions on your open entries: go on with what you built and proposed; a decision that differs reaches you as an Update here, and you change it in your next PR. Stop and wait only for an entry you marked as blocking.

## Update (owner, 2026-12-27, 3): flip FR-RV-2; `verdict` for the judge
FR-RV-2: the server half (#166) and a4's page (#177) are merged and `python` has left its `test_pattern`; flip it in your next PR after `make test-fr FR=FR-RV-2`. a1 accepted your three changes to the `Reviews` interface (see a1's brief). The public `JudgeResponse` now has `verdict` (`same | different | unsure`, CI-D-011): when you build the server half of FR-PL-6, pass ai-service's `verdict` through, and keep trusting only whether `same_claim_id` is one of the candidates you sent. Your batch: FR-RV-4 + FR-RV-5 (C5 reuses the independent-evidence rule), then the server half of FR-PL-6.

## Update (owner, 2026-12-27, 2): CI-B-019 is decided; answer a1's interface names
CI-B-019: (1) all or nothing and (2) a vote before the scan counts, both as built; now in the note after §3 of `docs/state-machines.md`. From a1 (CI-A-022 (2)): read the proposed interface `Reviews` (`DissentFacts`, `PauseObservation`, `ResumeObservation`, `FlipVerdict`, all on the caller's transaction) and the two read-only functions a1 offers (`PanelArbitrations`, `PanelHasArbitration`); say in your next PR description and journal entry whether the names and fields suit you, or what you need changed. Do **not** implement `arbitration.Tickets`: it waits for the admin console (`docs/deferred.md` row 36). Your batch is unchanged: the two small review tasks still waiting (the reputation consumer with the `ESError` status; independent evidence, CI-B-018) in one PR, then FR-RV-4 + FR-RV-5. If you take fewer items than the batch lists, give the reason in the PR description.

## Update (owner, 2026-12-27): batches of up to three
`/next-feature` now takes a batch of up to three items and opens one pull request for it (read the changed `.claude/commands/next-feature.md` and AGENTS.md §2 rule 6): one item at a time inside the batch, each with its own commit, tests, evidence and journal entry. Your batches, in this order: **(1)** the three small review tasks that are waiting: wire the reputation consumer with the `ESError` status (a1's `TakerOf` is on main), independent evidence (CI-B-018), the voting deadline with replacement (CI-B-017 (4)); **(2)** FR-RV-4 + FR-RV-5. Reputation settlement (FR-RV-4) is the money-like part of your module: if the batch grows past the size limit, it goes alone.

## Update (owner, 2026-12-26, late, 2): CI-B-018 is decided — independent evidence
(1) Agreed as you proposed, now in the note after §3 of `docs/state-machines.md`: the entry condition (C1) needs distinct authors ≥ `review.min_evidence` **and** distinct sources ≥ `review.min_evidence` among the claim's active evidence (normalised `source_url`; an item with materials and no link is its own source). One small PR before FR-RV-4, with tests: two items by one author, two items with one link, a link that differs only by what normalisation removes, a folded item, materials only, and that the scan and the after-commit attempt use the same rule. Say in the PR what happens to claims that are already `in_review` under the old count (they stay; the rule applies to new entries). (2) Confirmed. (3) is a4's.

## Update (owner, 2026-12-26, late): CI-B-017 is decided
All six as you proposed; the rules are in the note after §3 of `docs/state-machines.md`. Your work, in this order, before the next M7 item:
1. **`listClaimReviews`** (`GET /api/v1/claims/{claim_id}/reviews`, in the contract now; FR-RV-2): closed panels only, newest round first, per vote the reviewer `{id, nickname}`, decision, reason and vote time; a replaced reviewer who never voted is not listed; a folded claim is 404 like `getClaim`. Tests: an open panel returns nothing of its votes (also to one of its reviewers and to the creator), two rounds, a C3 panel (`result` null), a guest. Flip FR-RV-2 when a4's page shows it, or say in the PR why the server side alone is enough for the acceptance text.
2. **The voting deadline** (CI-B-017 (4)): migration 0011 adds `review.vote_hours` (72). `review_panels.due_at` is set when a panel opens; a scan marks a reviewer without a vote at `due_at` as `recused` and draws one replacement by the same weighted draw (the exclusions of (1) apply, and the recused reviewer is excluded from this claim's later panels), with a new `due_at`; with no eligible replacement the panel stays open and the scan tries again. No event for a replacement. Tests with the fake clock: just before and just after the deadline, two reviewers late at once, no candidate, a vote that arrives while the scan runs (one of the two wins, never both).
3. (5) waits for a1's arbitration interface (FR-RV-8); (6) is confirmed as built.
`make test-fr FR=FR-RV-1`: the owner removed `python` and `ts` from its `test_pattern` (CI-A-020); when a page test for it exists, say so in that PR and the owner adds `ts` back.

## Update (owner, 2026-12-26, evening): CI-B-016 is decided — wire the reputation consumer
(1) The group `reputation-bounty` is in `events/topics.yaml`. (2) Option (a): a1 adds a read-only function to `bounty/api.go` (taker and claim id on the caller's transaction); when that PR is merged, write the adapter in `cmd/internal/adapters` (the domain comes from module claim) and register the handler in the worker: the small PR you described. (3) Confirmed: `accepted`, `auto_accepted`, `arbitrated`; not `mediated`, not `forced`. (4) **The AI taker gets the reputation too** (the owner wants posters to be able to compare the AI with human takers): keep what you built. (5)(6) Confirmed; both are now in `docs/state-machines.md` §8. Until a1's PR is merged, go on with the M7 batch.
Also, from a1's journal of #147: `claim.ESError` has no `HTTPStatus()`, so an Elasticsearch 502/503/504 answer still counts as a message error. Rule 3 of `events/README.md` says it is an infrastructure error: give the error the method (or the equivalent your classifier reads), with a test, in the same small PR.

## Update (owner, 2026-12-26): the home page needs a filter and three counts (CI-C-010)
One PR, **before** the M7 batch (a4's home page waits for it). The contract is merged.
1. `verdict_filter` on `getHotClaims` and `searchClaims`: `open` = `verdict_state` `no_verdict` or `in_review`, `provisional`, `final`; absent = no filter. Hot list: filter the at most 100 claims of the list before paging, so `total` and the pages are those of the filtered list. Search: a term filter in Elasticsearch (`verdict_state` is a keyword field already) and the same condition in the PostgreSQL fallback, so both paths answer alike.
2. `ClaimSummary.sources_count`, `recent_participants`, `recent_evidence`, on every operation that returns a `ClaimSummary`: bound pages; distinct users who voted, commented or submitted evidence in the last 24 hours (rolling); active evidence submitted in the last 24 hours. One query per count for the whole page (no query per row), behind the short cache you use for claim statistics; say in the PR how stale a number can be. A folded claim and a guest get the same numbers as anyone.
Tests for each sentence, including the fallback path and a claim with activity just inside and just outside the 24 hours (fake clock).

## Update (owner, 2026-12-25): `Evidence.tips_total` (CI-A-016 (3))
One small PR, any time before the M7 batch: add a small interface to the `Deps` of module claim, which `cmd/api` implements with `ledger.TipTotals` (one query for all evidence ids of the page), and fill `Evidence.tips_total` in `listEvidences` and wherever else evidence is returned; today it is always 0. Test: two tips on one evidence item, none on another.
## Update (owner, 2026-12-25): the M7 batch — reputation and review (FR-RV-1 to FR-RV-7)
After the sections below (the NFR-CONS test, summary references). Sources of truth: `docs/state-machines.md` §3 (C1–C9), §2.1 R1 and §8; `api/openapi.yaml` (`listAssignedReviews`, `voteReview`, `switchReviewer`, `switchArbitrator`); `events/` (`review.*`, `reputation.settlement_requested`, consumer group `reputation-settler`); PRD 3.3. Package `server/internal/review` (today only `doc.go` and `module.go`); reputation stays where `user_domain_reputation` lives. FR-MD and FR-AD stay postponed. One PR per row, in this order.

| PR | Feature | What it covers |
|---|---|---|
| 1 | FR-RV-6, FR-RV-7 | Reputation core: append-only `reputation_events`, the score per `(user, domain)` with floor 0, the fixed steps from `config_params` `reputation.delta.*`; no operation buys, transfers or exchanges it (a test walks the API for that). The `bounty_accepted` +5 consumer on `bounty.events` (CI-A-005 (2)): if `events/topics.yaml` has no consumer group for it, open a `CI-B-*` entry in this PR and build the rest. **Also in this PR, dev only**: `make seed-reviewers` (refuses when `YT_ENV` is `prod`), which creates users who are eligible reviewers and arbitrators in one domain (switches on, reputation ≥ 80, 5 reviews on record) and prints their logins; the owner and a1 need it to try review and arbitration on the host. |
| 2 | FR-RV-1, FR-RV-2 | C1: the entry condition (`review.min_evidence`, no open panel) opens a panel and assigns 3 reviewers (weighted random, switch on, domain reputation ≥ 60, no conflict; one open panel per claim). `listAssignedReviews`, `voteReview` with a signed public reason; a reviewer does not see another vote before casting their own. C2 and C3. R1: on 2:1 of opposite poles record `dissent_reviewer_id`, `dissent_decision`, `dissent_until` and put them into `review.panel_closed`. Concurrency test: three votes at the same instant close the panel once. |
| 3 | FR-RV-3 | The verdict conditions of PRD 3.3 FR-RV-3 as far as §3 defines them. Where the PRD sentence (an authoritative first-hand source plus two independent evidence items) is not a rule in §3, do not invent one: open a `CI-B-*` entry with a proposal and build what §3 says. |
| 4 | FR-RV-4 | C4: the observation scan on `claims.due_at` (idempotent, two scanners at once, skips a claim whose `due_at` is NULL), `final`, and `reputation.settlement_requested` keyed `(claim_id, verdict_seq)`; the settler applies §8 once per key however often the event arrives. Also C7, C8, C9 as functions of your module, for a1's interface (below). |
| 5 | FR-RV-5 | C5 and C6: new evidence reopens the review (suppressed while a review arbitration is open); an overturned verdict writes **new** reputation events for the new `verdict_seq`, never edits old ones; the recompute can stop halfway and resume (test: kill it after n users, run again, same totals). |

**Two things a1 needs from you** (a1 declares the interface in `arbitration/api.go`, as `bounty.Directory` does; you implement it in your module once your tables are live, replacing a1's temporary adapter): the eligibility data for arbitrators (switch, domain reputation, number of reviews, related accounts) and the claim side of review arbitration (the facts R2 checks; the effects C7 pause, C8 resume, C9 flip and resume, run on a1's transaction). a1 opens a `CI-A-*` entry with the method names: answer there, do not start a second proposal.

Pages for review come from a4 after your PR 2 (`docs/prototype/Review.dc.html`). Say in each PR what the owner sees on the host and with which seeded users.

## Update (owner, 2026-12-25): store and return summary references (CI-C-008 (9), migration 0010)
One PR, after the sections below. The handler of `ai.summary_completed` reads the optional `references`, keeps only entries whose `evidence_id` is an `active` evidence of that claim (checked in PostgreSQL, not trusted from the event), removes from the text the markers `[n]` of dropped entries, and stores the result in `ai_summary_tasks.refs`. `getAiSummary` returns `references` (omitted when empty). A summary stored before this change has `refs = []` and is returned as today. Tests: all valid; one id of another claim; one folded evidence; a marker without an entry; no `references` at all. `ClaimDetail.my_favourite_id` and `evidence` as a report target are in the contract for FR-CL-7 and the report feature: do not build them now.

## Update (owner, 2026-12-24, integration 3): after dislike and three levels — searchClaims under the per-user limit, the NFR-CONS test
Do these after the two sections below, one PR each.
1. **CI-A-014 (1), decided**: mount `searchClaims` (`GET /api/v1/claims`) with `g.Optional()` like the other guest-callable reads, so a logged-in user is under the per-user limit there and a bad token answers 401, and remove the `searchClaims` exception from a1's `TestNfrSec_UserLimit_EveryAuthenticatedRoute_Integration` (say in the PR that you touched a1's test and why).
2. **NFR-CONS part (b)** (owner decision of 2026-12-22; a1's part (a) is done and waits for you): a test named `TestNfrCons_*` that proves the hot score and the claim statistics are consistent with PostgreSQL within 5 seconds after votes, including dislike and the three credibility values. When it passes on CI, tell the owner in the PR that NFR-CONS can flip; a1 owns the flag.

## Update (owner, 2026-12-24, integration 2): three credibility levels (CI-O-003, migration 0009)
After the server side of dislike (the section below, item 2; integration finding 4: 「不喜欢」 returns 400 today). One PR: `castVote` with `kind=credibility` accepts `credible`, `partly_credible` or `not_credible`, each replacing the other; `ClaimStats.partly_credible_count` is returned and counted like the other two (cache, reconciliation, invalidation); `MyVotes.credibility` can be `partly_credible`; "statistics and the AI summary only after a credibility vote" holds for all three values. Check every place in your modules that lists the two old values (validation maps, counters, SQL, the evidence text that the AI summary reads if it includes vote counts) and say in the PR which you changed. Tests for each sentence.

## Update (owner, 2026-12-24, integration): the presigner uses the public URL; dislike votes (CI-O-002)
Two PRs, in this order.
1. **Presigned URLs for the browser (integration finding 1)**: uploads fail in the browser because links are signed for `minio:9000`. a1's #104 adds `config.Config.MinIOPublicURL` (`YT_MINIO_PUBLIC_URL`, an origin such as `https://localhost`) and an edge route `/yt-materials/` that passes the request to MinIO with the browser's Host header. Sign upload and download links for that origin when it is set (scheme, host and port from it; region set explicitly, so signing needs no network call), and for the internal endpoint when it is empty. Read the value through the config that `cmd/api` passes in; delete `YT_MINIO_PUBLIC_ENDPOINT` so that one variable is left. The server's own reads and checks of objects keep using the internal endpoint. Tests: a link signed for `https://localhost` has that scheme and host and the bucket path `/yt-materials/…`; with a namespace and an empty public URL the behaviour is unchanged. Say in the PR how the owner checks it in the browser.
2. **Dislike (CI-O-002, migration 0008)**: `castVote` with `kind=like` accepts `value` `like` or `dislike`, each replacing the other, with the same rules and limits as like; `removeLike` removes either; `ClaimStats.dislike_count` and `MyVotes.dislike` are returned; `participant_count` is unchanged; a change between like and dislike counts as participation for the hot score once per user as today. Caches are invalidated as for a like. Tests for each sentence.

## Update (owner, 2026-12-24): CI-B-013 and CI-B-014 are decided
- **CI-B-014**: `summary` has `minLength: 1` in the event schema and in `AiSummary`. A completed result with an empty summary is a failure for the server: do not store it as `done`. Add the test if it is missing.
- `updateSettings` is a partial update and `skip_domains` is replaced as a whole and normalised (CI-C-007 (3), now in the contract): check your handler against that text and fix what differs.
- Then NFR-ES (M6). After that, integration starts on the owner's host: expect short fix requests that name a failing step.

## Update (owner, 2026-12-23, night): decisions on your CI-B-013; move AI summaries from Redis to PostgreSQL
Your Redis stand-in may be merged as it is (after the merge with a1's job, see the owner's message in your window). Then, in the next PR:
1. **CI-B-013 (1)(5)**: migration 0007 adds `ai_summary_tasks` (one row per task: claim, evidence hash, status, summary, model, evidence_count, tokens, error code, times; at most one task that has not failed per claim and hash). It is owned by the claim module. Store tasks and results there instead of Redis; the handler writes `processed_events` in the same transaction as the result, so the Redis marks go away. Redis may stay as a read cache in front of it, with the invalidation rule in the README. There is no shared `ai_tasks` table: each module keeps its own task link (bounty uses `bounty_submissions.precheck_task_id`).
2. **CI-B-013 (2)**: `getAiSummary` answers 503 `AI_UNAVAILABLE` with `Retry-After` (seconds) while the summary for the current hash is being made; the contract text says so now. Choose the number from how long a summary takes and say it in the PR. a4 makes the card retry.
3. **CI-B-013 (3)**: reading is what requests a summary (written into the contract). `ai-summary-trigger` after `evidence.submitted` stays an optional M5 warm-up; do not build it now.
4. **CI-B-013 (4)**: one `ai-result-handler` job reads `ai.results`, with a handler per event type; a result type without a handler is logged and skipped until the M5 DLQ exists.
When the Go side is complete, tell the owner in the PR what a3 must run to flip FR-PL-3.

## Update (owner, 2026-12-23, later): finish NFR-SEC (CI-B-011 is decided)
The contract and the parameters you waited for are merged (`castVote` 429 and `FORBIDDEN`, `createComment` 429, migration 0006). Do this before step 3 of the Update below, in one PR, and flip NFR-SEC when its `verification` is met:
1. `castVote`: 403 `FORBIDDEN` for the creator's credibility vote and for the AI account (CI-B-003 (1)(2)); 429 `RATE_LIMITED` with `Retry-After` above `ratelimit.vote_per_user_per_minute`. `createComment`: 429 above `ratelimit.comment_per_user_per_minute`. Read the numbers from `config_params`, not from constants.
2. Register and login: use `auth.ip_per_minute` instead of your constant, counted separately for the two routes (CI-B-011 (3)).
3. Two-level lock (CI-B-011 (2)): `auth.login_fail_limit` failures of one account from one address lock that pair for `auth.login_lock_minutes`; `auth.login_fail_account_limit` failures of one account from all addresses within that time lock the whole account. Tests: an attacker at another address cannot lock the owner out with 5 wrong passwords; 20 failures from many addresses do lock the account; a correct login from an unlocked address clears only its own pair counter. Keep the answers of `login` indistinguishable for unknown user and wrong password, as today.
4. The per-user limit of all other routes (`ratelimit.user_per_minute`) is a1's: do not build it. If NFR-SEC's verification text needs it, leave `passes` false and say so.
CI-B-012: (1) is in the contract (`INTERNAL`); (2)(3) are done by a1: when a1's config change is merged, read the token from the config; (4) no cap.

## Update (owner, 2026-12-23): decisions on CI-B-009 and CI-B-010
- **CI-B-009**: the ZSET key is `yt:hot:claims`. "Participation" for the hot score is: casting or changing a vote, posting a comment, submitting evidence, binding a page; folded comments and evidence do not count. Claims with a hot score of 0 may be listed. If the merged FR-CL-1 code differs, fix it in your next PR with a test for each rule.
- **CI-B-010**: your design is accepted (no `HINCRBY` counter; delete the detail cache after commit; up to 60 s of stale data until the M5 consumer). Leave `boundedRedis` and `flight` where they are; they move to `platform` in M8.

## Update (owner, 2026-12-23): after NFR-SEC: the evidence snapshot API and `evidence_hash` (CI-D-001)
Next, in this order, one PR each:
1. **NFR-SEC** (if not merged yet).
2. **Internal API for the AI summary.** `api/internal.openapi.yaml` is the contract: build `GET /internal/ai/evidence/{claim_id}?evidence_hash=...` in the claim module exactly as written there, including the `evidence_hash` algorithm (`components.schemas.EvidenceHash`) and 409 `CONTENT_CHANGED` when the current hash differs. Read-only; `X-Internal-Token` = `AI_SERVICE_TOKEN`, constant-time compare, 401 when the variable is empty. Agent A builds the other route of that file and the token check for it: if A's check is merged first, reuse it; if not, write yours so that it is easy to merge into one. No code is generated from this file: write the structs by hand and add a test that loads the YAML and checks your JSON against it. Test the hash with fixed vectors (no evidence = SHA-256 of the empty string; folded evidence is left out; changing a body or a stance changes the hash; order of insertion does not).
3. **The server side of FR-PL-3 that is still missing**: wherever the server asks for a summary (`ai.summary_requested`), it sends the hash from step 2, and it stores and serves the result that comes back for the current hash only (CI-D-001 (5): one terminal result per `task_id`, late results ignored). FR-PL-3 is owned by D in `docs/features.json`: do not flip `passes`; say in the PR what a3 still has to do. File a CI-B entry for anything the contract leaves open.
4. **NFR-ES** (M6).

Postponed (owner, 2026-12-23, `docs/deferred.md` row 13): the admin console FR-AD-1 to FR-AD-10 and reports and penalties FR-MD-1 to FR-MD-6. Do not pick them, even when they are the next `passes: false` entry of your owner letter. Review (FR-RV) and arbitration (FR-AR) stay.

## Update (owner, 2026-12-22): decisions on CI-B-008 and CI-C-003
- **`LookupCandidate.basis`** is now required in the contract (`title` or `snippet`). Return the field the best similarity came from, and add it to the lookup tests. Run `make gen` if the generated files differ.
- `unverifiable_domains` matches the **exact host only**. Keep what you built.
- `lookupClaims`: a `url` that is not an http(s) URL is 400; a normalised form that is too long is treated as not sent. The sentence goes into the contract description later; build it as written here.
- **The claim creator may see the AI summary** (CI-C-003 (3)): `getAiSummary` answers 200 to the creator, and `ClaimDetail.ai_summary_available` is true for the creator, as for a user who has voted. Do this in the PR that builds the summary endpoint.
- `vote_count` is not shown by any client (CI-C-002 (3)); nothing to change on your side.

## Update (owner, 2026-12-22): `ClaimStats.participant_count` (CI-C-002 (1))
`ClaimStats` now has a required `participant_count`: the number of distinct users who cast any vote on the claim (a like or a credibility vote). Return it from `getClaim` in your next PR, add the cases to the vote and claim-page tests (existing tests that compare a whole `ClaimStats` must now set it), and run `make gen` if the generated types differ.

## Update (owner, 2026-12-22): your next PR is presignUpload and the MinIO verifier (CI-B-006)

This replaces "no MinIO code" further down.

- Build `presignUpload` and a `MaterialVerifier` backed by MinIO, following the decision on CI-B-006 (4): key `evidence/<user_id>/<ulid>`, uploader from the key prefix, download links valid 15 minutes.
- Sign browser links with a separate public endpoint (`YT_MINIO_PUBLIC_ENDPOINT`, default `YT_MINIO_ENDPOINT`), and set the region explicitly so that signing needs no call to that address.
- CI-B-006 (5): one object backs at most one evidence item. For this PR only you may add `db/migrations/0003_*` (up and down). A second use is 400 on `material_keys`, not 500. `TestFR_CL_5_EvidencePoolOfTwo_Integration` reuses one key, so change it. Development databases already hold duplicate rows from that test: the migration must cope with them.
- Tests against the real MinIO skip when `YT_TEST_MINIO_ENDPOINT` is unset (CI has no MinIO). The credentials are `YT_MINIO_ACCESS_KEY` and `YT_MINIO_SECRET_KEY`.
- Set FR-CL-5 `passes` only after material evidence works against the real MinIO.
- CI now runs the integration tests.

## Update (owner, 2026-12-22): CI-B-004 is decided; fix a flaky test first
First: `TestFR_CL_4_E33_ConcurrentDuplicateVotes_Integration` returned 500 in 1 of 4 runs. Reproduce with `cd server && go test -tags integration -run TestFR_CL_4_E33_ConcurrentDuplicateVotes -count=20 ./internal/vote/`, find the cause and fix it. Then let creators see the stats of their own claim (CI-B-004 (7)). Show AI `reasons` as plain text only.

## Update (owner, 2026-12-22): CI-B-003 and CI-A-004 (4) are decided
Reject a creator's credibility vote and add the vote rate limit after the contract PR is merged. Provide `MaterialVerifier` in FR-CL-5. Flip FR-AC-8 `passes` once its tests are green.


## Update (owner, 2026-12-21, after PR #29): the auth gates are merged, FR-CL-3 can start

This section overrides the older text below.

- **Gates (#27, on `main`).** Add `Gates auth.Gates` to your module's `Deps` and pass `Gates: gates` in `wire` (`server/cmd/api/main.go`). Writes use `d.Gates.Active()`, guest-readable reads `d.Gates.Optional()`, login-only reads `d.Gates.Required()`. `logout`, `createAppeal` and `contactModerators` do not use `Active`. Module tests use `authtest.Gates(&authtest.Accounts{})`.
- **`createClaim` is still mounted with `auth.Required`.** Switch it to `Active` in your next PR and add a banned-user test.
- **Order:** flip FR-CL-2 `passes` in the first commit, then FR-CL-4, then FR-CL-3, then as listed below. The `logout` body change (CI-043) and the lookup README (36 -> 70 cases) are still due. New entries are `CI-B-003` onwards.
- **CI does not run integration tests.** The `server` job runs `go test ./...` without `-tags integration`, so green checks say nothing about them. Before you open a PR, after merging `main`, run `cd server && go vet -tags integration ./... && go test -tags integration -run 'Integration|FR_' ./...` and put the result in your report.

## Update (owner, 2026-12-21): decisions on CI-043, CI-044, CI-B-001, CI-B-002; the order of your next PRs changes

`main` has your FR-AC-1, FR-AC-8 and FR-CL-2 PRs. The decisions on your contract issues are in `docs/contract-issues.md` (status `decided`) and in the contract files. Where this section and the text below disagree, this section wins.

- **FR-CL-2 `passes`.** Set it to `true` with `evidence` in the first commit of your next PR (backend tests are green; agent C's frontend tests come at M4 and must be green then, `AGENTS.md` §6).
- **New order:** FR-CL-4 (needs only `Required`) → FR-CL-3 → FR-CL-5 → FR-PL-1 → FR-PL-5 → FR-CL-1 → the rest. Start FR-CL-3 only after the owner says agent a's `Optional` and `RequireActive` middleware is merged.
- **Middleware from A, not from you.** `Optional(v)` (guest or valid token; a token that is sent but invalid is 401 `UNAUTHENTICATED`) and `RequireActive` (a banned user gets 403 `ACCOUNT_BANNED`) come in `platform/auth`. When they are merged, wire `RequireActive` on your write routes (`createClaim`, the FR-CL-4 routes, ...) and use `Optional` on `getClaim`, `listEvidences`, `listComments`, `searchClaims`, `lookupClaims`, `getHotClaims`, `getUserProfile`. `logout`, `createAppeal`, `contactModerators` are exempt. Until then you may build FR-CL-4 without the ban check and add it in the next PR.
- **CI-043 (done in the contract):** `logout` without a body returns 200 and revokes the access token only; with a body the refresh token is revoked too (an invalid or foreign one is ignored). `refreshToken` and `getMe` answer 403 `ACCOUNT_BANNED`; `refreshToken` and `logout` answer 503 when Redis is down. Change your code and tests for the `logout` body in your next PR. `user_registered`: keep validating `channel` only (CI-O-001).
- **CI-B-001:** `via` absent means `web`; the keyword is at most 100 characters; E30 shares `lookup.similarity_threshold`; `claim.created` is added to the consumers of `telemetry-bridge-claims` by the owner, nothing to write now.
- **CI-B-002:** `golang.org/x/net/idna` is approved. `testdata/url_normalize.json` now has 70 cases, including your 34 JSON-representable ones; after merging `main` run `make test-fr FR=FR-PL-1` and fix `server/internal/lookup/README.md` (it still says 36 cases). The owner changed one line of your `urlnorm.go` (`^` is added to `isPathSet`: the WHATWG path percent-encode set has included `^` since December 2024 and browsers write it as `%5E`) and the matching expectation in `urlnorm_test.go`; merge `main` and do not revert it. Your new entries are `CI-B-003` onwards.

## Update (owner, 2026-12-20): a1's first PR is merged, this section overrides older text

`main` is now `f21a13d`: a1's FR-AC-3 PR (#13) is merged, so the shared pieces exist. Where this section and the text below disagree, this section wins. It replaces three older instructions: wait for the owner's merge notice before using `platform/idempotency` and `platform/outbox` (this section is that notice); keep a private copy of shared middleware inside your own package; and build the token checking and auth middleware inside your own packages. Hashing and token **issuing** stay yours. Token **checking** does not.

**Use these, do not copy them.** You still do not edit anything under `internal/platform/`; import it.
- `platform/auth`: the `Required(v)` middleware, `Principal`, `FromContext`, and `auth.JWT` (the verifier). `platform/auth/authtest` has a fake `Verifier` for handler tests. See `server/cmd/api/main.go` and `server/internal/ledger/module.go` for how a verifier and a module are wired.
- `platform/idempotency`, the write side of `platform/outbox`, `platform/db` (`InTx`), `platform/params`, `platform/testenv`.
- If one of them cannot do what you need, stop that feature and append a contract issue. Do not fork it.

**Token contract** (CI-038 item 5, owner decision 2026-12-20). The verifier in `platform/auth` is the reference; you issue exactly what it accepts.
- Algorithm HS256 only. The key is `config.JWTSecret` (env `YT_JWT_SECRET`). Never log it.
- Access token: `aud` = `user`; `kind` = `human` or `ai` (anything else is rejected); `sub` = the user id (a valid ULID); `jti` = a non-empty unique id; `exp` is required and you must set it at most 15 minutes after issue (the verifier only needs `exp` to be present and still in the future, the 15-minute limit is yours to keep).
- Refresh token: `aud` = `refresh` (never `user`), so the access-token verifier rejects it; 7-day life; it carries a `jti` too.
- Revocation: logout revokes the `jti` of the access token it was called with and, if the client sends it, the refresh token's. Write the `jti` to the key the verifier reads, `yt:jwt:revoked:<jti>`, built with the same helper the verifier uses (`NS.RedisKey("jwt", "revoked", jti)`, see `platform/auth/auth.go`; `cmd/api/main.go` shows where that `NS` value comes from), with a TTL equal to the token's remaining life.
- Redis down: the access-token check fails **open** (the verifier lets the token through and logs a warning; it lives in `platform/`, do not change it). Refresh fails **closed**, as already stated under "How to build it".
- Why: access tokens are checked on every request, so availability wins and the 15-minute life bounds the risk. Refresh is rare and long-lived, so it must not work when revocation cannot be checked.

**Tests.** Use `authtest.Verifier` for handler tests (its token is a bare ULID, or `ai:<ULID>`). Login, refresh and logout tests must use real tokens from your issuer and check them with `auth.JWT` in the same test, so the two sides cannot drift apart: an access token from your issuer passes `auth.JWT.Verify`; a refresh token does not.

## Your features (`docs/features.json`, owner B, milestone M2)

| FR / NFR | What | E numbers listed in `features.json` |
|---|---|---|
| FR-AC-1 | `register`, `login`, `refreshToken`, `logout`, `getMe`: argon2id hashes, access token 15 min, refresh token 7 days and revocable, login lock | E37, E38, E39, E40, E41 |
| FR-AC-8 | guest mode: reads are open, every write needs a login | E14 |
| FR-PL-1 | `lookupClaims`: exact match on the normalised URL (`url_hash`), then similar claims by `pg_trgm`, at most 5, below-threshold hidden | E13, E24, E25, E26, E29, E56 |
| FR-PL-5 | `bindClaimSource`: user-confirmed and idempotent, at most 20 per user per hour | E14, E27, E28 |
| FR-CL-1 | `getHotClaims`: Redis ZSET, recomputed at least every minute | none |
| FR-CL-2 | `searchClaims` (keyword, `pg_trgm`) and `createClaim` with the similar-title hint | E30, E36 |
| FR-CL-3 | `getClaim` with the two independent percentage bars; `listComments`, `createComment` | none |
| FR-CL-4 | `castVote`, `removeLike`: one vote per kind, editable, stats within 5 s | E33, E34 |
| FR-CL-5 | `listEvidences`, `createEvidence`: source link or material; evidence and comments stay separate | E31, E32, E52 |
| NFR-SEC | password hashing, token expiry, role checks on every endpoint, rate limits, parameterised queries, input validation (admin 2FA is the admin API, M7) | none |
| NFR-CACHE | cache expiry, penetration, breakdown, avalanche; Redis down falls back to PostgreSQL; hit rate at least 90% | E35 |

Test names follow `test_pattern.go`: `TestFR_PL_1…`, `TestNfrSec…`, `TestNfrCache…`. The `python` and `ts` patterns belong to D and C; do not write them. Read `rules` in `docs/features.json` before you flip `passes`; if the rules need a test that belongs to another agent and does not exist yet, say so in the report and flip only what the rules allow.

**Notes on the E numbers.** E13: the Go side returns the contract's error quickly when a dependency fails; the sidebar message is C's. E24: a lookup with no `url` but with `domain_hash`, title and snippet is treated as a miss and goes to the similar-claim step. E34: one table-driven test covers vote, comment and evidence on a folded claim. E35: the fallback reads `claims.hot_score`, which the minute job writes next to the Redis ZSET. E36: M2 has no Elasticsearch, so `pg_trgm` is the main path; keep search behind a small interface so ES can replace it later. E52: the claim-evidence rule; the bounty evidence path is a1's.

## Out of scope (do not build)

- Operations not listed above: `getUserProfile` (FR-AC-7), `judgeSameClaim` (M6, D), `getAiSummary` and E57, E58 (M3, D), `tipEvidence` (M5, A), `postEvents`, `presignUpload`, favourites, settings, notifications, certifications, and every bounty, wallet, arbitration, review, report, ticket and admin operation.
- Material upload: no MinIO code and no Elasticsearch client. Evidence may carry material references; validate their shape only (E31, E52). If the contract needs more, record it in `docs/contract-issues.md`.
- Kafka consumers (M5). The Kafka relay and the ai-task-dispatcher are agent D's (a3) since 2026-12-22. Where `events/topics.yaml` defines an event for your state change, write the outbox row in the same transaction through `platform/outbox`; you do not publish it.

## How to build it

- **Order of PRs** (one feature per PR, `AGENTS.md` §1; the owner may let you combine two small ones): FR-AC-1 (with the hashing, tokens and auth middleware it needs, inside your own packages) → FR-AC-8 → FR-CL-2 → FR-CL-3 → FR-CL-5 → FR-CL-4 → FR-PL-1 → FR-PL-5 → FR-CL-1 → NFR-CACHE → NFR-SEC (the rest). After each PR send the final report and **stop**. Continue only when the owner says it is merged; then reset your branch to `origin/main`. Branch: `agent/b-content`.
- **Shared pieces belong to A.** `platform/idempotency` and the write side of `platform/outbox` are built by a1 in its first PR; you do not edit anything under `internal/platform/`. Until the owner says that PR is merged, build what does not need them (FR-AC-1, FR-AC-8, FR-PL-1 reads, search, hot-list reads), then rebase and wire them in. If you need something in `platform/` (for example a shared middleware), keep a copy inside your own package and record it in `docs/contract-issues.md`.
- **PostgreSQL is the truth, Redis is an accelerator.** The vote unique key `(claim_id, user_id, kind)` decides one vote per kind; Redis `SETNX` and `HINCRBY` only speed it up and can be rebuilt from PostgreSQL. Never let a correctness decision depend on Redis.
- **Passwords and tokens.** argon2id from `golang.org/x/crypto/argon2` with parameters you can lower in tests; never log or return a password. JWT via `github.com/golang-jwt/jwt/v5`; it is already in the offline cache (`infra/deps/go-resolved.txt` lists the exact version). Refresh tokens are revocable through a Redis blacklist; when Redis is unavailable refresh fails closed, not open. Write down why in the journal.
- **Rate limits** use a Redis Lua script (atomic token bucket or sliding window). Limits: register and login 10 per minute per IP, 5 failed logins lock the account for 15 minutes, 30 votes per minute per user, 20 bindings per hour per user. When Redis is unavailable, fall back to an in-process limiter that is stricter on writes (architecture 11.3). `lookupClaims` is limited by Nginx, not by you.
- **Cache** (architecture 6): TTL with random jitter, empty-result caching with a short TTL, one rebuild per key under concurrent misses (`singleflight`), delete the cache entry after a successful write. Time comes from `platform/clock`.
- **Hot list**: a scan in `server/cmd/worker/`, in its own file with one registration line in `main.go`; the formula is in PRD 13.2 (`hot_score` row); top 100 only. Running it twice changes nothing.
- A new dependency beyond the two above: stop that feature and report module and version (`AGENTS.md` §4). Push your branch; the owner opens the PR (you cannot use `gh`).
- **Journal.** For every technical point (hot score and why it is recomputed each minute, the three cache failure modes, Lua rate limiting, vote uniqueness, argon2id, JWT and revocation) write: why you used it, what it solves, the risk, and how it could be optimised. These are the interview answers.

## Tests (what "done" means)

- Name tests after `test_pattern.go` and write one E-numbered test for every E number above (naming rule: `AGENTS.md` §6 and `docs/conventions.md`). `make test-fr FR=FR-CL-4` must run and pass them.
- Integration tests (`-tags integration`, names matching `Integration|FR_`) run against your own namespace on the host middleware. List the variable names only (`env | cut -d= -f1 | grep '^YT_'`), never print values. You cannot stop host Redis or run Docker: simulate a Redis outage with a client that returns errors.
- Negative tests are required: wrong or missing token, banned user, replay of the same idempotency key, concurrent duplicate votes.

## Acceptance (all must be true; paste the evidence into your journal entry)

| Check | How |
|---|---|
| 100 parallel identical `castVote` calls by one user leave exactly one vote row and a correct count (E33) | integration test |
| Every in-scope operation tested for no token, valid token and banned user; guests can read, every write returns 401 | one table-driven test |
| Redis failing: hot list, claim detail, vote counts and search still answer from PostgreSQL (E35, E36) | test with an erroring Redis client |
| Cache: 50 parallel misses on one key cause one database read; missing ids do not hit the database twice; TTLs are jittered | NFR-CACHE tests |
| Limits: 21st binding in an hour returns 429 (E28); the 5th failed login locks for 15 minutes (E40); 50 parallel calls at a limit of N let exactly N through | tests with a fake clock |
| Bind then lookup shows the new binding at once; repeating or racing the same bind changes nothing (E27) | integration test |
| No password or token in any log line or response body | log-capture test |
| `make lint`, `make lint-deps`, `make test`, `make test-int`, `make contract-check` green; `make smoke` needs Docker, the owner runs it | local run, then CI |
| Nothing changed under `api/`, `db/migrations/`, `events/`, `docs/state-machines.md`, `docs/conventions.md`; in `docs/features.json` only `passes` and `evidence` of the finished feature | `git diff --stat origin/main -- <paths>` |

When a feature's tests are green, set `passes: true` and fill `evidence` = `{"commit": <sha>, "tests": [names], "journal": <entry file>}` in the last commit of the PR, as `docs/features.json` rules say.

## Do not

- Do not edit contract files, other agents' directories (A: `platform`, `ledger`, `bounty`; D: `ai-service/`; C: `web/`, `extension/`), `.devcontainer/`, `.claude/`, `.github/` (`AGENTS.md` §10).
- Do not add dependencies beyond the above, do not commit secrets, `.env` or `agent.env`, do not print environment values.
- Do not try to run Docker or `sudo`; both are blocked on purpose.
- Do not skip a failing check by weakening it. If something cannot be made to work, stub it, write the journal entry, and list it under "Not done" in the report.

## Final report to the owner (bilingual, Chinese first, `AGENTS.md` §9)

The same text goes into the PR description (`.github/pull_request_template.md`). Say what runs, what is stubbed, what you appended to `docs/contract-issues.md`, the test names and results per E number, the branch and the commit SHA. If something must run on the host (`make smoke`, anything that needs Docker), end with numbered steps and the expected output.
