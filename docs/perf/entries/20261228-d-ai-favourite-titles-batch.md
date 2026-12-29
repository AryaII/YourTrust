# The titles of a page of saved bounties: one `bounty.ClaimIDsOf` instead of one `bounty.TakerOf` per row (CI-B-027)
- agent, PR: d-ai, the PR of `make perf-queries` (CI-O-006); the batch itself is a2's and a1's, #218
- kind: batch
- commits: 828f123e6de3 + this PR's uncommitted tool (before = the statement of the old adapter, `GetBountyTaker`, sent once per row; after = `BountyClaimIDs` with the 50 ids; both of `server/internal/bounty/queries/bounty.sql`)
- machine: sandbox a3 (24 CPUs, 20 GiB, WSL2); PostgreSQL is the shared dev middleware on the owner's host (namespace a3's test database), reached over the container network; other agents' namespaces share that server
- data: below; seeded by the script (500 users, one claim, 50 000 bounties); the page is 50 bounties (the most `listFavourites` returns); all rolled back
- command: `make perf-queries SCRIPTS="perf/queries/claim_ids_of_batch.sql" VARS="rows=50000" RUNS=20`
- runs: 20 per request (50 statements or 1) after one unmeasured run; medians shown
- measured: 2026-12-28, 18:56 UTC

**50 000 bounties** (bounties 54687 rows (counted inside the transaction, after the seed; all rolled back))

| query | field | before | after | ratio (before ÷ after) |
|---|---|---|---|---|
| `page_of_50_titles` | plan (node, index) | `Index Scan bounties_pkey (bounties)` | `Index Scan bounties_pkey (bounties)` |  |
|  | rows read / returned | 50 / 50 | 50 / 50 | 1.00× (rows read) |
|  | time, ms (median, server) | 0.858 | 0.235 | 3.64× |
|  | round trip, ms (median, client) | 41.78 | 1.17 | 35.7× |
|  | buffers, hit + read (median) | 200 | 200 | 1.00× |
|  | statements per request | 50 | 1 |  |

- not collected: the route as a whole (`listFavourites` with 50 saved bounties under `make perf-compare` needs a seed of favourites, which `seed-perf` does not write)
- reading: both sides read the same 50 rows through the primary key with the same 200 buffers; the server time is 0.86 → 0.24 ms (3.6×), but the request is 50 round trips against one: 41.8 → 1.2 ms (36×) over this connection. The gain is the round trips, and it grows with the network distance to PostgreSQL; on one machine it would be smaller.
- limits: a sandbox run shares its CPUs with the driver and its middleware with the other agents: before compares with after, it says nothing about capacity (docs/conventions.md §15). The round trip here crosses the container network to the host (about 0.8 ms each at the time of the run).
