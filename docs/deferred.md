# 延后事项清单 / Deferred items

规则：每个里程碑结束时看一遍本表；标 M8 的项在 M8 开始时先做（安全加固就在这一步），没清零 M8 不算出口。
Rule: review this table at every milestone exit. M8 items are done first when M8 starts (this is the security hardening step); M8 does not exit while one is open.

| # | 事项 / Item | 最晚 / Latest by | 状态 / State | 出处 / Source |
|---|---|---|---|---|
| 1 | 网站刷新令牌从 localStorage 改为 HttpOnly、Secure、SameSite=Strict cookie / Move the web refresh token from localStorage to an HttpOnly, Secure, SameSite=Strict cookie | M8 出口前，且任何公开部署前 / M8 exit and any public deployment | 已决定，待做 / decided, to do | CI-C-001 (1) |
| 2 | CI 增加 MinIO，让现在被跳过的 5 个 MinIO 测试运行 / Add MinIO to CI so the 5 skipped MinIO tests run | M2 出口 / M2 exit | 建议 / proposed | #49 |
| 3 | compose 缺 YT_MINIO_PUBLIC_ENDPOINT，浏览器打不开 minio:9000 的链接 / compose lacks YT_MINIO_PUBLIC_ENDPOINT, browsers cannot open minio:9000 links | M4 上传联调前 / before M4 upload integration | 建议 / proposed | #49 |
| 4 | createEvidence 在数据库事务里调用 MinIO（最长 3 秒），并发高时会占满连接池 / createEvidence calls MinIO inside a DB transaction (up to 3 s) and can exhaust the pool | M8 压测前先复现再改 / reproduce in M8 load test, then fix | 建议 / proposed | #49 |
| 5 | 上传后从未使用的对象没有清理规则 / No cleanup for uploaded but unused objects | M8 | 待定 / open | CI-B-007 (4) |
| 6 | `make test-fr` 匹配不到 NFR 测试却显示通过 / `make test-fr` matches no NFR test yet passes | 下一个 owner PR / next owner PR | 待定 / open | CI-A-007 |
| 7 | CI-B-006 第 3 项 / CI-B-006 item (3) | M5 前 / before M5 | 待定 / open | CI-B-006 (3) |
