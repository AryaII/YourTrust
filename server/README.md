# server/ — Go API and worker (owners: A for `platform`, `ledger`, `bounty`, `arbitration`; B for the other modules)

Go 1.23 · Gin · pgx v5 + sqlc · golang-migrate · go-redis v9 · slog JSON logs. Module `github.com/AryaII/yourtrust/server`.

| Path | What |
|---|---|
| `cmd/api` | HTTP API. `api serve` (default), `api migrate up\|down\|version`, `api healthcheck URL`. `wire()` builds every module; the FR-AC-8 guest matrix (`guest_*_test.go`) walks every mounted route against `api/openapi.yaml` (kin-openapi): guest-callable → never `LOGIN_REQUIRED`; every other route → 401 `LOGIN_REQUIRED` without a token, with no database or Redis work. A new route is covered automatically; a route missing from the contract fails the test |
| `cmd/worker` | background jobs; each job file calls `register(Job{...})` from `init` (A: outbox relay, timeout scans, reconcile; B: cache/ES consumers); one-off commands call `registerCommand(name, run)` and run as `worker <name>` (B: `reindex-claims`, `make es-reindex`) |
| `internal/platform/config` | process config from `YT_*` variables (`.env.example`) |
| `internal/platform/logging` | JSON slog: `ts level service msg request_id user_id` |
| `internal/platform/httpx` | Gin engine, `X-Request-Id`, access log (with `db_queries`, `db_ms`, CI-O-007), panic → 500, standard error body, `/healthz`, `/readyz`, route groups `/api/v1`, `/admin/api/v1` |
| `internal/platform/errors` | `*Error{Status, Code, Message, Details}`; codes are the generated `oapi.ErrorCode` |
| `internal/platform/db` | pgx pool with the statement tracer of the request log (`README.md` there: what counts), `SELECT 1` ping, golang-migrate runner (bookkeeping table in schema `yt_migrate`, so `public` holds exactly the 44 contract tables) |
| `internal/platform/{redis,kafka}` | client + readiness ping (Kafka: TCP reachability until kafka-go arrives with the outbox relay, CI-031) |
| `internal/platform/{clock,ids,ns}` | clock interface + fake, ULID, the only place that builds namespaced names |
| `internal/platform/idempotency` | `Idempotency-Key` flow (conventions §6): Redis in-flight mark + `idempotency_keys` row in the business transaction; replay, 422 on reuse |
| `internal/platform/outbox` | write side of the transactional outbox: full envelope in `outbox_events.payload` (relay: M5) |
| `internal/platform/auth` | Middlewares, bundled in `Gates` (built once by `cmd/api/gates.go`, passed to modules): `Optional` for guest-callable reads (no header → guest, bad token → 401 `UNAUTHENTICATED`, never a silent guest), `Required` for login-only reads (no header → 401 `LOGIN_REQUIRED`), `RequireActive` for every write (`Required` + ban state from PostgreSQL through `AccountStatus` → 403 `ACCOUNT_BANNED`), `AdminOp(operationId)` for every operation of `/admin/api/v1` except its sign-in (no token → 401 `UNAUTHENTICATED`, user token → 403 `FORBIDDEN`, then the caller's admin roles read through `RoleSource` on every request: none of the operation's roles → 403 `FORBIDDEN`; the table operation → roles in `roles.go` equals the contract's `x-roles`, `TestNfrSec_AdminRoleTableMatchesContract`; `cmd/api` uses `NoAdminRoles` until the roles table exists, CI-A-035), `Admin`/`AdminOnly` the token step alone (test probes); HS256 JWT verifier (`aud=user` or `admin`, revocation list in Redis); per-user request limit `ratelimit.user_per_minute` (600/min per user id, 429 `RATE_LIMITED` + `Retry-After`) applied by every one of these middlewares right after it accepts a token, through a verifier wrapped with `Limited` (Redis Lua sliding window; Redis down → in-process window at half the limit, architecture 11.3; CI-A-009 (2b)); `authtest` for tests (CI-044, CI-B-001) |
| `internal/platform/params` | `config_params` reader (`Int` strict integers, `JSON` structured values), 30 s cache |
| `internal/platform/jsonx` | strict JSON field helpers (`IntLiteral` rejects 10.5, "10", 1e1; `Object`, `String`) |
| `internal/platform/testenv` | integration-test infrastructure from `YT_TEST_*` (build tag `integration`); `Statements(t, fn)` counts the statements a block sends (against N+1, CI-O-007) |
| `internal/platform/debugsrv` | pprof on its own listener when `YT_DEBUG_ADDR` is set (dev and ci only; `config.Load` refuses it elsewhere; CI-O-007) |
| `internal/account` | register, login, tokens, getMe (FR-AC-1); `api.go`: `Directory` (nickname on the caller's transaction); see its README |
| `internal/claim` | keyword search (pg_trgm + substring, `Searcher` with fallback, E36) and createClaim (FR-CL-2); `api.go`: `UserDirectory`; see its README |
| `internal/lookup` | `api.go`: `NormalizeURL` (testdata/url_normalize.json, CI-035); routes come with FR-PL-1/5; see its README |
| `internal/bounty` | bounty state machine table B1–B17 (`state.go`), publish B1 (FR-BT-1); `api.go`: `Directory` (claims and nicknames from B, temporary adapter `cmd/api/directory.go`, CI-040); see its README |
| `internal/ledger` | points ledger core (`api.go`: `Poster`, postings `P-TOPUP/PUBLISH/SETTLE/REFUND/RELEASE`), top-up, wallet, ledger list (FR-AC-3); see its README |
| `internal/platform/oapi` | **generated** types from `api/openapi.yaml` (`make gen`; oapi-codegen reads a 3.0 copy made by `tools/openapi30`) |
| `internal/<module>/` | `doc.go` + `module.go` (`Module()` registers routes). Other modules may use only what `api.go` declares |
| `tools/lintdeps` | `make lint-deps`: module boundary check |
| `tools/openapi30` | 3.1 → 3.0 converter used only as code-generator input (the contract stays 3.1) |
| `sqlc.yaml` | sqlc config; queries per module under `internal/<module>/queries/`. After every change to a query file run `make gen-sqlc` (sqlc v1.27.0 only; `make gen` also runs the two generators that read `api/openapi.yaml`, which the owner runs). Generated files are never edited by hand; the CI job `server` fails when the committed output differs |
| `make test-fr FR=<id>` | `tools/test_fr.py`: runs the feature's `test_pattern` from `docs/features.json` in Go (`-tags integration`), Python (integration tests included, e2e excluded) and TS, and fails when a language with a pattern ran no test (CI-A-018) |

```bash
make lint-deps
YT_PG_DSN=postgres://… make migrate        # or migrate-down
cd server && go test ./... && go run ./cmd/api
go test -tags integration -run 'Integration|FR_' ./...   # needs YT_TEST_PG_DSN (+ YT_TEST_REDIS_ADDR); skipped otherwise
```

**Phase 0 note:** `go.sum` is not committed yet. The agent sandbox could not download modules (the Go proxy
redirects to `storage.googleapis.com` and its IPs are outside the firewall allow-list; see `docs/contract-issues.md`
CI-031). Run `cd server && go mod tidy` once on a machine with network and commit `go.sum`.
