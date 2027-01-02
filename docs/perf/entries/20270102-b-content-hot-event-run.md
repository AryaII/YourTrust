# hot-score-updater: an event run keeps or patches the ZSET instead of re-reading the top 100 and rewriting it when the list cannot change
- agent, PR: b-content (a2), #NNN (the PR that adds this file)
- kind: batch (one consumer run per event, docs/conventions.md §15 (c): the per-event statement and Redis rewrite removed where they cannot change the result)
- commits: before `20cbf0a` (origin/main: `server/internal/claim/hot.go` and `hot_integration_test.go` of that commit) → after `8b356f0`. The later review fixes (exactly `hot.top_n` members, lowest member above 0, the flag cleared before the first `UPDATE`) add conditions that send the run to the rebuild; in the two measured cases they change no statement and no Redis command, and they were not timed again
- machine: sandbox a2; shares the dev middleware (PostgreSQL, Redis) with the other agents' sandboxes, load not known
- data: the a2 namespace test database, shared by every test package: 59 845 normal claims (counted before the runs), more than 100 of them at hot_score 99 from other tests; each case adds its own 100 claims with 50 visible comments each (score 100, the whole top 100) and one target claim. Votes, comments: rows not counted (not collected)
- command: `cd server && YT_PERF_HOT_RUNS=200 go test -tags integration -count=1 -v -run TestPerfHotEventRun ./internal/claim/` (file `server/internal/claim/hot_event_bench_integration_test.go`, the same file on both sides: it calls only `Recompute`). Each run: one new comment on the target (not timed), then `Recompute(ctx, [target])` timed over real connections, statements counted with `db.WithStats`
- runs: 200 measured runs per case after 5 warm-up runs; four sittings alternating after/before within about 5 minutes; the median, P90 and max of each sitting are shown

Cases: **outside**: the target is not in the list and stays below its lowest member (S2: a write on a uniformly picked claim of 100 500). **listed**: the target is in the list and its score goes up (S3: every vote on one claim).

| sitting | case | before median / P90 / max, ms | after median / P90 / max, ms |
|---|---|---|---|
| 1 | outside | 8.131 / 10.195 / 14.052 | 9.503 / 14.268 / 60.935 |
| 1 | listed | 8.994 / 11.850 / 17.164 | 9.560 / 14.975 / 21.814 |
| 2 | outside | 7.701 / 9.352 / 20.630 | 5.904 / 7.017 / 13.581 |
| 2 | listed | 7.606 / 8.857 / 10.852 | 6.871 / 9.312 / 12.799 |
| 3 | outside | 7.979 / 9.968 / 16.890 | 5.703 / 6.929 / 59.785 |
| 3 | listed | 7.635 / 9.015 / 12.571 | 6.859 / 8.316 / 21.419 |
| 4 | outside | 9.720 / 13.691 / 17.385 | 5.661 / 6.720 / 16.053 |
| 4 | listed | 8.028 / 10.378 / 19.617 | 7.618 / 9.873 / 19.516 |

| | Before | After |
|---|---|---|
| statements per event run (BEGIN, VoteActivity, HotInputs, COMMIT, UPDATE, HotClaims) | 6 | 5 (no `HotClaims`) |
| rows returned by `HotClaims` per event run | 100 | 0 |
| Redis per event run | `MULTI`, `DEL`, `ZADD` of 100 members, `EXEC` | one pipeline: `ZCARD`, `ZRANGE 0 0 WITHSCORES`, `ZSCORE` of the claim; plus `ZADD XX` of one member when its score went up |
| plan of `HotClaims` | unchanged, not re-measured (no query added or changed; `idx_claims_hot`) | not run |

- not collected: buffers and `EXPLAIN` (no statement added or changed; one statement is no longer sent); CPU; the consumer lag of `hot-score-updater` under S2 and S3 (needs the owner's host run); how many S2 events take the kept path on the large seed (depends on the lowest score of the list on the host; with a uniform pick over 100 500 claims nearly every write touches a claim outside the top 100, which stays on the kept path when its new score is below that lowest score).
- reading: one statement and the 100-member ZSET rewrite are gone from every kept event run, and the tests prove the ZSET equals PostgreSQL's top 100 after each. Time: the outside case was 23 to 42 % faster in sittings 2 to 4 and 17 % slower in sitting 1; the listed case 5 to 10 % faster in sittings 2 to 4 and 6 % slower in sitting 1. In every sitting the after side ran first; sitting 1 was the first of the session, right after the package's full integration run. The spread between sittings is as large as the gain, so the time gain is "likely, not proven"; the statement and Redis counts are exact. `VoteActivity` and `HotInputs` still run once per event (CI-B-038).
- limits: sandbox run on shared middleware: the numbers compare before with after only and say nothing about the host's capacity; the runs are sequential, one event at a time, not under S2's load.
