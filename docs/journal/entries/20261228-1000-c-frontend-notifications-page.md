# 通知中心按契约字面做：只显示类别和时间，红点读第一页 / Notification center built to the letter: category and time only, the dot reads page one
- agent: c-frontend (a4) · feature: FR-AC-5 (CI-C-016 (4)(5)) · type: deviation, contract gap
- context / 背景: 按 `Notice.dc.html` 做通知中心和红点；原型每条有标题、正文、去处链接。/ Built the notification center and the red dot as `Notice.dc.html`; the prototype rows have a title, a body and a link.
- decision / 决定: 契约里 `type` 是自由字符串、`payload` 无结构，不自造字段：每条只显示由 `type` 第一段得出的类别和时间。没有未读数：红点看第一页有没有未读，计数在有下一页时写「至少 N 条」。/ `type` is a free string and `payload` has no shape, so no fields are invented: a row shows a category from the first `type` segment and the time. No unread count: the dot looks at page one, the count says 「至少 N 条」 while pages are left.
- how found / 发现: 测试里 `notificationCategory('toString')` 命中 `Object.prototype`，改用 `Object.hasOwn`；红点查询和列表共用一个请求路径，按顺序排的假响应被红点吃掉，改成按状态回答。/ A test found `notificationCategory('toString')` hitting `Object.prototype` (fixed with `Object.hasOwn`); the dot query shares the list's path and ate queued fake answers, so the fakes answer by state now.
- result / 结果: 11 个 `FR-AC-5` 测试通过；网站全部 752 个测试通过。/ 11 `FR-AC-5` tests pass; all 752 web tests pass.
- follow-up / 后续: CI-C-016 (4)(5)
