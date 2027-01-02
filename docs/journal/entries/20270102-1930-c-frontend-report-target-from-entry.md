# 举报对象由入口决定，按契约不按原型 / The report target comes from the entry; built to the contract, not the prototype

- 中文：type deviation + trade-off；FR-MD-1、FR-MD-3、FR-MD-5、FR-MD-6（B 的功能，C 只做页面，不翻 features）；CI-C-021。
- 中文：原型举报页用按钮切换对象（说法、评论、悬赏、用户），但 `createReport` 要具体的 `target_id`；取舍：对象由说法页上的「举报」入口带来（地址里的 type 和 id，文字走路由 state），页面只显示不切换；没带对象时给出去哪儿举报的说明，不显示表单。
- 中文：原型的「具体说明至少 10 字」、链接框、AI 初筛判定、节点时间，契约都没有，按契约做（说明选填、不造字段），差异写进 CI-C-021；审核中心原型没有画面，用其他账户页的左右布局。
- 中文：申诉按钮只看服务端的 `can_appeal`，页面不自己算 7 天；E21 被拒后重读列表，按钮消失。测试 27 个（report 12、tickets 8、appeal 7），另有 3 个截图用例。
- English: type deviation + trade-off; FR-MD-1, FR-MD-3, FR-MD-5, FR-MD-6 (B's features, C builds the pages only and flips nothing); CI-C-021.
- English: the prototype's report page switches the target with buttons (claim, comment, bounty, user), but `createReport` needs a concrete `target_id`; trade-off: the target comes from the 「举报」 entry on the claim page (type and id in the address, the text in the router state), and the page shows it without a switch; with no target it explains where to report instead of showing a form.
- English: the prototype's "detail at least 10 characters", link box, AI verdict and per-step times are not in the contract; built to the contract (detail optional, no invented field), differences in CI-C-021; the centre has no prototype screen and uses the two-column layout of the other account pages.
- English: 「申诉」 follows the server's `can_appeal` only; the page never computes the 7 days itself; after an E21 refusal the list is read again and the button goes. 27 tests (report 12, tickets 8, appeal 7), plus 3 screenshot cases.
