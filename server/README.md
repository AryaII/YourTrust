# server/ — Go API and worker (owners: A for `platform`, `ledger`, `bounty`, `arbitration`; B for the other modules)

Go 1.23 · Gin · pgx v5 + sqlc · golang-migrate · go-redis v9 · slog JSON logs. Module `github.com/AryaII/yourtrust/server`.

| Path | What |
|---|---|
| `cmd/api` | HTTP API. `api serve` (default), `api migrate up\|down\|version`, `api healthcheck URL` |
| `cmd/worker` | background jobs; each job file calls `register(Job{...})` from `init` (A: outbox relay, timeout scans, reconcile; B: cache/ES consumers) |
| `internal/platform/config` | process config from `YT_*` variables (`.env.example`) |
| `internal/platform/logging` | JSON slog: `ts level service msg request_id user_id` |
| `internal/platform/httpx` | Gin engine, `X-Request-Id`, access log, panic → 500, standard error body, `/healthz`, `/readyz`, route groups `/api/v1`, `/admin/api/v1` |
| `internal/platform/errors` | `*Error{Status, Code, Message, Details}`; codes are the generated `oapi.ErrorCode` |
| `internal/platform/db` | pgx pool, `SELECT 1` ping, golang-migrate runner (bookkeeping table in schema `yt_migrate`, so `public` holds exactly the 44 contract tables) |
| `internal/platform/{redis,kafka}` | client + readiness ping (Kafka: TCP reachability until kafka-go arrives with the outbox relay, CI-031) |
| `internal/platform/{clock,ids,ns}` | clock interface + fake, ULID, the only place that builds namespaced names |
| `internal/platform/{idempotency,outbox}` | empty in Phase 0 (agent A) |
| `internal/platform/oapi` | **generated** types from `api/openapi.yaml` (`make gen`; oapi-codegen reads a 3.0 copy made by `tools/openapi30`) |
| `internal/<module>/` | `doc.go` + `module.go` (`Module()` registers routes; none yet). Other modules may use only what `api.go` declares |
| `tools/lintdeps` | `make lint-deps`: module boundary check |
| `tools/openapi30` | 3.1 → 3.0 converter used only as code-generator input (the contract stays 3.1) |
| `sqlc.yaml` | sqlc config; queries per module under `internal/<module>/queries/` |

```bash
make lint-deps
YT_PG_DSN=postgres://… make migrate        # or migrate-down
cd server && go test ./... && go run ./cmd/api
```

**Phase 0 note:** `go.sum` is not committed yet. The agent sandbox could not download modules (the Go proxy
redirects to `storage.googleapis.com` and its IPs are outside the firewall allow-list; see `docs/contract-issues.md`
CI-031). Run `cd server && go mod tidy` once on a machine with network and commit `go.sum`.
