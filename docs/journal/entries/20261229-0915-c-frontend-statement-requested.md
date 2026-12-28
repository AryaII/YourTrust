# 「请你陈述」通知有自己的标签 / The statement request has its own label
- agent: c-frontend (a4) · feature: FR-AC-5 (CI-B-028 (1)) · type: decision
- context / 背景: `arbitration.statement_requested` 进了 `Notification.type`；负责人要它归入「仲裁」并有自己的标签。/ `arbitration.statement_requested` is in `Notification.type`; the owner wants category 仲裁 and a label of its own.
- decision / 决定: 类别仍由类型前缀得出（仲裁）；没有 `title` 时标题为「仲裁通知：请提交你的陈述」，其他类型仍是「<类别>通知」；有 `title` 时始终用服务器的文字。查表用 `Object.hasOwn`，`constructor` 这类继承名不会当成标签。/ The category still comes from the prefix (仲裁); without `title` the heading is 「仲裁通知：请提交你的陈述」, other types keep 「<category>通知」; a server `title` always wins. The lookup uses `Object.hasOwn`, so inherited names such as `constructor` are never a label.
- result / 结果: 2 个新测试，`notifications.test.tsx` 19 个全部通过。/ 2 new tests; all 19 in `notifications.test.tsx` pass.
