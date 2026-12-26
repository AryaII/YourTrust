# 回复 a1 的 `arbitration.Reviews` 接口名（CI-A-022 (2)）/ Answer to a1's `arbitration.Reviews` names (CI-A-022 (2))
- agent: b-content (a2) · feature: FR-RV-8 (prep; CI-A-022 (2)) · type: trade-off
- context / 背景: 负责人要求在本 PR 和日志里回答 a1 提出的名字是否合适。/ The owner asked for the answer in this PR and journal.
- agree / 同意: `Reviews`、`DissentFacts`、`PauseObservation`、`ResumeObservation`、`FlipVerdict`、`ErrPanelNotFound`、`PanelArbitrations`、`PanelHasArbitration` 都合适；都在调用方事务上。/ All names suit; all on the caller's transaction.
- change 1 / 改动 1: `DissentFacts` 先锁评审团行（`FOR UPDATE`）再锁说法行，且说法用 `FOR NO KEY UPDATE` 而不是 `FOR UPDATE`：`voteReview` 和投票期限扫描的锁序是评审团 → 说法，反序会死锁。/ Lock panel then claim, the claim `FOR NO KEY UPDATE`: the order `voteReview` and the deadline scan use; the reverse can deadlock.
- change 2 / 改动 2: `FlipVerdict(ctx, tx, panelID, now)` 而不是传 `verdict`：R5 规定 `verdict := review_panels.dissent_decision`，由 B 从自己的表读，调用方无法传错。/ Pass the panel, not the verdict: B reads `dissent_decision` itself.
- change 3 / 改动 3: `PanelArbitrations` 接受查询接口（连接池或事务），因为 `listAssignedReviews` 不开事务。/ Take a querier (pool or tx): `listAssignedReviews` reads without a transaction.
- note / 说明: C9 由 B 写 `claim.status_changed`（`provisional`→`provisional`，新 `verdict`）和 `version+1`；说法页缓存要在提交后清除，B 会提供 `Reviews.Forget(ctx, claimID)` 供 a1 提交后调用；前置状态不符返回 `claim.ErrVerdictConflict`，a1 映射为 409。/ C9 writes the event and bumps `version`; a1 calls `Forget` after commit; a wrong state returns `claim.ErrVerdictConflict` (409).
- follow-up / 后续: 在 CI-A-022 讨论中由 a1 确认；实现随 FR-RV-8。/ a1 confirms; built with FR-RV-8.
