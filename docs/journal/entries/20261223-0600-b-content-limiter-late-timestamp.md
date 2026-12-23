# 限流器在并发下给出 61 秒的 Retry-After / The limiter answered Retry-After 61 on a one-minute window under parallel load
- agent: b-content
- feature: NFR-SEC (register/login limit per address; `claim.Limiter`)
- type: bug
- context（中）：给注册、登录加每个地址每分钟 10 次的限流，复用 `claim.Limiter`；Redis 不可用的测试并发 50 次。/ (EN) Adding a limit of 10 per address per minute to register and login with `claim.Limiter`; the Redis-down test sends 50 in parallel.
- bug（中）：`Allow` 在拿锁（或调 Redis 脚本）之前读时钟。先读到时间的请求可能后进窗口，于是窗口里最早的时间比当前请求还晚：等待 = 最早 + 窗口 − 现在 > 窗口，`Retry-After` 变成 61；进程内列表也不再有序，裁剪按“最早在前”的假设会漏删。/ (EN) `Allow` reads the clock before the lock (or the Redis script). A request that read its time first can enter the window later, so the oldest entry is later than the current request: wait = oldest + window − now > window, and `Retry-After` became 61; the in-process list was no longer ordered, while pruning assumes oldest first.
- how found（中）：`TestNfrSec_RegisterLoginIPLimitRedisDown_Integration` 检查 `Retry-After` 在 1–60 之间，第一次运行就失败。/ (EN) `TestNfrSec_RegisterLoginIPLimitRedisDown_Integration` checks that `Retry-After` is 1–60; it failed on its first run.
- fix（中）：进程内窗口把早于最后一次放行的时间当作那个时间（列表保持有序）；Lua 脚本把等待限制在一个窗口内。`TestNfrSec_LimiterLateTimestamp`（单元）和 `_Integration`（真实 Redis）在旧代码上失败，新代码通过。/ (EN) The in-process window treats a time before its last admission as that time (the list stays ordered); the Lua script caps the wait at one window. `TestNfrSec_LimiterLateTimestamp` (unit) and `_Integration` (real Redis) fail on the old code and pass on the new one.
- 风险与优化（中）：时钟仍取自应用而不是 Redis `TIME`（为了假时钟测试）；多实例之间的时钟偏差只移动窗口边界。/ (EN) Risk: time still comes from the app, not Redis `TIME` (so tests can fake it); clock skew between instances only moves the window edges.
- follow-up: CI-B-007 (c)（把 `Limiter` 移到 platform / move `Limiter` to platform）
