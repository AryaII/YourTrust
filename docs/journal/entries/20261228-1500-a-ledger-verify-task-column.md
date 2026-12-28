# 核实任务记在悬赏上，结果生效时清空，否则 B7 之后的重投会重复提交 / The verify task is recorded on the bounty and cleared once applied, or a redelivery after B7 submits twice
- agent: a-ledger
- feature: FR-BT-11 bounty half, CI-A-028 (decided), CI-A-030
- type: trade-off
- context: 中文：幂等从 `bounty_events.note = 'verify_task:<id>'` 改为 `bounties.ai_verify_task_id`，只接受悬赏当前记录的任务。English: idempotency moved from `bounty_events.note = 'verify_task:<id>'` to `bounties.ai_verify_task_id`; only the task recorded on the bounty now is applied.
- problem / decision: 中文：负责人的理由是"生效后悬赏已离开该状态"，但 B7 把 AI 悬赏退回 `in_progress`（接单人仍是 AI），派发器记录下一次尝试之前，旧结果的重投仍是"当前任务"，会再提交一次。English: the owner's reasoning was "after B2+B5 the bounty has left the state", but B7 puts the AI bounty back in `in_progress` with the AI as taker, and until the dispatcher records the next attempt a redelivered old result is still "the current task" and would submit again.
- how found: 中文：改写 `TestFR_BT_11_NextAttemptAndB3bFromInProgress_Integration` 时推演状态序列。English: walking the state sequence while rewriting `TestFR_BT_11_NextAttemptAndB3bFromInProgress_Integration`.
- fix / choice: 中文：B5 或 B3b 生效时在同一事务里把这一列清为 NULL（守卫拒绝时不清）。未采用：在 B7 里清空（只堵这一条路）或比较提交时间（没有对应的列）。English: B5 or B3b clears the column in the same transaction (a guard refusal does not). Not taken: clearing in B7 (closes only that path) or comparing submission times (no column for it).
- result: 中文：重投返回 `not_current`、不写任何东西；8 次重投与一次失败并发：1 个生效、8 个 `not_current`（行锁释放后 PostgreSQL 会重新检查 WHERE）。English: the redelivery returns `not_current` and writes nothing; 8 redeliveries racing one failure: 1 applies, 8 `not_current` (PostgreSQL re-checks the WHERE after the row lock is released).
- follow-up: 中文：CI-A-030 (1)，请负责人把"生效后清空"写进契约并告知 a3。English: CI-A-030 (1): the owner writes "cleared once applied" into the contract and tells a3.
