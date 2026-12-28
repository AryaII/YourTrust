# 设置页：资格只由服务端判断，页面不打 ✓/✗ / Settings page: eligibility is the server's call, the page shows no ✓/✗
- agent: c-frontend (a4) · feature: FR-AC-6 (CI-C-016, CI-B-024) · type: trade-off, deviation
- context / 背景: 按 `Settings.dc.html` 做设置页：评审员、仲裁员两个开关和插件隐私设置。/ Built the settings page as `Settings.dc.html`: the reviewer and arbitrator switches and the extension's privacy settings.
- decision / 决定: 原型的申请条件带 ✓/✗，但其中两条服务端不查、完成评审数没有数据；页面只写条件和「你目前最高」的分数，按钮总能点，403 的 `message`（列出全部差距）原样显示。擅长领域、每周上限、暂停没有字段，不做。/ The prototype ticks conditions, two of which the server does not check and one has no data; the page lists the conditions with the best score, the button is always enabled, and the 403 `message` (every gap) is shown as is. Domains, weekly limit and pause have no fields and are not built.
- why / 原因: 客户端猜资格会和服务端配置（`review.min_reputation` 等）不一致；服务端一次说清全部差距，页面不必重复。/ A client-side eligibility guess drifts from the server's config (`review.min_reputation` etc.); the server already names every gap at once.
- result / 结果: 12 个 `FR-AC-6` 测试通过（访客、开通、差距、退出评审员连带仲裁员需确认、名单增删与规范化、保存失败）。/ 12 `FR-AC-6` tests pass (guest, switch on, gaps, reviewer-off confirms the arbitrator loss, list add/remove with normalisation, a failed save).
- follow-up / 后续: CI-C-016
