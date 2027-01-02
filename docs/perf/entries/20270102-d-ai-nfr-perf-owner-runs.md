# NFR-PERF: the three k6 scenarios on the large seed, run twice by the owner on the host — every threshold passed
- agent, PR: d-ai, #NNN (the PR that adds this file and flips NFR-PERF)
- kind: full run (no before and after: the acceptance run of NFR-PERF, PRD ch. 9, architecture 13.3)
- commits: run 1 on main `b4e79ba` (#306); run 2 on main after #304 (the owner gave no sha; inferred from the commit times, main's head at 16:01 was `699c9f3`, #307 at 16:00, which differs from #304's `10844a1` only in `docs/screens`). `git diff b4e79ba 699c9f3 -- server db perf` is empty: the same server code, the same scripts
- entry author: written by agent d-ai (NFR-PERF is D's feature) from the owner's figures; the runs themselves are the owner's
- machine: the owner's host (CPUs and memory: not collected, not in the owner's report); shared with: the dev middleware and the load generator (k6) on the same host
- data: the large perf seed, 100 500 claims (the default seed's 500 plus 100 000), `make perf` profile `full`, the skewed claim pick of CI-D-021 (95 % of `getClaim` and `lookupClaims/hit` on the 500 default claims)
- command: `tools/owner/yt-s1.sh all` (S1, S2, S3 once each per sitting; `make perf` underneath, `perf/README.md`)
- runs: two sittings on 2027-01-02, 13:23 (run 1) and 16:01 (run 2); one run per scenario per sitting; both numbers shown as run 1 / run 2
- measured: 2027-01-02, by the owner; figures from the owner's update in `docs/phase1-a3-brief.md` (2027-01-02, 2)

### S1, read: 750 s (120 s ramp to 2000/s, 600 s at 2000/s, 30 s ramp down), targets read P99 ≤ 200 ms, peak 2000 QPS, error rate ≤ 0.1 %

| | run 1 | run 2 |
|---|---|---|
| requests | 1 349 999 | 1 349 999 |
| achieved QPS over the 750 s | 1800.0/s | 1800.0/s |
| errors, dropped iterations | 0, 0 | 0, 0 |
| `lookupClaims` P99 | 11.9 ms | 9.6 ms |
| `getClaim` P99 | 4.1 ms | 4.0 ms |
| `getHotClaims` P99 | 3.3 ms | 2.9 ms |
| `searchClaims` P99 | 6.9 ms | 6.6 ms |
| `claim_page` cache hit rate (judged, > 90 %) | 93.28 % | 93.22 % |

1800.0/s is the mean over the whole 750 s, ramps included: (120 s × 1000 + 600 s × 2000 + 30 s × 1000) / 750 s = 1800/s, so the 600 s plateau ran at the offered 2000/s (0 dropped iterations).

### S2, write: 375 s (60 s ramp to 200/s, 300 s at 200/s, 15 s down), target write P99 ≤ 500 ms (300 ms report only)

| | run 1 | run 2 |
|---|---|---|
| requests | 67 499 | 67 500 |
| achieved QPS over the 375 s | 180.0/s | 180.0/s |
| errors, dropped iterations | 0, 0 | 0, 0 |
| `castVote` P99 | 8.0 ms | 9.2 ms |
| `createComment` P99 | 9.1 ms | 11.5 ms |
| `report_write_within_300ms` | 100 % | 100 % |

### S3, hot vote: 1000 users vote on one claim at the same moment, once each

| | run 1 | run 2 |
|---|---|---|
| errors | 0 | 0 |
| vote count mismatch | 0 | 0 |
| `castVote` P50 / P99 | 154.5 / 251.1 ms | 132.1 / 234.7 ms |

- server log (both runs): 0 lines with 'claim search', 0 ERROR lines; `SimilarClaims` 5 302 calls, mean 90.6 ms (run 1) / 5 293 calls, mean 95.6 ms (run 2).
- not collected: P50, P95 and max per route, and errors by status (the owner's report gives P99, error counts and the judged figures; `make perf` prints them on the host); server CPU and memory, PostgreSQL connections, `seq_scan`/`idx_scan`, outbox rows pending, consumer lag: not in the owner's report; whole-Redis `keyspace_hits`/`misses`: report only (CI-D-021), not in the update; CPUs and memory of the host: not reported.
- reading: every threshold of S1, S2 and S3 passed twice, exit 0 both times, with a wide margin (the slowest read P99 is 11.9 ms against 200 ms; the slowest write P99 outside S3 is 11.5 ms against 500 ms); S3, one row under 1000 concurrent writers, stays under the 500 ms write target at P99 with the count exact. The `claim_page` hit rate passes the 90 % of architecture 13.3 by about 3 points.
- limits: (1) S1's 400 titles for lookup misses are answered by the 60 s similar cache after their first call, so the misses measure the cached path more than the search (`SimilarClaims` ran 5 302 times in 750 s); (2) the claim pick is skewed (CI-D-021); the uniform pick (cold cache) was not run in these sittings; (3) one run per scenario per sitting, two sittings: the spread between the two is the only spread known; (4) load generator and server share one host, so the numbers are a floor of the host's capacity under this mix, not a capacity figure for another machine.
- observation, not a task: `HotClaims`, `HotInputs` and `VoteActivity` each ran about 68 480 times, the number of writes of S2 and S3 together (67 500 + 1 000 ≈ 68 500), and `HotClaims` returned 100 rows each time; nobody has read the code for why.
