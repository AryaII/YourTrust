# 「请你陈述」通知有自己的标签 / The statement request has its own label
- agent: c-frontend (a4)
- feature: FR-AC-5 (CI-B-028 (1))
- type: trade-off
- context / 背景: `arbitration.statement_requested` 进了 `Notification.type`；负责人要它归入「仲裁」并有自己的标签。/ `arbitration.statement_requested` is in `Notification.type`; the owner wants category 仲裁 and a label of its own.
- decision / 决定: 只给这一个类型单独的标签，还是给七种类型都写标签。/ A label for this one type only, or labels for all seven types.
- how found / 发现: 负责人 Update（2026-12-29）。/ The owner's Update (2026-12-29).
- fix / choice / 做法: 只加这一个：没有 `title` 时显示「仲裁通知：请提交你的陈述」，其他类型仍为「<类别>通知」，有 `title` 始终用服务器文字；查表用 `Object.hasOwn`。没选：七种都改，会改动已有行为。/ Only this one: without `title` it reads 「仲裁通知：请提交你的陈述」, other types keep 「<category>通知」, a server `title` always wins; the lookup uses `Object.hasOwn`. Not taken: labels for all seven, which would change existing behaviour.
- result / 结果: 2 个新测试，`notifications.test.tsx` 19/19 通过。/ 2 new tests; `notifications.test.tsx` 19/19 green.
- follow-up / 后续: none
