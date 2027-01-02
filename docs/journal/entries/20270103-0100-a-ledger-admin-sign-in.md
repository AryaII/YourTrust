# 后台登录两步、TOTP 一码一用、受信任设备；尝试先计数 / Admin two-step sign-in, one TOTP code signs in once, trusted devices; attempts counted first
- agent: a-ledger
- feature: CI-A-038 PR 2（NFR-SEC 后台二次验证；不翻转，NFR-SEC 已是 true）/ CI-A-038 PR 2 (NFR-SEC admin second factor; no flip, NFR-SEC is true already)
- type: trade-off, bug found
- 决定：一码一用靠 `admin_second_factors` 行锁（FOR UPDATE）加 `last_used_step`，不靠 Redis；同一管理员 12 个并发验证、连接池 2：恰好 1 个成功、11 个 401。挑战在 Redis（5 分钟），丢了只是重输密码。/ decision: one code, one sign-in rests on the row lock plus `last_used_step`, not on Redis; 12 parallel verifies of one admin on a pool of 2: exactly 1 succeeds, 11 get 401. The challenge lives in Redis (5 min); losing it only means typing the password again.
- 发现 1：第一版「错 5 次结束挑战」在验证失败后才计数，50 个并行猜测都能通过「还没结束」检查；改成 Lua 脚本在检查验证码之前计数（和登录锁一样），每个挑战最多检查 5 次。/ found 1: my first "5 wrong codes end it" counted after the check, so 50 parallel guesses all passed the "not ended" check; a Lua script now counts before the code is checked (as the login lock does): at most 5 checks per challenge.
- 发现 2：裸 HINCRBY 作用在已过期的挑战上会重新建出一个没有 TTL 的键；脚本先 EXISTS。/ found 2: a bare HINCRBY on an expired challenge recreates a key without a TTL; the script checks EXISTS first.
- 取舍：登录锁复用 account 的 LoginGuard 和参数，但主体加前缀 `admin:`，后台输错不会锁住同一账号的用户端登录；账号、密码校验、锁都经 cmd/api 适配，adminauth 不读 users。/ trade-off: the lock reuses account's LoginGuard and parameters with subjects prefixed `admin:`, so admin failures never lock the user login; account, password check and lock come through cmd/api adapters, adminauth never reads users.
- 结果：adminauth 13 个测试（RFC 6238 向量、两种模式、刷新不延长 8 小时、设备上限），cmd/api 接线测试和路由遍历（现在检查 2 条后台路由）全绿。/ result: 13 adminauth tests (RFC 6238 vectors, both modes, refresh never extends the 8 hours, device limit), the wired cmd/api test and the route walk (2 admin routes checked now) green.
- follow-up: CI-O-017 四处草案选择仍待负责人；FR-AD-6 调账与审批是下一个 PR / CI-O-017's four drafting choices still with the owner; FR-AD-6 adjustments and approvals are the next PR.
