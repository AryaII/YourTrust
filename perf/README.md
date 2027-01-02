# perf/ — NFR-PERF load scenarios (k6)

Owner: agent D (a3) for the scripts (AGENTS.md §3, from 2026-12-27); the owner runs the k6 report on the host
(NFR-PERF flips on that run, end of phase 3).

**NFR-PERF passed** on the owner's two k6 runs of 2027-01-02 (main `b4e79ba` and main after #304, large seed,
skewed pick, S1, S2 and S3 once each per sitting, every threshold met, exit 0): `docs/perf/entries/20270102-d-ai-nfr-perf-owner-runs.md`.

Targets (PRD ch. 9, kept in `config.json` and checked by `TestNfrPerf_TargetsAreThePRD`): read P99 ≤ 200 ms
(claim detail, hot list, plus search and the plugin lookup), write P99 ≤ 500 ms, read peak 2 000 QPS, error rate
< 0.1 %.

| File | What |
|---|---|
| `config.json` | the only source of routes (operationId, method, path), mixes, targets, load profiles (`full`, `smoke`) and seed sizes; `TestNfrPerf_RoutesAreInTheContract` checks every route against `api/openapi.yaml` |
| `lib.js` | shared k6 code: reads `config.json` and the seed file (`SharedArray`), builds each request variant, thresholds per route |
| `s1_read.js` | S1: lookup hit 20, lookup miss (pg_trgm "可能相关") 30, claim detail as guest 15 / as a user 10, hot list 15, search 10; ramp 2 min to 2 000 QPS, hold 10 min; the skewed claim pick and the judged `claim_page` line (CI-D-021) |
| `s2_write.js` | S2: like 60, credibility vote 30, comment 10; ramp 1 min to 200 QPS, hold 5 min |
| `s3_hot_vote.js` | S3: 1 000 different users vote on one claim at the same moment, once each; all 200, P99 < 500 ms, and afterwards the claim's like and dislike counts are exactly what the votes imply (below) |
| `s3_counts.js` | S3's plan and verdict (no k6 import): the value each voter sends, the expected counts, the comparison; `node perf/s3_counts_check.mjs` checks it without k6 |
| `summary.js` | the end-of-run text of every scenario (`handleSummary`, no k6 import): per route requests, achieved rate, errors by status, P50/P95/P99/max, every threshold with ✓/✗; `node perf/summary_check.mjs` checks it without k6 |
| `s1_cache.js` | S1's claim pick (CI-D-021) and its judged `claim_page` cache line (no k6 import); `node perf/s1_cache_check.mjs` checks it without k6 |
| `cache_stats.sh` | the Redis hits, misses and hit rate of each `make perf` scenario (`INFO stats` before and after; report only, see Commands) |
| `s6_steady.js`, `s7_fault.js`, `s8_spike.js` | the **report-only** scenarios S6 (a long steady run), S7 (one middleware stopped and started), S8 (a spike); never part of NFR-PERF (below) |
| `observe.js`, `observed.js` | their shared parts: timeline, tags, always-true thresholds and text (`observe.js`, no k6 import; `node perf/observe_check.mjs` checks it without k6), and the k6 side: config, probe of `/metrics`, cues (`observed.js`) |
| `outbox_pending.sh` | S7's outbox line: pending `outbox_events` before the run and whether they drain back after it (`make perf-fault` runs it) |
| `queries/` | measurement scripts for `make perf-queries` (below): `arbitrations_requested_by.sql` (migration 0018), `notifications_user_read.sql`, `claim_ids_of_batch.sql` (CI-B-027) |
| `.data/` | (not committed) `seed.json` with live tokens, mode 0600; k6 summaries `<scenario>-<profile>.summary.json`; the entries the two measurement tools write |

## How the load reaches the server

k6 runs in a container on the compose network and calls **the API server directly** (`http://server:8080`), not
the edge: Nginx allows one address 1 200 requests a minute (`ratelimit.ip_per_minute`), which caps a single load
machine at 20 QPS. The server's own limits still apply (600 requests, 30 votes, 10 comments per user per
minute), so the load is spread over 2 050 seeded users: at the S2 peak a voter averages about 6 writes a minute.
The edge limit is scenario S8 (later). CI-D-014.

## Seed

`worker seed-perf` (`server/cmd/worker/seed_perf.go`, dev and ci only):

1. 2 050 users `perf_uNNNN` (`perf.uNNNN@yourtrust.test`), **without a password**: nobody can log in as them.
   Users 0–49 write the claims; the others vote and comment, so no load request is a vote on one's own claim.
2. One access token per user, signed with `YT_JWT_SECRET` like the account module does, valid 15 minutes
   (`account.MaxAccessTTL`). The load never logs in (login is limited to 10 per address per minute).
3. 500 claims and 3 likes each through the **real API**, with Idempotency-Keys derived from the content (the title's
   hash, the claim id), so a changed `seed` config sends new keys and never a reused key with another body. A seed
   claim that was folded stops the seed (it would fail every load request on it). Outbox, Elasticsearch, the
   hot list and the page bindings (`https://perf.yourtrust.test/news/NNNN`) fill as in production. A repeated or
   interrupted run replays instead of duplicating.

### The large size: `make perf-seed SIZE=large`, `make perf-clean` (CI-O-009 (3), CI-D-018)

500 claims fit in memory, so a sequential scan does not show. `SIZE=large` first runs the default seed above
(unchanged), then adds `seed.large` of `config.json`: **100 000 claims** with the rows the four read routes touch,
inserted **directly** (the exception of CI-D-014 (5)), not through the API:

- each claim with its bound source `https://perf.yourtrust.test/large/NNNNNN` (normalised and hashed by
  `lookup.NormalizeURL`, so the lookup hit finds it), 3 likes and 2 comments of seeded voters, **3 evidence items**
  (CI-B-029 (1)) by three other authors of the set (never the claim's creator; support and refute alternate; body
  `压测证据 L000123-j：…`, source `…/large/000123/evidence/j`, no material), `vote_count`, `comment_count` and
  `evidence_count` set, so the claim detail reads `evidences` at a real size (300 000 rows); creation times one hour apart over the last 90 days, the newest an hour old (no like or comment in the future);
- titles `[压测] L000123 号：网传<城市><词><后缀>`: 400 distinct topics (10 cities × the 8 search terms × 5 suffixes),
  so the lookup miss's pg_trgm search does not match a quarter of the table;
- by 50 authors of their own (`perflarge_uNNNN`, no password), who create nothing else: that is how
  `make perf-clean` recognises the set (exactly the e-mails `perflarge.uNNNN@yourtrust.test`, and the title
  `[压测] L…` as well; a look-alike account is never matched);
- in batches of 5 000 claims, one transaction each, in order: an interrupted run continues where it stopped;
- no event rows and no outbox, so no consumer indexes them: **the search index is rebuilt from PostgreSQL** at the
  end, with the same `ESIndex.Rebuild` as `make es-reindex` (all claims, the alias moved to the new index). The hot
  list is recomputed from PostgreSQL by the worker's job within a minute, as for any claim.

The seed file then lists all 100 500 claims (about 28 MB; the large ones with `"author": -1`, after the 500 default
ones). **How S1 picks a claim** (CI-D-021, decided 2027-01-01): `getClaim` (both variants) and `lookupClaims/hit`
follow `scenarios.s1_read.claim_pick` of `config.json`: 95 % of the reads on the 500 claims of the default seed (the
first `seed.claims` of the file), 5 % uniformly on the other 100 000, as real traffic concentrates on a few popular
claims (architecture 1.1). `lookupClaims/miss` and the S2 writes pick uniformly from the whole list. On a file with
only the default claims every read lands on them. `make perf SCENARIOS=s1_read CLAIM_PICK=uniform` is the cold-cache
run of its own: uniform over all 100 500, almost every detail read is of a claim nobody read in the last minute (an
uncached page; its ceiling is a 23 % hit rate, CI-D-021); it reports P99 and errors as usual and is not judged on
the hit rate. The hit sends the claim's bound URL, the miss an unbound URL with the claim's topic as the page title. S3 takes user 0, an author of default claims only, as its checker for a large
claim.

Timing in the a3 sandbox (namespace a3, shared middleware on the owner's host, 2026-12-29, with the evidence of
CI-B-029 (1)): the large set 23 s (17 s without evidence), the index rebuild 7 s (105 238 documents), the whole
command 33 s with the 500 default claims already there (replays). `make perf-clean` 28 s (16 s without evidence).

**The owner's stack is also for manual testing**: the large set shows in the hot list and in search while it
exists. Remove it after the run with **`make perf-clean`**: per batch of claims, in one transaction, it deletes their
seeded evidence, likes, comments, sources and the claims, then rebuilds the search index and drops the large claims from
`perf/.data/seed.json` (the default size stays usable). It **refuses**, naming the table and deleting nothing at all
(the whole set is checked in one statement first; a reference added during the clean stops it at that batch, and
the claims deleted until then still leave the seed file and the index), while anything else refers to the set (evidence it did not seed, review panels, bounties, arbitrations, AI tasks and
traces, favourites, reports, tickets, approvals; and materials, tips, reports or tickets of a seeded evidence item): those carry points or state.
**How it tells its own evidence from other evidence**: an item counts as seeded only when all three hold: its author
is one of the set's authors (the exact e-mails above, who create nothing outside the set), its body starts with
`压测证据 L`, and it has no material. Anything else on a large claim, for example a tester's item, or one that copies
the mark from another account, makes it refuse. The claims of a batch are locked `FOR UPDATE`, so no evidence can be
added to them between the check and the delete; the delete repeats the three conditions, and a row it missed would
make the claim's delete fail on the foreign key instead of disappearing. One gap remains, as for comments before:
`reports` and `tickets` have no foreign key on `target_id`, so a report filed on a seeded item or a comment in the
moment between a batch's check and its delete would point at a deleted row. Tips and materials cannot: their foreign
keys fail the batch. Run `make perf-clean` while nobody is reporting load data.
**A large set seeded before CI-B-029 (1)** has no evidence on its existing claims, and a resumed seed would add
evidence only to the new ones: run `make perf-clean` once, then `make perf-seed SIZE=large`. It deletes any vote or comment on a
large claim, also one a load run or a tester added. The authors stay (the next large seed reuses them). Cached
copies disappear with their TTL: a claim page 60 s, a lookup hit of a large URL 10 min. Other options (a namespace
of its own for load runs) are in CI-D-018.

**What 100 000 claims show** (the Go driver, s1_read at only 200 QPS for 30 s, same sandbox, 0 errors): lookup miss
P50 281 ms, P99 575 ms; claim detail of a logged-in user P99 321 ms; lookup hit P99 270 ms; guest detail P99 198
ms; hot list 128 ms; search 135 ms. With 500 claims the same mix passed at 1 000 QPS. These are the scans CI-D-017
(4) gave a2. The same run again after a2's fix (#235) was merged: lookup miss P50 187 ms, **P99 374 ms (still over
200)**; claim detail of a user P99 56 ms; lookup hit 40 ms; guest detail 41 ms; hot list 13 ms; search 21 ms (one
run each, shared middleware: compare with care). At this size the lookup miss is the one route left over target.

`make perf` signs fresh tokens (`seed-perf -tokens-only`) before each scenario, because each one must finish inside
15 minutes (`TestNfrPerf_RunsFitTheTokenLife`).

## Commands (owner, on the host)

Prerequisites: `.env` filled from `.env.example` with **`YT_ENV=dev`** (the seed refuses production), `make up`
healthy (server **and** worker running: the worker indexes claims and builds the hot list).

1. `make perf-seed` → `seed-perf: 2050 users (50 authors), 500 claims, tokens valid until …`. Wait 60 s so the
   hot list is recomputed and Elasticsearch has indexed the claims. For the large size: `make perf-seed SIZE=large`
   → also `large set: 100000 claims …`, `search index rebuilt …` and `100500 claims`; after the runs `make
   perf-clean` (above).
2. Smoke first, a few seconds per scenario: `make perf PROFILE=smoke` → three k6 summaries, every threshold ✓.
3. Full run: `make perf` (about 13 + 6 + 3 minutes) or one scenario at a time: `make perf SCENARIOS=s1_read`.
   Results: the summary of `summary.js` in the terminal (the route fields of `docs/conventions.md` §15: requests,
   achieved rate over the whole run, ramp included, errors by status, percentiles, thresholds) and
   `perf/.data/<scenario>-full.summary.json`.
   Report only (CI-D-014 (2)): the write scenarios also print `report_write_within_300ms`, the share of
   successful writes (all write routes of the scenario together; failed requests are left out) answered within
   `targets.write_p99_report_ms` (300 ms); their combined P99 is within 300 ms exactly when it is ≥ 99 %. It has
   no threshold and never fails a run (the pass target stays 500 ms). Per route: the Go driver prints a
   `report only:` line for each write route.
   **S1's judged cache line** (CI-D-021 (3), `docs/conventions.md` §15): S1's summary ends, after the thresholds
   verdict, with
   `cache (s1_read, claim_page, judged; pick: <pick>): hits H, misses M, hit rate R %: passed|FAILED (architecture 13.3: above 90 %)`.
   H and M are the change of `cache_requests_total{cache="claim_page"}` (`platform/metrics`, one count per
   `getClaim` page read) from `setup()` to `teardown()`, read by k6 itself from the API server's `/metrics`
   (`METRICS_URL`, default `http://server:9102/metrics`, the compose network only; `PERF_METRICS=` changes it). Only
   this line judges the 90 %: NFR-PERF passes when every threshold of the three scenarios passes with the skewed
   pick and this line says `passed` (strictly above 90 %). It is a printed verdict, not a k6 threshold, so it does
   not change the exit code. Only `PROFILE=full` is judged: with `CLAIM_PICK=uniform` or `PROFILE=smoke` the line
   says `report only` and gives no verdict. A freshly started server exports no `cache_requests_total` until its
   first cache read, so a missing family before the run counts as zero (after the run it must be there). When
   `/metrics` cannot be read (metrics off: `YT_METRICS_ADDR` empty; the server restarted during the run) the line
   says `not collected` and why, and the k6 log has a warning `cache check: …`; the two reads of `/metrics` are not
   counted in `http_req_failed` or in any route. `node perf/s1_cache_check.mjs` checks the pick, the parsing and the
   line without k6.
   **Cache hit rate of the whole Redis instance** (report only, CI-O-009 (1); CI-D-021 (3)): after each scenario `make perf` prints
   `cache (<scenario>, whole Redis instance, report only): hits H, misses M, hit rate R %`: the difference of
   `keyspace_hits` and `keyspace_misses` of `INFO stats` (`perf/cache_stats.sh`, `redis-cli` inside the compose
   `redis` container) from before the scenario to after it. This line judges nothing (architecture 13.3's 90 % is judged by
   the line above). **These are the counters of the whole Redis instance**: every key and every client counts (the
   server's claim pages, lookup results, hot list and rate-limit counters, the worker's jobs, anybody else on that
   Redis), so the number is valid only while nothing else uses that Redis during the run; `getClaim` also reads the
   generation key `yt:claim:gen:<id>`, which exists only for an hour after a write, so this line counts extra misses
   (CI-D-021 (6)). The rate per cache is S1's judged line above. When Redis
   cannot be read the line says `not collected` and why (the agent sandbox has no Docker, and a namespace user may
   not run `INFO`, CI-D-017 (3)).
   **S3 checks the counts** (CI-O-009 (2)). k6 VUs share no memory, so `setup()` decides what each voter sends:
   it reads every voter's own vote (`my_votes`, these are the `getClaim` requests of the S3 summary) and assigns the
   opposite like value (dislike after a like, like after a dislike or none). The change to `like_count` and
   `dislike_count` is therefore known before the first vote. The counts are `ClaimStats`, which `getClaim` returns
   only to a user with a credibility vote on the claim, so a *checker* (another author's user, never a voter) casts
   one in `setup()` (fixed key per claim: a repeat replays it; its requests are tagged `s3_check` and count in no
   threshold). `teardown()` reads the counts (each read at most 10 s) every 2 s until they match or 70 s pass (one claim-page cache life
   plus jitter), then prints `s3_hot_vote counts: before … ; expected … ; after …: ✓/✗ (settled after N s)`. A
   mismatch fails the run (threshold `s3_count_mismatch count==0`, and `exec.test.fail`). It compares the API's
   counts with the votes sent: the API counts the PostgreSQL rows and serves them through the claim page cached in
   Redis, so a lost vote and a stale cache page that outlives the wait both fail it; it does not read PostgreSQL and
   Redis separately (there is no Redis vote counter to compare, CI-B-010 (1)). It assumes nothing else votes on
   that claim during the run; a failed vote also fails the count check (it was planned as a change).
4. Write the result into `docs/perf/` (architecture §13: environment, version, command, numbers, bottleneck).

If it fails: `network yourtrust_default not found` → the stack is not up or the compose project has another name:
`make perf PERF_NETWORK=<name>_default`. `seed tokens expire in …` → `make perf-tokens`. `not a version 1 seed
file` or `seeded users are gone` → `make perf-seed`. Many 401 → `YT_JWT_SECRET` changed since the seed: `make
perf-tokens`. Many 429 → a server limit was lowered in `config_params`; the scenarios do not measure limits.

Without k6 (the agent sandbox) the Go baseline driver sends the same mixes from the same seed file. Two
differences: its percentiles are nearest-rank (k6 interpolates, so on few samples the two differ slightly), and
it has no S3. Both paths pass a route at P99 ≤ target (PRD) and an error rate strictly below 0.1 % (architecture
13.3):

```
YT_PERF_BASE_URL=http://127.0.0.1:18080 YT_PERF_SCENARIO=s1_read YT_PERF_QPS=1000 YT_PERF_SECONDS=120 \
  go test -tags integration -count=1 -v -run '^TestNfrPerf_Baseline' ./cmd/worker/     # in server/
```

It prints, per route and per request variant, the requests, the achieved rate, the errors by status and the
percentiles. The driver itself is `server/cmd/worker/perf_driver.go`, shared with `make perf-compare`.

## Report-only scenarios: S6 steady, S7 fault, S8 spike (CI-O-016)

Three more scenarios of architecture 13.3, **report only** (owner decision 2027-01-02, CI-O-016): they are never
part of NFR-PERF's judgement, they declare no threshold that can fail (only always-true ones, `>=0`, which make k6
keep the per-phase and per-bucket numbers), every comparison with a target is printed as `observation: …`, and k6
exits 0 unless the script itself breaks (a broken config, a missing seed, expired tokens). Their summary starts with
`REPORT <scenario>:`, never `NFR-PERF `, so the owner's `yt-s1.sh` does not pick them up, and ends with
`end of REPORT <scenario>`. Same prerequisites, network, server and seed as `make perf` (Commands below); the
large seed is not needed.

**The load** of all three is architecture S6's mix, `scenarios.s6_steady.mix` of `config.json`: 70 % reads (lookup
hit 20, miss 15, detail as guest 15, as a user 10, hot list 5, search 5), 20 % votes (like 12, credibility 8), 10 %
comments; the claim pick of S1 (CI-D-021), the writes uniform. S7 and S8 take it by `mix_from`.

**What each reports.** Per route over the run (the table of `summary.js`, then one `observation:` line per route
against its target and one for the error rate); then a table per phase: requests, achieved rate, errors, error rate,
P50 and P99 of all routes; then the server per phase, from the API server's `/metrics` every `probe_s` seconds: the
maximum of RSS (`process_resident_memory_bytes`), heap in use (`go_memstats_heap_inuse_bytes`), goroutines
(`go_goroutines`), connections in use against the pool's limit (`db_pool_connections`), and in how many samples every
connection was in use. **The pool's waiting count is not exported** (`platform/metrics` exports the connections by
state only): the samples at the limit are the closest reading, and CI-D-024 asks for the count. When `/metrics`
cannot be read, the k6 log has one warning `probe: …` and the server table is empty.

| | `make perf-steady` (S6) | `make perf-fault MIDDLEWARE=…` (S7) | `make perf-spike` (S8) |
|---|---|---|---|
| load | 400/s (the writes, 120/s, are 60 % of the write peak, as architecture S6 asks) | 400/s | 300/s, then within 5 s 1 500/s (5 times) for 30 s, then back in 5 s |
| length (full) | `SEGMENTS` × 10 min, default 3 = 30 min (`SEGMENTS=6`: the hour of architecture S6) | 10 min | 5 min |
| phases | windows of 5 minutes | before 30–180 s, stopped 180–300 s, restarted 300–360 s, settled 360–600 s | before 30–120 s, spike 120–160 s, after 160–300 s |
| more | every window of the whole run and a `drift` line: P99, RSS, heap and goroutines of the first and last window and in how many steps each rose | a table per 10 s bucket, `first bucket with errors`, `recovered by itself`, and the outbox line | a table per 5 s bucket and `recovered by itself` |

`recovered by itself (report only): yes, from second X, N s after …` is the first bucket from which every later bucket
answered with an error rate under the larger of 0.1 % (`targets.max_error_rate`) and twice the `before` phase's,
and a P99 of all routes at most the larger of 200 ms (`read_p99_ms`) and 1.5 times the `before` phase's P99. The bar
comes from the run's own baseline because the mix has writes (target 500 ms): a fixed 200 ms would call a healthy
server "not recovered" whenever its writes are slower than that at rest. `no, not by the end of the run` names the
last bucket's numbers. S7 counts from the start cue, S8 from the end of the spike. In the smoke profiles a bucket has
about 100 requests, so one error is 1 %: read their recovery line with that in mind.

**Dropped iterations** (requests k6 could not start because every VU was busy, for example while requests hang on a
stopped dependency) are printed as one total for the run, not per phase; a phase whose `req/s` is below the offered
rate shows where they fell.

S6's first window of each segment starts after the 10 s ramp (it is 290 s long), so the drift line does not start
from a cold window.

**Why S6 runs in segments.** The seed's tokens live 15 minutes (`account.MaxAccessTTL`) and k6 cannot reload them
during a run, so `make perf-steady` runs `s6_steady.js` `SEGMENTS` times, signing fresh tokens before each. The
server keeps running; the load pauses for the seconds a segment change takes (the token signing and the start of
k6), and the minutes in the table leave those pauses out. Each segment writes its windows to
`perf/.data/s6_steady-<run>-seg<N>.json` and reads those of the earlier segments of the same run, so **the last
segment's summary has the whole run**; a segment that failed is named (`no windows from segment(s) …`).

**S7: you stop and start the middleware, not the script.** k6 never stops a container. One middleware per run:
`MIDDLEWARE=redis`, `elasticsearch` or `kafka` (the compose service of the same name). The k6 log prints, in
the terminal where `make perf-fault` runs:

```
CUE in 10 s (at second 180): docker compose stop redis
CUE NOW (second 180): docker compose stop redis
CUE in 10 s (at second 300): docker compose start redis
CUE NOW (second 300): docker compose start redis
```

Run each command **in a second terminal, in the repository folder, when its `CUE NOW` line appears** (the seconds
count from the start of the load, after k6's setup). The phases assume the commands ran on their cue; if one ran
late, the bucket table still shows when the errors began and ended. What to expect, from architecture 11.3, not
measured yet: Redis stopped, reads fall back to PostgreSQL and the rate limits to the process; Elasticsearch
stopped, search degrades and the lookup miss keeps its PostgreSQL path; Kafka stopped, the writes still succeed and
the outbox grows, then drains. Before the run `make perf-fault` reads the pending rows of `outbox_events`; after k6 ends
it reads them every 5 s for up to 180 s and prints `outbox (report only): pending before the run B, at the end of the
load E, back to B or fewer after N s` (or `still above B after 180 s`, or `not collected: …`). It is a count of rows,
read with the container's own `psql` (no password leaves the container). Wait until the middleware is healthy
again (`docker compose ps`) before the next run. Not covered here: ai-service (architecture S7 names it too; the
routes of this mix do not call it) and whether the search index catches up with the writes made while
Elasticsearch was stopped.

**S8** measures the API server under the spike. k6 calls the server directly, as every scenario here does, so the
edge's rate limit (architecture S8: "Nginx limits") is not part of it: one load machine is one address, which the
edge caps at 20 requests a second. At the spike the writes are 450/s, over the 200/s write peak, on purpose; comments
stay about 4.5 per voter per minute (the limit is 10), so a 429 is not expected.

### Commands (owner, on the host), and the lines to send back

Prerequisites: as for `make perf` (`make up` healthy, `make perf-seed` done, `YT_ENV=dev`). Smoke first:
`make perf-steady PROFILE=smoke SEGMENTS=2`, `make perf-fault PROFILE=smoke MIDDLEWARE=redis` (cues at seconds 30 and
50), `make perf-spike PROFILE=smoke`: each prints its `REPORT` block and exits 0.

1. `make perf-steady` (about 31 minutes) → three `REPORT s6_steady` blocks. **Send back** the last block, from the
   line `REPORT s6_steady:` to `end of REPORT s6_steady segment 3` (it holds every window and the `drift` line).
2. `make perf-fault MIDDLEWARE=redis` (about 11 minutes with the outbox wait), then the same with
   `MIDDLEWARE=elasticsearch` and `MIDDLEWARE=kafka`, one at a time, with the commands of the `CUE NOW` lines. **Send
   back** per run: the block from `REPORT s7_fault:` to `end of REPORT s7_fault`, the `outbox (report only):` line,
   and the seconds at which you actually ran the two commands if they were not on the cue.
3. `make perf-spike` (about 5 minutes). **Send back** the block from `REPORT s8_spike:` to `end of REPORT s8_spike`.

If it fails: as for `make perf` above. `MIDDLEWARE=…: one of redis, elasticsearch, kafka` → the value is not a key of
`scenarios.s7_fault.services`. A segment that fails stops `make perf-steady`; its earlier segments' files stay in
`perf/.data/`.

## Before-and-after numbers: `make perf-queries` and `make perf-compare` (CI-O-006)

`docs/conventions.md` §15 says when a pull request needs them and which fields; these two commands take them. Both
are development tools for your own namespace (they refuse unless `YT_ENV` is exactly `dev` or `ci`), never part of
CI's checks; their unit tests are (`TestNfrPerf_*` in `server/cmd/worker/perf_tools_test.go`,
`server/tools/perfqueries/` and `server/tools/perfkit/`). Each writes an entry `perf/.data/<date>-<agent>-<topic>.md`
in the format of `docs/perf/README.md`: copy it to `docs/perf/entries/`, fill in the first line, "shared with", the
reading and the PR number.

### Queries: `make perf-queries`

A program of its own, `server/tools/perfqueries` (`go run`), not a worker subcommand: it sends the SQL of your
script, as psql would, and the shipped binaries (`cmd/api`, `cmd/worker`) only send constant SQL
(`TestNfrSec_SQLIsParameterised`). It is never built into an image (owner decision 2026-12-29, CI-D-017 (7)).

```
YT_ENV=dev make perf-queries SCRIPTS="perf/queries/notifications_user_read.sql" VARS="rows=100000" [RUNS=20] [NAME=topic]
```

It runs each script on the database of `YT_TEST_PG_DSN` (your namespace's test database; nothing else may run on it:
a `DROP INDEX` holds an exclusive lock until the rollback), in **one transaction that always ends in ROLLBACK**,
with `lock_timeout` 5 s. Each measured statement runs once unmeasured, then `RUNS` times (at least 20): first the
plain statement, timed on the client with every row read (the **round trip**), then its `EXPLAIN (ANALYZE,
BUFFERS, FORMAT JSON)` (the **server time** and the plan). It prints one Markdown table: per statement the plan
(root node, then every scan with its index and table; a scan that never ran is marked), rows read (the scans' rows
plus the rows a filter or a recheck removed) and returned, the median server time, the median round trip, the
median buffers (shared hit + read), statements per request, and before ÷ after. The tables the plans read are
counted inside the transaction for the entry's "data" line.

**The smallest script it reads.** Plain SQL, one statement per `;` at the end of a line, plus marker comments, so that
`psql -f` still runs the same file:

```sql
BEGIN;                                   -- skipped: the tool owns the transaction (COMMIT is refused)
INSERT INTO … generate_series(1, :'rows'::int) …;   -- setup: everything before the first phase marker, run once
ANALYZE claims;
PREPARE q(bpchar) AS SELECT … WHERE creator_id = $1;  -- prepared, as sqlc's statements are
-- perf: after                           -- the state with the change
-- perf: query my_claims                 -- the next statement is measured (SELECT, EXECUTE, WITH, VALUES, …)
EXECUTE q('ZZ…01');
-- perf: before                          -- the state without it; plain statements after this marker run once
DROP INDEX idx_claims_creator;
-- perf: query my_claims                 -- the same name: one row of the table, before and after
EXECUTE q('ZZ…01');
-- perf: query page repeat=50            -- a batch's per-row side: sent 50 times per run, {i} = 1..50
EXECUTE one('ZZ' || lpad('{i}', 24, '0'));
ROLLBACK;                                -- skipped
```

`:'name'` is replaced by the quoted value of `VARS="name=value"`; `\echo` lines are ignored, other psql
meta-commands are refused. A `--` comment after the `;` is fine, and a `;` inside quotes or a `$$…$$` body does not
end a statement; two statements on one line are refused. `COMMIT`, `END`, `ABORT`, `PREPARE TRANSACTION`, a
`BEGIN`/`START` with options and a `ROLLBACK` other than the plain one or `ROLLBACK TO SAVEPOINT` are refused, and the
tool stops at once if the transaction is no longer open after any statement.

Reading the table: **rows read** is approximate (≈) where a node loops, because `EXPLAIN` gives the rows of one
loop rounded. A prepared statement may switch from custom to generic plans after five executions; when a later run
has another plan than the one shown, the cell says **plan changed** with the run and the new plan, and the median
times then mix the two. A measured `INSERT`/`UPDATE`/`DELETE` runs twice per run (plain and under `EXPLAIN
ANALYZE`), so its data grows over the runs: measure reads, or say so in the entry. `EXECUTE` takes no subquery as a parameter: wrap one in a `pg_temp` SQL function (as
`queries/arbitrations_requested_by.sql` does). `TestNfrPerf_QueryScriptsParse` checks every script in `queries/`.

### Routes: `make perf-compare`

```
YT_ENV=dev make perf-compare BASE=<commit> [ROUTES=getClaim/user,lookupClaims] [QPS=100] [SECONDS=30] [RUNS=3] [NAME=topic]
```

Prerequisites: `make perf-seed` has run on this namespace (the seed's users, claims and file), and nothing else
listens on `127.0.0.1:18090`. It refuses when `BASE` and the working tree are on different migration versions (it
names both), and when the database of `YT_PG_DSN` is on another version than both (`make migrate`). It exports
`server/` of `BASE` with `git archive` into a temporary directory (no worktree, nothing left behind), builds both
API servers with this toolchain and module cache, then runs `RUNS` rounds of before, after: each starts the server on
`127.0.0.1:18090` with this namespace's variables, `YT_LOG_LEVEL=info`, and a **signing key and gateway key made for
this comparison** (the seed users' tokens are signed with it in memory: neither the seed file nor `YT_JWT_SECRET` is
read or changed), waits for `/healthz`, sends 5 s of unmeasured warm-up, then `SECONDS` at `QPS` with the Go driver,
and stops the server.

**No order bias (CI-B-029 (2)).** Each build used to run after the other in the same order, so the second one found
the 60 s page and count caches of the first still warm: in a2's same-commit control of 2026-12-29 the second side was
21 % faster at P50 with identical code. Now, before **every** server start, the tool deletes this namespace's route
caches in Redis by the key patterns of the modules that own them (`claim.PageCacheKey`, `lookup.CacheKey`; their
READMEs name the keys): `yt:<ns>:claim:*` (the claim page, its generation, the counts), `yt:<ns>:lookup:*` (the bound
ids and their generation), and `yt:<ns>:rl:*` (rate-limit windows, which a write mix of the first build would
otherwise use up for the second). It uses `SCAN` and `UNLINK`, never `KEYS` or `FLUSHDB`, and refuses the comparison
if it cannot clear them, and it runs only in a namespace (`YT_NS` set): without one the patterns would also match the
keys of a namespace called `claim`, `lookup` or `rl`. It keeps `yt:<ns>:hot:claims` (the hot list itself: only the worker rebuilds it, and no
worker runs during a comparison), token revocations and idempotency records. Every run then starts cold and fills
its caches during its own warm-up. The order also alternates by round (before, after; then after, before; …), so
what cannot be cleared from here (the PostgreSQL buffer cache, the operating system's page cache) does not always
favour the same side: use an even `RUNS` for an exactly balanced order. The entry's "Runs" line names the patterns
and the keys cleared before each run.

**Run a same-commit control first** (`docs/conventions.md` §15): `make perf-compare BASE=HEAD` with a clean working
tree in `server/` (or with changes outside the API server only) compares a build with itself; every difference it
shows is noise, and a real comparison must beat it. Each run also prints its own `all` P50 and P99 on stderr, so
that an effect of the position (first or second in a round) can be told from one of the build.

Two controls after this change, in the a3 sandbox (namespace a3, shared middleware on the owner's host,
2026-12-29, default seed of 500 claims, `s1_read` mix, 100 QPS, 30 s per run):

| control | after − before, `all` P50 | P95 | P99 | keys cleared before a run |
|---|---|---|---|---|
| a2's, before this change (3 runs, same order every round) | −21 % | | | none |
| `RUNS=3` | −13 % | −20 % | −10 % | 500 before the first run, then 2 610–2 672 |
| `RUNS=4` | +9 % | +21 % | +37 % | 1 106 before the first run, then about 2 600 |

Per run (`RUNS=4`, `all` P50 in ms, in the order they ran): round 1 before 9.36, after 12.12; round 2 after 9.16,
before 7.24; round 3 before 8.54, after 8.27; round 4 after 8.19, before 7.53. The second build of a round was
still faster in 3 of the 4 rounds, but by 0.3 to 1.9 ms, not by a fifth; and the sign of the median difference
changes from one control to the next (−13 %, +9 %). So the large, steady advantage of the second build is gone; a
small position effect from what cannot be cleared (the PostgreSQL buffer cache) may remain, and alternating the
order spreads it over both builds. What is left is noise of the shared, remote middleware, about ±10 % at P50 and
±40 % at P99 in this sandbox for runs of 30 s at 100 QPS, with a downward drift over a session (round 1 was the
slowest for both builds). So in the sandbox a route comparison shows a change only when it is clearly larger than
that; for smaller effects use longer runs (`SECONDS=120`), more rounds (`RUNS=6`), or the owner's host. `ROUTES` takes route ids or `route/variant` of `config.json`'s scenarios with their weights;
without it, the mix of `s1_read`. The server under test runs **without a worker**: what the routes put in the outbox
stays pending (the entry shows it at the start and the end).

It also refuses when the address is already in use (a server of an interrupted run would answer instead), and when
warm-up + `SECONDS` + a minute exceeds the 15-minute token life.

Output, per route: a row before, a row after and a row `after − before` (for the achieved rate, the error rate and
P50/P95/P99/max, with the change in %): the offered and achieved rate, the requests, the error rate and the errors by
status (summed over the runs), P50/P95/P99/max (the median of the runs), on the `all` row the measured seconds (median)
and the requests dropped because every connection was busy (sum), the mean `db_queries` per request and the share of
`db_ms` in `latency_ms` from the server's own request log (`latency_ms` is logged as whole, truncated milliseconds, so
the share is printed only for routes of 5 ms or more), and the resources: the server's CPU (CPU seconds
per measured second, from `/proc`) and its maximum RSS; the maxima of 1 s samples of `pg_stat_activity`
(active, idle in a transaction, waiting on a lock); `seq_scan`/`idx_scan` per table over the measured seconds (good
to about a second at each end: a backend flushes its statistics about once a second); Redis `keyspace_hits`/`misses`;
the pending outbox rows.

**Not collected, and why** (the entry lists them):

| Field | Why | What it would need |
|---|---|---|
| `db_queries`, `db_ms` | a build from before a1's PR of CI-O-007 does not log them: "not collected" for that side | nothing: they appear once that PR is on both commits |
| Redis `keyspace_hits`/`misses` | a namespace's Redis user may not run `INFO` (in the sandbox: `NOPERM`); where it may, the numbers are the whole shared Redis, not this namespace | `+info` for the namespace user, or a run on the owner's host; per namespace only with counters in the server |
| consumer lag | the tool starts no worker and reads no Kafka offsets | `kafka_consumer_lag` exported by the worker (deferred row 49) |
| GC pauses, the wait for a pool connection | the server exports no metrics | the §8 metrics (deferred row 49), or `GODEBUG=gctrace=1` in the server's log |
| statement statistics | `pg_stat_statements` is not installed | the extension in the dev PostgreSQL (owner) |

### A CPU profile of a loaded route (`YT_DEBUG_ADDR`, CI-O-007)

From a1's PR of CI-O-007 on, the API server serves Go's pprof on a listener of its own when `YT_DEBUG_ADDR` is set
(dev and ci only; never the API port). To profile one route under load, in the sandbox:

1. Start the server with the listener: `cd server && YT_ENV=dev YT_HTTP_ADDR=127.0.0.1:18080 YT_DEBUG_ADDR=127.0.0.1:6060 go run ./cmd/api`.
2. Load only that route with the Go driver (`YT_PERF_ROUTES` narrows the scenario's mix), for longer than the
   profile, for example the lookup miss:
   `YT_PERF_BASE_URL=http://127.0.0.1:18080 YT_PERF_ROUTES=lookupClaims/miss YT_PERF_QPS=500 YT_PERF_SECONDS=60 go test -tags integration -count=1 -run '^TestNfrPerf_Baseline' ./cmd/worker/`
   (`make perf-compare` starts servers of its own without pprof: it measures, it does not profile).
3. While it runs: `go tool pprof -top -seconds 30 http://127.0.0.1:6060/debug/pprof/profile` (CPU), then
   `go tool pprof -top http://127.0.0.1:6060/debug/pprof/heap`; the goroutine count is the first line of
   `curl -s 'http://127.0.0.1:6060/debug/pprof/goroutine?debug=1'`. `-http=127.0.0.1:8081` instead of `-top`
   opens the flame graph.
4. Time spent waiting on the network to PostgreSQL does not show in a CPU profile: compare `db_ms` with
   `latency_ms` in the request log first; a route that waits more than it computes needs fewer round trips, not
   faster code.

The two slow routes of the first baseline (the lookup miss, the claim detail of a logged-in user) are the next step
of NFR-PERF once that PR is on main.

## First baseline (agent a3, 2026-12-27, Go driver, not k6)

**Machine**: the a3 sandbox container, 24 vCPU, 19 GiB RAM, WSL2 (Linux 6.6) on the owner's PC. The API server and
worker are built from this branch (`go build`, `YT_ENV=dev`, log level warn) and run **in the sandbox**, together
with the load driver (same CPUs). PostgreSQL, Redis, Kafka and Elasticsearch are the shared dev middleware on the
host (namespace a3), reached over the container network, and other agents may use them at the same time. Pool:
pgx default (max(4, CPUs) = 24 connections). Seed as above. Each run starts after a 5 s unmeasured warm-up.

| Run | Offered | Sent | Errors | P50 | P95 | P99 | max | Verdict |
|---|---|---|---|---|---|---|---|---|
| S1 read, 60 s | 500 QPS | 30 000 | 0 | 4.5 | 12.0 | 17.6 | 48 | pass |
| S1 read, 120 s | 1 000 QPS | 120 000 | 0 | 7.7 | 20.8 | 29.1 | 91 | pass, every route P99 ≤ 34 ms |
| S1 read, 120 s | 2 000 QPS | 240 000 | 0 | 10.7 | 101.0 | 201.9 | 472 | **fail**: lookupClaims P99 215 ms |
| S1 read, 60 s | 2 000 QPS | 118 107 | 1 105 (503) | 14.5 | 1 312 | 2 000 | 2 599 | **fail**: tails reach the 2 s lookup timeout (E13), 1 893 dropped |
| S1 read, 60 s | 2 000 QPS | 120 000 | 0 | 11.4 | 50.3 | 173.6 | 478 | **fail**: lookup miss P99 272 ms, detail as a user 263 ms |
| S2 write, 60 s | 200 QPS | 12 000 | 0 | 23.9 | 40.9 | 87.1 | 173 | pass (castVote P99 88, createComment 83), no 429 |

(milliseconds; all routes together unless noted). The third 2 000 QPS run by route and variant: lookup hit P99 128,
lookup miss 272, detail guest 29, detail user 263, hot list 137, search 138.

**Reading.** In this setup the knee is between 1 000 and 2 000 QPS. The two slow paths at 2 000 QPS are the
pg_trgm lookup ("可能相关", a similarity query on every miss) and the claim detail of a logged-in user (more work
per request than a guest's: the caller's votes and the stats; not profiled yet). During two 2 000 QPS runs `top`
showed the API at about 2 of 24 CPUs and the machine 55–60 % idle, and one `pg_stat_activity` sample showed only 2
active connections; so the likely limit is the latency of each round trip to the remote middleware, not CPU and
not the pool. A profile (pprof) is the next step before any change. Runs at 2 000 QPS
vary a lot (one of three collapsed), because the middleware is shared. These numbers are a first baseline, not the
NFR-PERF report: that is the owner's k6 run on the host with the stack in compose.

Not measured yet (CI-D-014): S3 under k6 (the Go driver has no "all at once" mode), cache hit rate, PG/Redis vote
consistency after S2, S4–S8.
