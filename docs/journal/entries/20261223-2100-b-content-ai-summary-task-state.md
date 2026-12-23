# AI 总结：按任务状态做幂等，只返回当前哈希的总结 / AI summary: idempotent on the task's state, served only for the current hash
- agent: b-content
- feature: FR-PL-3 服务端（E57、E58；CI-D-001 (5)；CI-C-003 (3)）/ FR-PL-3 server side (E57, E58; CI-D-001 (5); CI-C-003 (3))
- type: trade-off + deviation
- context（中）：`getAiSummary`、读取时发出 `ai.summary_requested`、worker 的 `ai-result-handler` 存结果。/ (EN) `getAiSummary`, `ai.summary_requested` sent on read, and the worker's `ai-result-handler` storing results.
- problem / decision（中）：契约没有存总结和任务的表（CI-B-013）；结果要“每个 `task_id` 只认第一个终态、过期哈希不认”。/ (EN) The contract has no table for summaries or tasks (CI-B-013); results must count only the first terminal one per `task_id` and never a stale hash.
- how found: `TestFR_PL_3_StaleResults_Integration`、`TestFR_PL_3_TaskFailed_Integration`、`TestFR_PL_3_ResultHandlerDeliveredTwice_Integration`。
- fix / choice（中）：每个说法在 Redis 里有一条任务记录（pending/done/stale/failed），预约、完成、失败各是一个 Lua 脚本：并发读者只有一个能发任务；重复和重放的结果看到记录已结束就不生效。效果在 Redis，所以不用 `processed_events`（PostgreSQL 的事务包不住 Redis 写入）。读取时再算一次当前哈希，新证据会让旧总结立刻消失。没选：每次证据变化都发任务（模型调用太多，还要 M5 的防抖消费者）。/ (EN) One task record per claim in Redis (pending/done/stale/failed); reserve, complete and fail are one Lua script each, so of many concurrent readers only one sends a task, and a duplicate or replayed result sees the record already ended. The effect is in Redis, so `processed_events` is not used (a PostgreSQL transaction cannot cover a Redis write). The current hash is computed again on every read, so new evidence hides an old summary at once. Not taken: a task on every evidence change (too many model calls, and it needs the M5 debounce consumer).
- result（中）：12 个读者在 2 个连接的池上并发：1 个任务；重复投递 2 次：存 1 次。/ (EN) 12 readers at once on a pool of 2: one task; delivered twice: stored once.
- follow-up: CI-B-013（建表、503 期间的重试、A 的初审路由加进同一个任务）/ (EN) CI-B-013 (tables, retry during the 503, A's pre-check routes in the same job)
