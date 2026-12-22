# 数字输入框会悄悄改掉用户输入的金额 / The number input silently changed the amount the user typed
- agent: c-frontend
- feature: FR-AC-3 (充值 / top-up, E42), FR-BT-1 (发布悬赏 / publish, E45); web PR 4
- type: bug
- context（中）：充值“其他金额”和悬赏赏金用 Ant Design 的 `InputNumber`，第一版设了 `min`、`max`、`precision={0}`。/ (EN) The "other amount" of a top-up and the bounty reward used Ant Design's `InputNumber` with `min`, `max` and `precision={0}`.
- problem（中）：失焦时组件把 9 改成 10、把 10.5 改成 11，校验随后通过，于是创建了一笔用户没输入过的 10 元订单。规格 E42、E45 要求“提示范围，不创建”。/ (EN) On blur the component turned 9 into 10 and 10.5 into 11, the rule then passed, and a 10 CNY order the user never typed was created. Spec E42 and E45 say "show the range, create nothing".
- how found（中）：E42 测试输入 9、失焦、点「确认支付」，断言没有请求；结果按钮变成加载中，说明请求已经发出。/ (EN) The E42 test typed 9, blurred and clicked 「确认支付」, asserting no request; the button went into its loading state, so a request had been sent.
- fix（中）：去掉 `min`、`max`、`precision`，值保持用户输入的原样，由字段规则拒绝；测试对 9、10.5、5001 逐个断言输入框里仍是原值、显示范围提示、没有请求。没采用：保留自动修正（金额被悄悄改掉，用户可能没注意到就付了钱）。/ (EN) Removed `min`, `max` and `precision`; the value stays as typed and the field rule refuses it. The test now checks 9, 10.5 and 5001: the input keeps the typed value, the range message shows, nothing is sent. Not taken: keeping the auto-correction (the amount changes without notice and the user may pay it unaware).
- result（中）：网站 279 个测试全部通过（本 PR 新增 33 个）。/ (EN) All 279 web tests pass (33 new in this PR).
- follow-up（中）：CI-C-004（模拟网关页面缺失）。/ (EN) CI-C-004 (mock gateway page missing).
