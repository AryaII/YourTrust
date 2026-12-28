# perf/ — NFR-PERF load scenarios (k6)

Owner: agent D (a3) for the scripts (AGENTS.md §3, from 2026-12-27); the owner runs the k6 report on the host
(NFR-PERF flips on that run, end of phase 3).

Targets (PRD ch. 9, kept in `config.json` and checked by `TestNfrPerf_TargetsAreThePRD`): read P99 ≤ 200 ms
(claim detail, hot list, plus search and the plugin lookup), write P99 ≤ 500 ms, read peak 2 000 QPS, error rate
< 0.1 %.

| File | What |
|---|---|
| `config.json` | the only source of routes (operationId, method, path), mixes, targets, load profiles (`full`, `smoke`) and seed sizes; `TestNfrPerf_RoutesAreInTheContract` checks every route against `api/openapi.yaml` |
| `lib.js` | shared k6 code: reads `config.json` and the seed file (`SharedArray`), builds each request variant, thresholds per route |
| `s1_read.js` | S1: lookup hit 20, lookup miss (pg_trgm "可能相关") 30, claim detail as guest 15 / as a user 10, hot list 15, search 10; ramp 2 min to 2 000 QPS, hold 10 min |
| `s2_write.js` | S2: like 60, credibility vote 30, comment 10; ramp 1 min to 200 QPS, hold 5 min |
| `s3_hot_vote.js` | S3: 1 000 different users vote on one claim at the same moment, once each; all 200, P99 < 500 ms |
| `.data/` | (not committed) `seed.json` with live tokens, mode 0600; k6 summaries `<scenario>-<profile>.summary.json` |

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

`make perf` signs fresh tokens (`seed-perf -tokens-only`) before each scenario, because each one must finish inside
15 minutes (`TestNfrPerf_RunsFitTheTokenLife`).

## Commands (owner, on the host)

Prerequisites: `.env` filled from `.env.example` with **`YT_ENV=dev`** (the seed refuses production), `make up`
healthy (server **and** worker running: the worker indexes claims and builds the hot list).

1. `make perf-seed` → `seed-perf: 2050 users (50 authors), 500 claims, tokens valid until …`. Wait 60 s so the
   hot list is recomputed and Elasticsearch has indexed the claims.
2. Smoke first, a few seconds per scenario: `make perf PROFILE=smoke` → three k6 summaries, every threshold ✓.
3. Full run: `make perf` (about 13 + 6 + 3 minutes) or one scenario at a time: `make perf SCENARIOS=s1_read`.
   Results: the k6 summary in the terminal and `perf/.data/<scenario>-full.summary.json`.
   Report only (CI-D-014 (2)): the write scenarios also print `report_write_within_300ms`, the share of
   successful writes (all write routes of the scenario together; failed requests are left out) answered within
   `targets.write_p99_report_ms` (300 ms); their combined P99 is within 300 ms exactly when it is ≥ 99 %. It has
   no threshold and never fails a run (the pass target stays 500 ms). Per route: the Go driver prints a
   `report only:` line for each write route.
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
