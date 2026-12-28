# Migration 0018 (`idx_arbitrations_requested_by`, CI-A-029 (2)): the party list and the red dot, with and without the index
- agent, PR: d-ai, the PR of `make perf-queries` (CI-O-006); the index itself is a1's, #214
- kind: query
- commits: 828f123e6de3 + this PR's uncommitted tool (the index is on main since #214; before = the same transaction after `DROP INDEX idx_arbitrations_requested_by`, rolled back)
- machine: sandbox a3 (24 CPUs, 20 GiB, WSL2); PostgreSQL is the shared dev middleware on the owner's host (namespace a3's test database), reached over the container network; other agents' namespaces share that server
- data: per size below; seeded by the script (5 000 users, one claim, N closed bounty cases spread over the users; the user asked about is the taker of N/5 000 of them and the poster of as many, plus one case awaiting statements from 5 000 cases on); all rolled back
- command: `make perf-queries SCRIPTS="perf/queries/arbitrations_requested_by.sql" VARS="rows=N" RUNS=20`, N = 1 000, 10 000, 100 000
- runs: 20 per statement after one unmeasured run; medians shown; the three sizes minutes apart
- measured: 2026-12-28, 18:50–18:53 UTC

**1000 cases** (arbitration_rounds 19 rows, arbitration_statements 18 rows, arbitrations 1119 rows (counted inside the transaction, after the seed; all rolled back))

| query | field | before | after | ratio (before ÷ after) |
|---|---|---|---|---|
| `count_party` | plan (node, index) | `Aggregate › Seq Scan (arbitrations)` | `Aggregate › Bitmap Heap Scan (arbitrations) + Bitmap Index Scan idx_arbitrations_requested_by + Bitmap Index Scan arbitrations_bounty_id_key` |  |
|  | rows read / returned | 1119 / 1 | 0 / 1 | — (rows read) |
|  | time, ms (median, server) | 0.069 | 0.014 | 4.93× |
|  | round trip, ms (median, client) | 0.828 | 0.767 | 1.08× |
|  | buffers, hit + read (median) | 28 | 2 | 14.0× |
|  | statements per request | 1 | 1 |  |
| `list_party` | plan (node, index) | `Limit › Seq Scan (arbitrations) + Index Only Scan uq_arbitration_statements (arbitration_statements) [never executed] + Index Scan uq_arbitration_rounds (arbitration_rounds) [never executed]` | `Limit › Bitmap Heap Scan (arbitrations) + Bitmap Index Scan idx_arbitrations_requested_by + Bitmap Index Scan arbitrations_bounty_id_key + Index Only Scan uq_arbitration_statements (arbitration_statements) [never executed] + Index Scan uq_arbitration_rounds (arbitration_rounds) [never executed]` |  |
|  | rows read / returned | 1119 / 0 | 0 / 0 | — (rows read) |
|  | time, ms (median, server) | 0.075 | 0.021 | 3.57× |
|  | round trip, ms (median, client) | 0.957 | 0.848 | 1.13× |
|  | buffers, hit + read (median) | 28 | 2 | 14.0× |
|  | statements per request | 1 | 1 |  |
| `pending_party` | plan (node, index) | `Result › Bitmap Heap Scan (arbitrations) + Bitmap Index Scan idx_arbitrations_scan_due + Seq Scan (arbitration_statements) [never executed] + Index Scan uq_arbitration_rounds (arbitration_rounds) [never executed]` | `Result › Bitmap Heap Scan (arbitrations) + Bitmap Index Scan idx_arbitrations_requested_by + Bitmap Index Scan arbitrations_bounty_id_key + Seq Scan (arbitration_statements) [never executed] + Index Scan uq_arbitration_rounds (arbitration_rounds) [never executed]` |  |
|  | rows read / returned | 38 / 1 | 0 / 1 | — (rows read) |
|  | time, ms (median, server) | 0.027 | 0.022 | 1.23× |
|  | round trip, ms (median, client) | 0.881 | 0.900 | 0.98× |
|  | buffers, hit + read (median) | 5 | 2 | 2.50× |
|  | statements per request | 1 | 1 |  |

**10000 cases** (arbitration_rounds 19 rows, arbitration_statements 18 rows, arbitrations 10119 rows (counted inside the transaction, after the seed; all rolled back))

| query | field | before | after | ratio (before ÷ after) |
|---|---|---|---|---|
| `count_party` | plan (node, index) | `Aggregate › Seq Scan (arbitrations)` | `Aggregate › Bitmap Heap Scan (arbitrations) + Bitmap Index Scan idx_arbitrations_requested_by + Bitmap Index Scan arbitrations_bounty_id_key` |  |
|  | rows read / returned | 10119 / 1 | 4 / 1 | 2530× (rows read) |
|  | time, ms (median, server) | 0.917 | 0.025 | 36.7× |
|  | round trip, ms (median, client) | 1.81 | 0.803 | 2.26× |
|  | buffers, hit + read (median) | 272 | 8 | 34.0× |
|  | statements per request | 1 | 1 |  |
| `list_party` | plan (node, index) | `Limit › Seq Scan (arbitrations) + Seq Scan (arbitration_statements) + Index Scan uq_arbitration_rounds (arbitration_rounds) [never executed]` | `Limit › Bitmap Heap Scan (arbitrations) + Bitmap Index Scan idx_arbitrations_requested_by + Bitmap Index Scan arbitrations_bounty_id_key + Seq Scan (arbitration_statements) + Index Scan uq_arbitration_rounds (arbitration_rounds) [never executed]` |  |
|  | rows read / returned | 10137 / 4 | 22 / 4 | 461× (rows read) |
|  | time, ms (median, server) | 0.889 | 0.040 | 22.2× |
|  | round trip, ms (median, client) | 1.78 | 0.911 | 1.96× |
|  | buffers, hit + read (median) | 273 | 9 | 30.3× |
|  | statements per request | 1 | 1 |  |
| `pending_party` | plan (node, index) | `Result › Bitmap Heap Scan (arbitrations) + Bitmap Index Scan idx_arbitrations_scan_due + Seq Scan (arbitration_statements) + Index Scan uq_arbitration_rounds (arbitration_rounds) [never executed]` | `Result › Bitmap Heap Scan (arbitrations) + Bitmap Index Scan idx_arbitrations_scan_due + Bitmap Index Scan idx_arbitrations_requested_by + Bitmap Index Scan arbitrations_bounty_id_key + Seq Scan (arbitration_statements) + Index Scan uq_arbitration_rounds (arbitration_rounds) [never executed]` |  |
|  | rows read / returned | 57 / 1 | 19 / 1 | 3.00× (rows read) |
|  | time, ms (median, server) | 0.032 | 0.039 | 0.82× |
|  | round trip, ms (median, client) | 0.873 | 0.915 | 0.95× |
|  | buffers, hit + read (median) | 7 | 9 | 0.78× |
|  | statements per request | 1 | 1 |  |

**100000 cases** (arbitration_rounds 19 rows, arbitration_statements 18 rows, arbitrations 100119 rows (counted inside the transaction, after the seed; all rolled back))

| query | field | before | after | ratio (before ÷ after) |
|---|---|---|---|---|
| `count_party` | plan (node, index) | `Aggregate › Seq Scan (arbitrations)` | `Aggregate › Bitmap Heap Scan (arbitrations) + Bitmap Index Scan idx_arbitrations_requested_by + Bitmap Index Scan arbitrations_bounty_id_key` |  |
|  | rows read / returned | 100119 / 1 | 40 / 1 | 2503× (rows read) |
|  | time, ms (median, server) | 9.60 | 0.119 | 80.7× |
|  | round trip, ms (median, client) | 10.83 | 0.898 | 12.1× |
|  | buffers, hit + read (median) | 2443 | 83 | 29.4× |
|  | statements per request | 1 | 1 |  |
| `list_party` | plan (node, index) | `Limit › Seq Scan (arbitrations) + Seq Scan (arbitration_statements) + Index Scan uq_arbitration_rounds (arbitration_rounds) [never executed]` | `Limit › Bitmap Heap Scan (arbitrations) + Bitmap Index Scan idx_arbitrations_requested_by + Bitmap Index Scan arbitrations_bounty_id_key + Seq Scan (arbitration_statements) + Index Scan uq_arbitration_rounds (arbitration_rounds) [never executed]` |  |
|  | rows read / returned | 100137 / 20 | 58 / 20 | 1726× (rows read) |
|  | time, ms (median, server) | 9.41 | 0.144 | 65.3× |
|  | round trip, ms (median, client) | 10.94 | 1.02 | 10.7× |
|  | buffers, hit + read (median) | 2444 | 84 | 29.1× |
|  | statements per request | 1 | 1 |  |
| `pending_party` | plan (node, index) | `Result › Bitmap Heap Scan (arbitrations) + Bitmap Index Scan idx_arbitrations_scan_due + Seq Scan (arbitration_statements) + Index Scan uq_arbitration_rounds (arbitration_rounds) [never executed]` | `Result › Bitmap Heap Scan (arbitrations) + Bitmap Index Scan idx_arbitrations_scan_due + Bitmap Index Scan idx_arbitrations_requested_by + Bitmap Index Scan arbitrations_bounty_id_key + Seq Scan (arbitration_statements) + Index Scan uq_arbitration_rounds (arbitration_rounds) [never executed]` |  |
|  | rows read / returned | 57 / 1 | 19 / 1 | 3.00× (rows read) |
|  | time, ms (median, server) | 0.033 | 0.125 | 0.26× |
|  | round trip, ms (median, client) | 0.942 | 0.889 | 1.06× |
|  | buffers, hit + read (median) | 7 | 66 | 0.11× |
|  | statements per request | 1 | 1 |  |

- not collected: statements per request of the route (`listMyArbitrations role=party` sends `CountPartyCases` and `ListPartyCases`; `/me` sends `CountPendingCases`; the request log's `db_queries` arrives with CI-O-007)
- reading: the list and the count of a party (`count_party`, `list_party`) read every case without the index; with it they read the user's cases only. At 1 000 cases the gain is 0.05 ms per statement and lost in the round trip (0.8 ms); at 10 000 it is about 0.9 ms (22–37× on the server, 2× on the round trip); at 100 000 it is about 9.5 ms (65–81×, 11–12× on the round trip). The index starts to matter from about 10 000 cases. **The red dot (`pending_party`, the party half of `CountPendingCases`, run on every `/me`) does not gain**: its condition on `status` already uses `idx_arbitrations_scan_due` (only the open cases), and with the new index the planner ANDs a second bitmap that costs more than it saves: 0.033 → 0.125 ms and 7 → 66 buffers at 100 000 cases. Small in time, but on the most frequent route; for a1 to decide whether the query should read the open cases first (CI-D entry of this PR).
- limits: a sandbox run shares its CPUs with the driver and its middleware with the other agents: before compares with after, it says nothing about capacity (docs/conventions.md §15). At 1 000 cases the user asked about has no case (ids from 4 999 on), so that size shows the cost of an empty answer.
