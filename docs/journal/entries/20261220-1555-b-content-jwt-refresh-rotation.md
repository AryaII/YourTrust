# 刷新令牌用 SET NX 轮换，Redis 不可用时刷新失败关闭 / Refresh tokens rotate with SET NX; refresh fails closed without Redis
- agent: b-content (a2) · feature: FR-AC-1 · type: trade-off
- context: 签发访问令牌（15 分钟，`aud=user`）和刷新令牌（7 天，`aud=refresh`），吊销写 `yt:jwt:revoked:<jti>`，TTL = 剩余寿命 / issue access (15 min, `aud=user`) and refresh (7 d, `aud=refresh`) tokens; revocation key `yt:jwt:revoked:<jti>`, TTL = remaining life
- problem / decision: 先查“是否已吊销”再写吊销是两步，两个并发刷新会都通过；Redis 宕机时访问令牌失败开放（平台验证器），刷新怎么办 / check-then-revoke is two steps, so two racing refreshes both pass; access tokens fail open when Redis is down, what about refresh
- choice: 一步 `SET NX`：返回 OK 的那个请求赢；Redis 出错返回 503（失败关闭）。理由：访问令牌每次请求都查、最长 15 分钟，可用性优先；刷新令牌少用且活 7 天，无法检查吊销时不能放行。未选：Lua 脚本（SET NX 已原子）、无状态刷新（无法吊销）/ one `SET NX`: whoever gets OK wins; Redis error → 503 (fail closed). Why: access tokens are checked on every request and live ≤ 15 min, so availability wins; refresh is rare and lives 7 days, so it must not pass unchecked. Rejected: a Lua script (SET NX is already atomic), stateless refresh (cannot be revoked)
- how found: 变异测试：把 `SetNX` 换成 `Set`，`TestFR_AC_1_ConcurrentRefreshOneWinner_Integration` 得到 `200:12`（应为 `200:1, 401:11`）/ mutation: `SetNX` → `Set` made the race test return `200:12` instead of `200:1, 401:11`
- result: 12 个并发刷新恰好 1 个成功；`-race -count=3` 通过 / 12 racing refreshes, exactly one wins; `-race -count=3` passes
- risk / next: 被盗的刷新令牌若先于用户使用，用户下次刷新才会失败；可做“令牌族”复用检测（复用即吊销整族）/ a stolen refresh token used first is only noticed at the user's next refresh; next step is family reuse detection (a reused token revokes the family)
- follow-up: CI-043（refresh/logout 缺 503，refresh/getMe 缺 403）/ CI-043 (503 and 403 missing from the responses)
