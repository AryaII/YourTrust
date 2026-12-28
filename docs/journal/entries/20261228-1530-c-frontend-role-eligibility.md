# 设置页的资格条件：服务端说不满足才禁用；读失败时按钮照常 / Settings conditions: disabled only when the server says so; enabled when the read fails
- agent: c-frontend (a4) · feature: FR-AC-6 (CI-O-005) · type: trade-off
- context / 背景: `getRoleEligibility` 给出每个条件的 `met`、`required`、`current`；页面显示 ✓/✗ 和数字。/ `getRoleEligibility` gives `met`, `required`, `current` per condition; the page shows ✓/✗ and the numbers.
- decision / 决定: 只有服务端回答 `eligible=false` 时才禁用「申请开通」并列出差距；读取中或读取失败时退回到 PRD 的条件文字、按钮可按，由开关请求的 403 说明原因。已开通的角色永远可以退出。开关之后条件重新读取（仲裁员的「已开通评审员」会变）。/ 「申请开通」 is disabled with the gaps only when the server answers `eligible=false`; while pending or after a failed read the PRD's wording stays and the button works, the switch's 403 explains. An enabled role can always be left. A switch re-reads the conditions (the arbitrator's 「已开通评审员」 changes).
- choice / 选择: 推后的两条（实名认证、近 30 天无被删内容）灰色并注明「认证功能上线后生效」，没有 ✓/✗；✓/✗ 对读屏器读作「已满足/未满足」。/ The two postponed conditions are grey with 「认证功能上线后生效」 and no mark; a screen reader hears ✓/✗ as 已满足/未满足.
- result / 结果: `describe('FR-AC-6'` 22 个测试通过（新增 7 个）。/ 22 tests under `describe('FR-AC-6'` pass (7 new).
- follow-up / 后续: none
