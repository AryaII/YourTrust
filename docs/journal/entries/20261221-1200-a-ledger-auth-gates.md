# 共享鉴权中间件：可选登录不静默降级，写操作从数据库读封禁 / Shared auth gates: optional login never degrades silently, writes read the ban from the DB
- agent: a-ledger (a1) · feature: none (owner task, CI-044, CI-B-001) · type: trade-off
- context: `platform/auth` 只有 `Required`；B 的 `getClaim` 需要可选登录，写操作需要封禁检查 / `platform/auth` had only `Required`; B's `getClaim` needs optional login, writes need a ban check
- decision: 无效令牌在访客接口上按访客处理还是 401；封禁状态每次查库还是放进令牌或 Redis / guest view or 401 for a bad token on a guest read; ban read from the DB on each write, or from the token or Redis
- choice: 有头但无效 → 401 `UNAUTHENTICATED`（客户端刷新重试）；`RequireActive` 在中间件里、事务开始前查一次 `users.status`，读失败按 500 不放行；未选：Redis 缓存（封禁要下一次请求就生效）/ present but bad → 401 (client refreshes); `RequireActive` reads `users.status` once in the middleware, before any transaction, and fails closed on a read error; rejected: a Redis cache (a ban must apply on the next request)
- how found: `TestAuthGates_Integration`（访客、有效、过期、伪造、吊销、refresh 当 access、封禁、账号不存在、后台无令牌、后台用普通令牌）；`TestAuthGates_RequireActiveSmallPool_Integration`：2 连接池 12 并发写全部 200 / guest, valid, expired, forged, revoked, refresh-as-access, banned, missing account, admin without token, user token on admin; 12 writes on a 2-connection pool all 200
- result: 单元测试 4 个、集成测试 2 个通过；`make lint`、`make lint-deps` 通过 / 4 unit and 2 integration tests green; `make lint` and `make lint-deps` green
- follow-up: CI-A-002（契约里补 401/403；后台角色表；`restricted`/`muted`）/ CI-A-002 (401/403 in the contract; admin role table; `restricted`/`muted`)
