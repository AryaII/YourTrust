# 重建 server 后 Nginx 仍连旧地址，/healthz 503 / After server was recreated Nginx kept its old address, /healthz 503
- agent: a-ledger
- feature: none (infra, gateway; integration finding 6)
- type: bug, trade-off
- context: 中文：负责人主机合并 #112 后 `make up` 重建了 server，所有容器健康，`make smoke` 却失败。English: on the owner's host, after merging #112, `make up` recreated server; every container was healthy but `make smoke` failed.
- problem / decision: 中文：`upstream yt_api { server server:8080; }` 只在 Nginx 启动时解析一次；新容器换了地址，Nginx 配置没变所以没重建，一直连旧地址（503）。English: `upstream yt_api { server server:8080; }` is resolved once when Nginx starts; the new container got a new address, and Nginx, whose config had not changed, was not recreated and kept the old one (503).
- how found: 中文：负责人报告；`nginx -s reload` 可以恢复。English: the owner's report; `nginx -s reload` fixed it.
- fix / choice: 中文：运行时解析：`resolver 127.0.0.11 valid=5s`、每个 upstream 加 `zone` 和 `server ... resolve`（Nginx ≥ 1.27.3，镜像固定为 1.27.5），upstream 块和 keepalive 保留。没有采用 `make up` 末尾 reload：直接 `docker compose up -d server`、崩溃后重建、CI 都覆盖不到。也没有用 `set $u` + `proxy_pass http://$u`：那样会失去 upstream 块和 keepalive。English: run-time resolution: `resolver 127.0.0.11 valid=5s`, a `zone` and `server ... resolve` in every upstream (Nginx ≥ 1.27.3, image pinned to 1.27.5); the upstream blocks and keepalive stay. Rejected: a reload at the end of `make up` (misses a plain `docker compose up -d server`, a recreate after a crash, and CI); `set $u` + `proxy_pass http://$u` (loses the upstream block and keepalive).
- result: 中文：`TestNfrGw_UpstreamsResolveAtRunTime` 通过，对旧配置会失败；`make smoke` 新增 2c（单独重建 server 和 web 后经边缘访问 200）。沙箱没有 Docker 和 nginx，未在真实栈上验证。English: `TestNfrGw_UpstreamsResolveAtRunTime` passes and fails on the old config; `make smoke` gains 2c (recreate server and web alone, then 200 through the edge). No Docker or nginx in the sandbox, so not verified on a real stack.
- follow-up: none
