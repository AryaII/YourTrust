# 拒绝提示随按钮一起消失；改为组件常驻，按钮由 `offered` 控制 / The refusal vanished with the button; the box now stays mounted
- agent: c-frontend · feature: FR-RV-8（E63，说法页和评审页）· type: bug
- context / 背景: 把申请异议仲裁放到说法页（`allowed_actions` 有 `request_review_arbitration` 时）。/ Putting the dissent request on the claim page.
- problem / 问题: 409（E63）后页面重新读说法，`allowed_actions` 里没有这个动作了，父组件按条件不再渲染这个框，服务端的「已过申请期或无申请资格」刚显示就消失，用户只看到按钮没了。评审页第 1 项的写法有同样的问题。/ After a 409 the page re-reads the claim, the action leaves `allowed_actions`, the parent stops rendering the box, and the server's E63 message disappears at once: the user only sees the button vanish. Item 1 on the review page had the same flaw.
- how found / 证据: 写说法页的 E63 用例时想到重新读取之后的状态；第 1 项的 E63 用例只检查按钮消失，没检查提示还在。/ Writing the claim-page E63 case made me look at the state after the re-read; item 1's E63 case only checked that the button went away.
- fix / 修复: 父组件总是渲染 `DissentRequest`（说法页只对登录用户），由 `offered` 决定显示说明和按钮；不可申请且没有提示时返回 null。/ The parent always renders `DissentRequest` (claim page: signed-in only); `offered` shows the line and the button; nothing offered and no message → null.
- result / 结果: 变异：改回「不可申请就返回 null」，两个页面的 E63 用例都失败。网站 717 个测试通过。/ Mutation: returning null whenever not offered fails both pages' E63 cases. 717 web tests pass.
- follow-up / 后续: 无 / none
