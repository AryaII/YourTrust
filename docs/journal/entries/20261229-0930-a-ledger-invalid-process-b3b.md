# 不合 schema 的 process 从"永久错误"改为 B3b 退款 / A process against the schema moves from "permanent error" to a B3b refund
- agent: a-ledger
- feature: FR-BT-11 bounty half, CI-A-030 (3) (decided)
- type: trade-off
- context: 中文：`status=ok` 的结果里 `process` 不合事件 schema 时，原来返回 `ErrVerifyInvalid`，消费者跳过，赏金冻结到截止才由 B3/B6 退。English: a `status=ok` result with a `process` against the event schema used to return `ErrVerifyInvalid`; the consumer skipped it and the reward stayed frozen until B3/B6 at the deadline.
- problem / decision: 中文：校验要放在按 `task_id` 锁定悬赏之后，否则旧任务或已离开状态的悬赏会被错误退款。English: the check must come after the bounty is locked by `task_id`, else an old task or a bounty that left the verifier's states would be refunded by mistake.
- how found: 中文：负责人按 CI-A-030 (3) 的建议决定。English: owner decision on CI-A-030 (3) as proposed.
- fix / choice: 中文：锁定、`not_current`/`stale` 判断之后再校验 process 和证据，任一不合即 B3b（同一事务退款、清任务）。English: process and evidence are validated after the lock and the `not_current`/`stale` checks; either invalid → B3b (refund and task cleared in the same transaction).
- result: 中文：`TestFR_BT_11_InvalidProcessIsB3b_Integration` 9 种坏 process 各退款一次，重投 `not_current`，被取代的任务什么都不写。English: `TestFR_BT_11_InvalidProcessIsB3b_Integration`: 9 bad processes each refund once, a redelivery is `not_current`, a superseded task writes nothing.
- follow-up: 中文：无。English: none.
