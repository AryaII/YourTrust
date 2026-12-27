# 调解按轮次比例拆分赏金，对账从仲裁读比例 / Mediation splits the reward by the round's ratio; the reconciliation reads the ratio from arbitration
- agent: a-ledger
- feature: FR-AR-3 (E8; CI-A-024, CI-A-025 (2))
- type: trade-off
- context: 中文：`respondMediation`：任一方接受即按本轮比例结案（B16：`P-MEDIATE` + `P-RELEASE`），双方拒绝进入下一轮或裁决。English: `respondMediation`: any acceptance closes at the round's ratio (B16: `P-MEDIATE` + `P-RELEASE`); both rejecting opens the next round or deciding.
- problem / decision: 中文：(1) 期限过后、扫描之前的"拒绝"会让结局取决于扫描时机；(2) 对账要重建 `P-MEDIATE`，比例在仲裁模块的表里，悬赏模块不能读。English: (1) a rejection after the deadline but before the scan would make the outcome depend on the scan's timing; (2) the reconciliation must rebuild `P-MEDIATE`, and the ratio lives in arbitration's tables, which bounty may not read.
- how found: 中文：读 A4 时发现；`TestFR_AR_3_ReconcileMediated_Integration` 首次运行报发起人差 121 分，原因是测试夹具的充值没有订单（不是调解的错）。English: reading A4; the first run of `TestFR_AR_3_ReconcileMediated_Integration` showed the poster 121 points off, caused by the harness's top-up having no order (not by mediation).
- fix / choice: 中文：(1) 期限后拒绝 409、接受照收（同 CI-A-022 (3)）；(2) 悬赏模块把调解单的赏金记 0 并列出，`cmd/worker/reconcile` 用 `arbitration.MediatedRatios` 补上接单人所得；测试只剔除夹具造成的那一行。未采用：从账本反推金额（等于用账本核对账本）。English: (1) a late rejection is 409, a late acceptance is taken (as CI-A-022 (3)); (2) bounty counts a mediated reward as 0 and lists it, `cmd/worker/reconcile` adds the taker's part via `arbitration.MediatedRatios`; the test drops only the harness's own line. Not taken: reading the amounts back from the ledger (checking the ledger against itself).
- result: 中文：17 个 `TestFR_AR_3_*` 通过（race，跑两遍）；性质测试 20 万组：接单人 + 发起人 = 冻结赏金；12 个并发接受只结案一次；手改比例时对账恰好报 10 分差额。English: 17 `TestFR_AR_3_*` pass (race, twice); property test, 200 000 cases: taker + poster = frozen reward; 12 concurrent acceptances close once; a ratio changed by hand shows exactly the 10-point gap.
- follow-up: 中文：CI-A-025 (2)。English: CI-A-025 (2).
