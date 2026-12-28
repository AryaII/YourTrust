# 个人主页接上数据：仲裁入口、红点归属、按 total 分页 / Profile gets its data: the 仲裁 entry, where the dot goes, paging by total
- agent: c-frontend (a4) · feature: FR-AC-7, FR-CL-7 (CI-B-025, CI-B-023, CI-C-017) · type: trade-off, deviation
- context / 背景: 「我发起的说法」(`listMyClaims`)、「我参与的仲裁」(`listMyArbitrations?role=party`)、头部「仲裁」入口和红点、`certification_details`。/ 我发起的说法, 我参与的仲裁, the header 仲裁 entry and dot, `certification_details`.
- decision 1 / 决定 1: 入口是否可点用 `role=arbitrator&page_size=1` 探一行；红点读新鲜的 `getMe`（会话里的 `UserMe` 只在登录和刷新时更新）。/ Clickable = a one-row probe of `role=arbitrator`; the dot reads a fresh `getMe` (the session's `UserMe` only changes at login and refresh).
- decision 2 / 决定 2: `pending_arbitrations` 混合两种角色；非仲裁员有待办时红点放在「我的记录」，不放在灰色入口上。/ `pending_arbitrations` mixes both roles; for a non-arbitrator the dot goes on 「我的记录」, not on a greyed entry.
- problem / 问题: `ArbitrationPage` 没有 `has_more`，第一次照搬 `has_more` 的分页时类型检查失败；改为 `page × page_size < total`。/ `ArbitrationPage` has no `has_more`; reusing the `has_more` pager failed the type check; now `page × page_size < total`.
- result / 结果: 18 个新测试（`FR-AC-7` 17、`FR-CL-7` 1）和 22 个原有主页测试通过。/ 18 new tests (17 `FR-AC-7`, 1 `FR-CL-7`) and the 22 existing profile tests pass.
- follow-up / 后续: CI-C-017 (4)(5)
