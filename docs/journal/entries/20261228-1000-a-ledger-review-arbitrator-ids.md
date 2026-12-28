# 评审异议仲裁的抽签事件带上仲裁员 / The review-dissent draw event names its arbitrators
- agent: a-ledger
- feature: FR-RV-8 (follow-up, CI-A-027 (2))
- type: deviation (closed)
- context: 中文：R3 抽签后写 `review.arbitration_status_changed`，原 schema 不允许 `arbitrator_ids`，所以之前只写了四个字段。English: after the R3 draw we write `review.arbitration_status_changed`; its old schema did not allow `arbitrator_ids`, so only four fields were written.
- problem / decision: 中文：负责人给 schema 加了可选的 `arbitrator_ids`，仅在 `to_status=awaiting_statements` 时出现。English: the owner added an optional `arbitrator_ids`, present only when `to_status=awaiting_statements`.
- how found: 中文：CI-A-027 (2) 的决定。English: the decision on CI-A-027 (2).
- fix / choice: 中文：与悬赏仲裁共用 `statusEvent` 的同一参数，`omitempty` 让其他转换不带该字段。English: the same `statusEvent` argument as the bounty kind; `omitempty` keeps it off every other transition.
- result: 中文：`TestFR_RV_8_Assign_Integration` 检查三个 id，`TestFR_RV_8_Statement_Integration` 检查进入 deciding 时没有该字段；`TestFR_RV_8_*` 全部通过。English: `TestFR_RV_8_Assign_Integration` checks the three ids, `TestFR_RV_8_Statement_Integration` checks the field is absent on the move to deciding; all `TestFR_RV_8_*` pass.
- follow-up: 中文：无。English: none.
