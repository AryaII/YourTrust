# Monitoring for the dev stack: Prometheus, Grafana, pg_stat_statements

Row 49 of `docs/deferred.md` (CI-O-007 (5), CI-O-009 (3), CI-O-010). It answers "what happens inside while k6
presses": k6 says that a route is slow, this says where the time goes.

| Piece | What it does | Where |
|---|---|---|
| `/metrics` of the API server and the worker | the numbers (`server/internal/platform/metrics/README.md`) | `:9102` inside the compose network, set in the root `docker-compose.yml` |
| Prometheus | reads both every 5 s and keeps 15 days | http://localhost:9090 |
| Grafana | one dashboard, "YourTrust overview", read from a file | http://localhost:3000 |
| `pg_stat_statements` | calls and time per SQL statement | `make pg-stat-top` |

## Use (owner, on the host; the stack runs)

```bash
make monitor-up      # creates the extension, starts both, checks both scrape targets; prints "monitoring: ok"
make pg-stat-reset   # before a measured run
make perf            # the k6 run (perf/README.md); watch the dashboard while it runs
make pg-stat-top     # after the run: the 15 statements with the most total time
make monitor-down    # stop; Prometheus keeps its data in the volume yourtrust-monitoring_promdata
```

The first `make up` after this change recreates the `postgres` container, because PostgreSQL loads
`pg_stat_statements` at start only. The data is kept; open connections (the agents' too) break for a few seconds.

## The dashboard

| Panel | Question it answers |
|---|---|
| Requests per second, P99 by route | which route is loaded, which one is slow |
| Failed requests (table), share of 5xx | where failures happen: route, method, status. The request itself is in the server log |
| Cache hit rate by cache | does the cache carry the read path (more than 90 %) |
| PostgreSQL pool connections | do requests wait for a connection (acquired = max) |
| Outbox rows waiting, Kafka lag | does the asynchronous path keep up |
| Dead letters, refused transitions | things that should stay at zero |
| CPU, memory, goroutines | is the process itself the limit |

The dashboard is a file (`grafana/dashboards/yourtrust-overview.json`); changes made in the browser are not saved.
To keep one, export the JSON from Grafana and replace the file in an owner PR.

## Choices and limits

- **A compose project of its own** (`yourtrust-monitoring`) on the stack's network: `make up`, `make smoke`, the
  skeleton tests and CI do not start or see it, and no agent needs it.
- **Development only.** Grafana has no login (anybody who reaches the port can edit); both ports are bound to
  127.0.0.1. Nothing here is a production setup: no alerts, no long-term storage, no access control.
- **Metrics are on in compose** (`YT_METRICS_ADDR` defaults to `:9102` there), with no host port and no Nginx route.
  A process started by hand keeps the default, off.
- **The extension lives in the `postgres` database**, not in the application database: the view covers every
  database of the server, and the application schema stays exactly what the migrations make it.
- **Licences.** Prometheus is Apache-2.0. Grafana is AGPL-3.0. Both run here as separate, unmodified programs from
  their official images; no YourTrust code links to them and no YourTrust image contains them. `AGENTS.md` §4 is
  about packages that become part of our code; this is a tool next to it. Whether that is acceptable is the owner's
  call, asked in the PR that added this directory; a commercial product would look at it again.
- ai-service exports no metrics yet (row 54).
