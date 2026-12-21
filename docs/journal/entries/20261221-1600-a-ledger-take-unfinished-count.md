# 接单上限改为统计所有未结束的悬赏，并加截止时间守卫 / The take limit now counts every unfinished bounty, plus a deadline guard
- agent: a-ledger (a1) · feature: FR-BT-3 follow-up (CI-A-001; E50, E51) · type: deviation
- context: 负责人对 CI-A-001 的决定改变了 B2 的守卫 / the owner's CI-A-001 decision changed the B2 guards
- problem / decision: 原来 E51 只数 `in_progress`，B7（初审退回）能让接单人回到 4 单；过了截止时间、扫描还没处理的悬赏仍能被接 / E51 counted only `in_progress`, so B7 could bring a taker back to 4; a bounty past its deadline but not yet scanned could still be taken
- choice: 计数查询改为 `idx_bounties_taker_active` 的 5 个状态；`now < deadline` 守卫（409 `BOUNTY_DEADLINE_PASSED`）；`TAKER_EXCLUDED`；AI 只跳过 E50；检查顺序按契约 / the count uses the 5 statuses of `idx_bounties_taker_active`; `now < deadline` guard; `TAKER_EXCLUDED`; the AI skips only E50; check order as in the contract
- how found: 旧的 `TestFR_BT_3_E51_TakerLimit_Integration` 正好证明了缺口（B5 后能接第 4 单）；改为断言 4 个未结束状态都拒绝；两次失败：直接把状态改成 `completed` 违反 `ck_bounties_hold_terminal`，`publishedAI` 插入的门槛是 0 / the old E51 test proved the gap (a 4th take after B5); it now asserts refusal in all 4 other unfinished statuses; two failures: setting `completed` directly broke `ck_bounties_hold_terminal`, and `publishedAI` inserts threshold 0
- result: FR-BT-3 的 19 个测试通过，新增 `DeadlinePassed`、`TakeCheckOrder`、`E51_AITakerLimit` / 19 FR-BT-3 tests green, including the new `DeadlinePassed`, `TakeCheckOrder`, `E51_AITakerLimit`
- follow-up: CI-A-003（`BOUNTY_DEADLINE_PASSED` 措辞草稿）/ CI-A-003 (`BOUNTY_DEADLINE_PASSED` draft wording)
