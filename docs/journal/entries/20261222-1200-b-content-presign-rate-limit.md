# presignUpload 限流：Redis Lua 滑动窗口，Redis 挂了退到进程内减半 / presignUpload rate limit: Redis Lua sliding window, half the limit in-process when Redis is down
- agent: b-content
- feature: CI-B-007 (4) (presignUpload, NFR-SEC rate limits)
- type: trade-off
- context（中）：负责人定了每用户每小时 30 次、“与其他写接口相同的 Redis 限流器”，但代码里还没有这样的限流器。/ (EN) The owner set 30 per user per hour with "the same Redis limiter as other write endpoints", but no such limiter existed yet.
- choice（中）：滑动窗口（ZSET 存放已放行的时刻），不用固定窗口：固定窗口在两个窗口交界处最多会放行 2×30 次。一个 Lua 脚本完成清理、计数和写入，所以 50 个并发请求恰好放行 30 个。时间取应用时钟，测试可以用假时钟。/ (EN) Sliding window (a ZSET of admitted times), not a fixed window, which lets up to 2×30 through around a window boundary. One Lua script prunes, counts and records, so 50 parallel requests admit exactly 30. Time comes from the app clock, so tests use a fake clock.
- choice（中）：Redis 不可用时退到进程内窗口，上限减半（15），因为每个实例各算各的（architecture 11.3“写接口偏严”）；不选“放行全部”，那样 Redis 一挂限流就失效；也不选“全部拒绝”，那样上传会完全不可用。/ (EN) Redis down: an in-process window at half the limit (15), since each instance counts on its own (architecture 11.3). Not fail-open (Redis down would disable the limit) and not fail-closed (uploads would stop entirely).
- risk / optimise（中）：窗口内每个请求占 ZSET 一项（每个用户最多 30 项，可以接受）；限流器目前在 `claim` 里，建议移到 `platform/` 供投票和绑定使用（CI-B-007）。/ (EN) One ZSET member per admitted request (at most 30 per user, fine); the limiter lives in `claim` for now, and moving it to `platform/` for votes and binding is proposed (CI-B-007).
- result：`TestNfrSec_PresignRateLimit_Integration` 真实 Redis 下 50 并发 → 30 个 200、20 个 429（`Retry-After: 3600`）；`_RedisDown` 退到 15。/ (EN) Real Redis: 50 parallel → 30 × 200, 20 × 429 (`Retry-After: 3600`); `_RedisDown` falls back to 15.
- follow-up: CI-B-007 (a) 429/503 in the contract, (b) `config_params` key, (c) move to `platform/ratelimit`.
