# platform/gateway — checks for the edge Nginx (NFR-GW)

The gateway is `infra/nginx/nginx.conf` plus `infra/nginx/gen-cert.sh` (PRD 9 网关, architecture §4). This package
has no runtime code: its tests read the config without Docker and hold it to the contracts.

| What the gateway does | Where | Checked by |
|---|---|---|
| Reverse proxy: `/api/`, `/admin/api/`, `/healthz`, `/readyz` → `server:8080`; `/` → `web:80` (static Vite build); ai-service never exposed | `upstream`, `location` | `TestNfrGw_EveryAPIRouteIsProxiedAndLimited` (every OpenAPI path), `TestNfrGw_UpstreamsAndStatic` |
| Rate limits by IP, 429 `RATE_LIMITED` + `Retry-After`: guests 120/min, `POST /events` 30/min, login-type 10/min (seeded `config_params`, conventions §7) | `limit_req_zone`, `@yt_rate_limited` | `TestNfrGw_RateLimitZones`, `TestNfrGw_ErrorBodies` |
| Coarse limit on **every** request by client address, token or not: `yt_ip`, `ratelimit.ip_per_minute` = 1200/min (0005), burst 100, on top of the zones above (CI-A-009 (2a)). Named in every proxying location, because Nginx inherits `limit_req` only into a location with none of its own | `limit_req zone=yt_ip` | `TestNfrGw_EveryRequestUnderIPZone`, `TestNfrGw_EveryAPIRouteIsProxiedAndLimited` |
| HTTPS termination: 443 TLS 1.2/1.3, HTTP/2, port 80 → 301; self-signed dev certificate | `listen 443 ssl`, `gen-cert.sh` | `TestNfrGw_TLSTermination`, `TestNfrGw_GenCertMakesUsableCertificate` |
| Admin console and API only from loopback/private addresses (403 `FORBIDDEN`; production list: CI-A-009) | `allow`/`deny` | `TestNfrGw_AdminAllowList` |
| Internal API (`api/internal.openapi.yaml`) never routed: every `/internal/` path → 404 `NOT_FOUND` from Nginx itself, no upstream (`^~`, so no regex location wins) | `location ^~ /internal/` | `TestNfrGw_InternalAPINeverRouted` |
| Evidence materials bucket: `/yt-materials/` → `minio:9000` unchanged (path and query as sent, `Host $http_host` because SigV4 signs it), GET/HEAD/PUT only, 12m streamed bodies, `yt_ip` only. Presigned links are signed for `YT_MINIO_PUBLIC_URL` (`config.Config.MinIOPublicURL`, e.g. `https://localhost`), so the browser stays on https (integration finding 1, CI-B-006 (4); namespace buckets: CI-A-015) | `location ^~ /yt-materials/`, `upstream yt_minio` | `TestNfrGw_MaterialsBucketProxied`, `TestNfrGw_MinIOPublicURL` (config) |
| Upstream names resolved **at run time** (integration finding 6): `resolver 127.0.0.11 valid=5s ipv6=off` (Docker's embedded DNS), every `server ... resolve` with a `zone` per upstream, image pinned to `nginx:1.27.5-alpine` (`resolve` needs ≥ 1.27.3). A recreated `server`, `web` or `minio` (new address) is reached again within about 5 s without `nginx -s reload`; the upstream blocks and their keepalive pools stay. Idle connections are cached per address, so after a recreate with a new address none to the old container is reused; if Docker gives the new container the same address, one stale idle connection may still be picked (a GET is retried, a POST gets the edge's 503; this predates the change), and `keepalive_timeout 15s` keeps such connections short-lived. Chosen over a reload at the end of `make up`, which would not cover a plain `docker compose up -d server`, a recreate after a crash, or CI. `make smoke` 2c recreates `server` and `web` alone and expects 200 through the edge (WARN when the address did not change or could not be read) | `resolver`, `upstream ... zone`, `server ... resolve` | `TestNfrGw_UpstreamsResolveAtRunTime`, `TestNfrGw_SmokeRecreateStepNeverAborts` |
| Upstream down: API 503 `SERVICE_UNAVAILABLE` (JSON), site 503 static maintenance page | `@yt_unavailable`, `@yt_maintenance` | `TestNfrGw_ErrorBodies`, `TestNfrGw_MaintenancePage` |
| `X-Request-ID` kept or generated; `X-Forwarded-For` overwritten at the edge; timeouts; POST never retried; gzip (off on token responses) | `http` block | `TestNfrGw_ProxyHeadersTimeoutsGzip` |

Run: `cd server && go test -run TestNfrGw ./internal/platform/gateway/` (`make test-fr FR=NFR-GW` does not match the
`TestNfrGw` naming yet, CI-A-007). The running gateway is checked by `make smoke` section 2b (redirect, request id,
admin reachable from a private address, a real 429 body), which the CI job `compose-smoke` runs.

A request with any `Authorization` header is outside the guest zone (CI-A-009). A forged header is still under
`yt_ip` (1200/min per address, `TestNfrGw_EveryRequestUnderIPZone`), and the server refuses it with 401 before it
counts anywhere. A token the server accepts counts against the per-user limit `ratelimit.user_per_minute` (600/min per
user id, CI-A-009 (2b), `server/internal/platform/auth/ratelimit.go`; one gap: `searchClaims`, CI-A-014 (1)). Behind the Docker port mapping every client looks like the bridge gateway (172.x), so in dev all clients share
each per-address bucket (production needs the real client address, `docs/deferred.md` row 14). A load or e2e run
through the gateway is therefore capped at about 20 requests per second (burst 100) in total: it would measure
`yt_ip`, not the service, so `make perf` should target `server:8080` directly or account for the limit.

`make smoke` does not drive `yt_ip` to 429 (it would need about 1300 requests in a minute); the config test above is
the proof, and section 2b proves that a zone's 429 has the standard body.

When you change `nginx.conf`, run the tests: a new location needs a `limit_req` if it proxies the API, its own
`error_page 429/403/502…` if it sets any `error_page`, and the same allow list if it is under `/admin`.

Compose mounts the `infra/nginx` directory (not the single file) and starts Nginx with `-c` on the file in it, and
the Makefile puts the config's SHA-256 into the label `yt.nginx-conf-sha256`. After a `git pull` that changed
`nginx.conf`, `make up` therefore recreates Nginx by itself; `restart` also works (integration finding 3).
