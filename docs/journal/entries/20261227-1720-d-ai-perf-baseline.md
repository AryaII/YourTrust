# NFR-PERF: k6 scenarios, a seed through the real API, and a first baseline whose knee is 1 000–2 000 QPS / k6 场景、走真实接口的种子数据、首个基线：拐点在 1000–2000 QPS
- agent: d-ai
- feature: NFR-PERF
- type: perf (+ bug, trade-off)
- context: k6 S1/S2/S3 from one `perf/config.json`; `worker seed-perf` makes 2 050 password-less users, signs their tokens, creates 500 claims + 1 500 likes via the API. / 三个 k6 场景共用 `perf/config.json`；种子命令建 2050 个无密码用户、签令牌，经接口建 500 条说法和 1500 个赞。
- problem / decision: through Nginx one address gets 1 200 req/min, so the load goes to `server:8080` directly; login is IP-limited, so tokens are signed by the seed. / 经过 Nginx 每地址每分钟只有 1200 次，所以直连 `server:8080`；登录按地址限流，所以令牌由种子签发。
- how found: first real seed run failed `claim 1: answer without an id`: createClaim returns `ClaimDetail` (`claim.id`); my fake API had returned a top-level `id`. / 第一次真实运行失败：createClaim 返回 `ClaimDetail`（`claim.id`），而测试里的假接口返回顶层 `id`。
- fix / choice: read `claim.id`, fake API now answers the contract shape; Go stdlib driver for the sandbox (no k6) rather than installing a binary. / 改读 `claim.id`，假接口按契约返回；沙箱没有 k6，用 Go 标准库驱动，不装二进制。
- result: S1 1 000 QPS P99 29 ms ✓; 2 000 QPS P99 174–202 ms overall, lookup miss 272 ms and user detail 263 ms ✗ (1 of 3 runs collapsed to 503 at the 2 s lookup timeout); S2 200 QPS P99 87 ms ✓. API ≈ 2/24 CPUs. / S1 1000 QPS P99 29 ms 通过；2000 QPS 整体 174–202 ms，未命中查询 272 ms、登录用户详情 263 ms 未通过（三次中一次在 2 秒超时处崩成 503）；S2 200 QPS P99 87 ms 通过。API 约用 2/24 核。
- follow-up: CI-D-014; owner's k6 run on the host; pprof of lookup miss before tuning. / CI-D-014；负责人在主机上跑 k6；调优前先对未命中查询做 pprof。
