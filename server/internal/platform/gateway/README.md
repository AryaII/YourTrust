# platform/gateway — checks for the edge Nginx (NFR-GW)

The gateway is `infra/nginx/nginx.conf` plus `infra/nginx/gen-cert.sh` (PRD 9 网关, architecture §4). This package
has no runtime code: its tests read the config without Docker and hold it to the contracts.

| What the gateway does | Where | Checked by |
|---|---|---|
| Reverse proxy: `/api/`, `/admin/api/`, `/healthz`, `/readyz` → `server:8080`; `/` → `web:80` (static Vite build); ai-service never exposed | `upstream`, `location` | `TestNfrGw_EveryAPIRouteIsProxiedAndLimited` (every OpenAPI path), `TestNfrGw_UpstreamsAndStatic` |
| Rate limits by IP, 429 `RATE_LIMITED` + `Retry-After`: guests 120/min, `POST /events` 30/min, login-type 10/min (seeded `config_params`, conventions §7) | `limit_req_zone`, `@yt_rate_limited` | `TestNfrGw_RateLimitZones`, `TestNfrGw_ErrorBodies` |
| HTTPS termination: 443 TLS 1.2/1.3, HTTP/2, port 80 → 301; self-signed dev certificate | `listen 443 ssl`, `gen-cert.sh` | `TestNfrGw_TLSTermination`, `TestNfrGw_GenCertMakesUsableCertificate` |
| Admin console and API only from loopback/private addresses (403 `FORBIDDEN`; production list: CI-A-009) | `allow`/`deny` | `TestNfrGw_AdminAllowList` |
| Internal API (`api/internal.openapi.yaml`) never routed: every `/internal/` path → 404 `NOT_FOUND` from Nginx itself, no upstream (`^~`, so no regex location wins) | `location ^~ /internal/` | `TestNfrGw_InternalAPINeverRouted` |
| Upstream down: API 503 `SERVICE_UNAVAILABLE` (JSON), site 503 static maintenance page | `@yt_unavailable`, `@yt_maintenance` | `TestNfrGw_ErrorBodies`, `TestNfrGw_MaintenancePage` |
| `X-Request-ID` kept or generated; `X-Forwarded-For` overwritten at the edge; timeouts; POST never retried; gzip (off on token responses) | `http` block | `TestNfrGw_ProxyHeadersTimeoutsGzip` |

Run: `cd server && go test -run TestNfrGw ./internal/platform/gateway/` (`make test-fr FR=NFR-GW` does not match the
`TestNfrGw` naming yet, CI-A-007). The running gateway is checked by `make smoke` section 2b (redirect, request id,
admin reachable from a private address, a real 429 body), which the CI job `compose-smoke` runs.

Known gap (CI-A-009): a request with any `Authorization` header is outside the guest zone, and the server has no
general per-user limit yet (`ratelimit.user_per_minute` is unread), so such traffic is only limited on `/events` and
the login-type routes. Behind the Docker port mapping every client looks like the bridge gateway (172.x).

When you change `nginx.conf`, run the tests: a new location needs a `limit_req` if it proxies the API, its own
`error_page 429/403/502…` if it sets any `error_page`, and the same allow list if it is under `/admin`.
