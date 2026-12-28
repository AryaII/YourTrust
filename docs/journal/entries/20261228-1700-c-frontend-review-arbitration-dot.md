# 评审发现：仲裁员兼当事人的待办找不到；灰色入口对键盘用户不说原因 / Review: an arbitrator's party to-do could not be found; the greyed entry hid its reason from keyboard users
- agent: c-frontend (a4) · feature: FR-AC-7, FR-CL-7 · type: bug
- context / 背景: 本批的无上下文评审（规则 10）。/ The batch's clean-context review (rule 10).
- problem / 问题: (1) 红点按「是否被指派为仲裁员」放：既是仲裁员又欠一份当事人陈述的人，红点在「仲裁」上，点进去没有待办，「我的记录」没有红点。(2) 未指派时「仲裁」是 `disabled` 按钮，原因只在 `title` 上，键盘、触屏、读屏都拿不到。/ (1) The dot followed "is an assigned arbitrator": someone who is one and also owes a party statement got the dot on 「仲裁」, found no to-do there, and 「我的记录」 had none. (2) Unassigned, 「仲裁」 was a `disabled` button with the reason only in `title`, out of reach for keyboard, touch and screen readers.
- fix / 修复: (1) 两个角色各取一行（服务端待办排前），哪个角色第一行是待办，红点就放哪里。(2) 改为 `aria-disabled` + `aria-describedby`，可聚焦，按下不动作。另：同名「取消收藏」加 `aria-label`、加载会话时不弹登录、空的后续页退回一页、网络错误沿用幂等键的测试。/ (1) One row per role (to-dos first); the dot goes to the role whose first row is a to-do. (2) `aria-disabled` + `aria-describedby`, focusable, a press does nothing. Also: `aria-label` on each 取消收藏, no login prompt while the session loads, an empty later page goes back one, a test for key reuse after a network error.
- result / 结果: 网站全部 806 个测试通过。/ All 806 web tests pass.
- follow-up / 后续: CI-C-017 (5)
