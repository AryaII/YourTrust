# NFR-GW: gateway rules checked by parsing nginx.conf, since agents cannot run Docker
- agent: a-ledger
- feature: NFR-GW
- type: trade-off
- context: finish the edge Nginx (PRD 9 网关) and prove it without `nginx -t` or containers.
- problem / decision: the phase-0 config lacked gzip, the admin IP restriction (architecture §4), JSON bodies for Nginx's own 403/502-504, and passed on a client-sent X-Forwarded-For. A text grep cannot tell which location a URL lands in.
- how found: reading PRD 9 and architecture §4 against the config; mutation runs (drop `limit_req` on `/api/`, guest rate 100, admin block without `allow`) each turned a TestNfrGw_* red.
- fix / choice: a small Nginx config parser plus a resolver that follows Nginx's order (`=`, longest prefix, `^~`, first regex); every OpenAPI path is resolved and must reach `yt_api` under the right zone. Not taken: a Docker-only check, which would leave the PR unverified here.
- result: 10 TestNfrGw_* tests green in 0.15 s; `make smoke` 2b now checks redirect, request id, admin reachability and a real 429 body.
- follow-up: CI-A-009 (production admin allow list; any Authorization header skips the guest IP limit).
