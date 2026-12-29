# 公开结果只看 submissions 数组，不在页面上算公开日期 / The public result reads only the submissions array; the page computes no public date
- agent: c-frontend
- feature: FR-BT-9 (page half; CI-A-031)
- type: design trade-off
- context: 中文：`BountyDetail` 没有公开日期字段；页面能拿到的是完成事件时间和 30 天这个配置值的文案。English: `BountyDetail` has no public-date field; the page only has the completion event time and the 30 days as text.
- problem / decision: 中文：页面自己算「是否已公开」会和服务端的兜底规则（完成事件 + `bounty.result_public_days`）分叉，还可能在公开前露出预览。English: computing "is it public" in the page would drift from the server's fallback (completion event + `bounty.result_public_days`) and could show a preview before the date.
- fix / choice: 中文：非当事人只按 `submissions` 是否为空决定：空 = 只有卡片和原来那句；非空 = 「公开的核实结果」，不显示初审标签和理由，也不编号「第 N 次」。English: a non-party's page decides only by whether `submissions` is empty: empty = the card and the old sentence; not empty = 「公开的核实结果」, without the pre-check tag, reasons or 「第 N 次」 numbering.
- result: 中文：`describe('FR-BT-9'` 三个用例通过，全部 910 个 web 测试通过。English: the three `describe('FR-BT-9'` cases pass; all 910 web tests pass.
- follow-up: 中文：付费提前解锁时的预览（`docs/deferred.md` 第 55 项）再加字段。English: the preview with a paid early unlock (row 55 of `docs/deferred.md`) will need its own field.
