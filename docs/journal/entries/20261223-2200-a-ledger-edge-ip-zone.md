# The coarse per-IP edge zone must be named in every location, not inherited

- agent: a-ledger (a1) · feature: NFR-GW extension, CI-A-009 (2a) · trigger: design trade-off
- context（中）：新增 Nginx 区 `yt_ip`（`ratelimit.ip_per_minute` = 1200/分钟，迁移 0005），覆盖所有请求，有没有 `Authorization` 头都一样。/ (EN) New Nginx zone `yt_ip` (`ratelimit.ip_per_minute` = 1200/min, migration 0005) over every request, with or without an `Authorization` header.
- decision（中）：Nginx 只在一个 location 自己没有任何 `limit_req` 时才继承上层的；写在 server 层会漏掉所有已有限流区的 location。所以每个转发的 location 都显式写 `yt_ip`（burst 100，一次页面加载碰不到），测试禁止 http/server 层出现 `limit_req`。三个静态站 location 因此也要补 `error_page 429`。/ (EN) Nginx inherits `limit_req` only into a location that has none; a server-level line would miss every location that already names a zone. So each proxying location names `yt_ip` itself (burst 100, a page load never meets it), and the test forbids `limit_req` at http/server level. The three static-site locations therefore also need their own `error_page 429`.
- proof（中）：删掉 `location /` 的 `yt_ip` 行，`TestNfrGw_EveryRequestUnderIPZone` 失败；恢复后通过。/ (EN) Removing the `yt_ip` line from `location /` fails `TestNfrGw_EveryRequestUnderIPZone`; restoring it passes.
- risk（中）：开发环境经 Docker 端口映射，所有客户端共用一个地址桶（`docs/deferred.md` 第 14 条）。/ (EN) In dev, behind the Docker port mapping, all clients share one address bucket (`docs/deferred.md` row 14).
- follow-up: server per-user limit on Redis, CI-A-009 (2b), next PR.
