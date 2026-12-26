# 悬赏详情的角色矩阵，以及迁移 0012 前后的执行计划 / Role matrix for the bounty detail, and plans before and after migration 0012
- agent: a-ledger
- feature: FR-BT-10 (+ CI-A-021 evidence)
- type: trade-off, perf
- context: 中文：各动作接口早已先查角色再查状态，但没有以 FR-BT-10 命名、覆盖全部状态 × 角色的测试。English: every action endpoint already checked the role before the state, but no FR-BT-10 test covered every state × role.
- problem / decision: 中文：不改代码，加一个矩阵测试：8 个状态（9 条悬赏）都经真实接口和转换得到，发起人、接单人、其他用户各自调用不属于自己的每个动作，共 84 次，都必须 403 且什么都不写；最后各方自己的动作仍成功，作为对照。English: no code change; one matrix test: 8 states (9 bounties) reached through the real endpoints and transitions, the poster, the taker and another user each call every action they do not own, 84 calls, each 403 with nothing written; then each owner's own call still succeeds as the control.
- how found: 中文：变异检查：去掉 `accept_result.go` 的接单人检查，矩阵在第一个 accept_result 用例就失败（发起人得到 409 而不是 403），然后恢复。English: mutation check: removing the taker check in `accept_result.go` fails the matrix at its first accept_result case (the poster gets 409, not 403); then restored.
- fix / choice: 中文：EXPLAIN 的“之前”在同一事务里 `DROP INDEX` 后测量、再回滚，同一份数据，无需第二个库。reward_desc+open：成本 1 960 → 48.6；mine=taken 无状态：全表扫描 2 250 → 40.4。English: the "before" plan is measured in the same transaction after `DROP INDEX`, then rolled back: same data, no second database. reward_desc+open: cost 1 960 → 48.6; mine=taken without a status: seq scan 2 250 → 40.4.
- result: 中文：3 个 `TestFR_BT_10_*` 通过（-race -count=2）。English: 3 `TestFR_BT_10_*` pass (-race -count=2).
- follow-up: 中文：Python 无此功能的测试（设计如此）；网页的 `describe('FR-BT-10')` 归 C/a4。English: no Python tests by design; the web `describe('FR-BT-10')` belongs to C/a4.
