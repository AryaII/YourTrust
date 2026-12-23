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
| 8 | CI 增加 Kafka，让 Kafka 的转发和分发器集成测试在 CI 里运行（现在只在本地跑）/ Add Kafka to CI so the relay and dispatcher integration tests run there (today only locally) | M5 出口 / M5 exit | 建议 / proposed | #55 |
| 9 | 转发：永远发不出的坏行会让整个转发降速，超大行每轮打 ERROR 日志 / Relay: a row that can never be sent slows the whole relay, and an oversized row logs ERROR every pass | a3 的下一个 PR，死信队列在 M5 / a3's next PR; dead-letter queue in M5 | 已派给 a3 / assigned | #55 |
| 10 | 每次 `make gen` 后更新 `ClaimSummary.vote_count` 等描述文字（CI-C-002 (3)）和积压的契约文字 / Description-only contract text that needs `make gen` (CI-C-002 (3) and the other pending wording) | 下一个契约 PR / next contract PR | 待做 / to do | CI-C-002, CI-A-006, CI-B-003, CI-B-006, CI-C-003 (2), CI-B-008 (3) |
| 11 | web 测试变慢：整页渲染的测试单条约 4 s（单独跑），`search.test.tsx` 27 条共 63.7 s；#58 已把 testTimeout 调到 20 s。以后把重测试改成只渲染被测页面或拆开 / Web tests are getting slow: a full-page test takes about 4 s alone and `search.test.tsx` (27 tests) 63.7 s; #58 raised testTimeout to 20 s. Later: render only the page under test, or split the heavy tests | M4 出口 / M4 exit | 建议 / proposed | #58 |
| 12 | M4 联调完成后契约冻结：只做兼容新增（加可选字段、加接口），破坏性改动（删除、改名、改类型）走 `/v2` / After M4 integration the contract is frozen: only compatible additions (optional fields, new operations); breaking changes (remove, rename, change type) go to `/v2` | M4 出口 / M4 exit | 已决定 / decided 2026-12-22 | CI-C-002 |
| 13 | 暂缓的功能：后台 FR-AD-1 至 FR-AD-10，举报与处罚 FR-MD-1 至 FR-MD-6（共 16 个）。评审 FR-RV 和仲裁 FR-AR 保留。agent 不要挑这 16 个 / Postponed features: admin console FR-AD-1 to FR-AD-10 and reports and penalties FR-MD-1 to FR-MD-6 (16 in all). Review (FR-RV) and arbitration (FR-AR) stay. Agents do not pick these 16 | 其余功能完成后 / after the other features | 已决定 2026-12-23 / decided 2026-12-23 | 负责人 / owner |
| 14 | 生产环境：后台 IP 白名单的地址，以及让 Nginx 拿到真实客户端地址（`set_real_ip_from`、`real_ip_header`，或 host 网络）/ Production: the admin IP allow list, and letting Nginx see the real client address | 任何公开部署前 / before any public deployment | 已决定 2026-12-23 / decided 2026-12-23 | CI-A-009 (1) |
| 15 | `api/internal.openapi.yaml` 加入 Redocly lint，并决定是否从它生成代码；先把 `yt-gen.sh`（容器里跑 `make gen`）在宿主机跑通 / Add `api/internal.openapi.yaml` to the Redocly lint and decide whether to generate code from it; first get `make gen` in containers working on the host | M8 | 建议 / proposed | CI-D-001 |
