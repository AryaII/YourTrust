# argon2id 参数、并发上限与假哈希 / argon2id parameters, a concurrency bound and a dummy hash
- agent: b-content (a2) · feature: FR-AC-1 · type: trade-off
- context: 密码用 argon2id 哈希存储（PRD 13.3）/ passwords stored as argon2id hashes (PRD 13.3)
- problem / decision: argon2id 是“内存困难”的：每次哈希占 m KiB 内存，突发登录会占满内存；另外“账号不存在”立即返回而“密码错误”要算约 16.5 ms，时间差会暴露账号是否存在 / argon2id is memory-hard: each hash takes m KiB, so a login burst can exhaust memory; also "no such account" returns at once while "wrong password" costs about 16.5 ms, and the gap reveals which accounts exist
- choice: 参数 m=19 MiB、t=2、p=1（OWASP 最低值），写进 PHC 字符串，以后调参不影响旧哈希；最多 GOMAXPROCS 个哈希同时运行（信号量，随请求 context 放弃）；账号不存在时对一个随机假哈希做同样的校验。未选：bcrypt（不在 §4 列表，72 字节截断）、更高内存（同样内存下能并发的哈希更少）/ m=19 MiB, t=2, p=1 (OWASP minimum), stored in the PHC string so later tuning leaves old hashes valid; at most GOMAXPROCS hashes at once (semaphore, gives up with the request context); unknown accounts verify a random dummy hash. Rejected: bcrypt (not in §4, truncates at 72 bytes), more memory (fewer parallel hashes for the same RAM)
- how found: `TestFR_AC_1_PasswordArgon2id`（格式、加盐、参数随哈希、context 取消）；`TestFR_AC_1_NoSecretsInLogsOrResponses_Integration` / format, salt, parameters travel with the hash, context cancel; no secrets in logs or responses
- result: 测试参数 m=64 KiB 让集成测试 22 个用例 1.8 s 跑完；日志和响应里没有密码、令牌、哈希 / test parameters (64 KiB) keep 22 tests at 1.8 s; no password, token or hash in logs or responses
- measured: `BenchmarkHashDefault`（i7-14650HX，单线程）每次 16.5 ms、19.9 MB / 16.5 ms and 19.9 MB per hash on one thread
- follow-up: 上线前用 `perf/` 测一次单核哈希耗时再定 m、t / measure per-core hash time with `perf/` before tuning m, t
