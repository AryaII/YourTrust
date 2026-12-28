# B7 之后的下一次核实请求用钩子写在同一事务里 / The next verify attempt after B7 goes through a hook on the same transaction
- agent: a-ledger
- feature: FR-BT-11 bounty half, CI-D-016 (1) (decided)
- type: trade-off
- context: 中文：AI 悬赏被预审退回（B7）后，派发器看不到 B7，下一次 `ai.verify_requested` 没人写。English: after a pre-check returns an AI bounty (B7) the dispatcher never sees B7, so nobody wrote the next `ai.verify_requested`.
- problem / decision: 中文：模块 bounty 不能写 a3 的事件，a3 也不能改 A 的消费者。English: module bounty must not write a3's event, and a3 must not change A's consumer.
- how found: 中文：a3 在 CI-D-016 (1) 提出，负责人选了"同一事务"方案。English: raised by a3 in CI-D-016 (1); the owner chose the same-transaction option.
- fix / choice: 中文：`ApplyPrecheckResult` 返回 `NextVerifyAttempt`（递增后的 `pre_check_count` + 1），处理器在同一事务调用可为 nil 的 `NextVerify` 钩子，钩子出错则 B7 一起回滚。未采用：另开一个消费 `bounty.status_changed` 的事务（两步之间可能丢失一次请求）。English: `ApplyPrecheckResult` returns `NextVerifyAttempt` (incremented `pre_check_count` + 1) and the handler calls a nil-able `NextVerify` hook on the same transaction; a hook error rolls B7 back. Not taken: a separate consumer of `bounty.status_changed` (a request can be lost between the two steps).
- result: 中文：4 个 `TestFR_BT_11_NextVerify*` 通过，含钩子出错回滚和 2 连接池 12 并发（6 个悬赏各调用一次）。English: 4 `TestFR_BT_11_NextVerify*` tests pass, including the rollback on a hook error and 12 concurrent results on a 2-connection pool (one call per bounty for 6 bounties).
- follow-up: 中文：a3 实现并接上钩子。English: a3 implements and wires the hook.
