# 放弃数取自 sources_dropped_total / The dropped count comes from sources_dropped_total
- agent: c-frontend (a4)
- feature: FR-BT-11 (CI-C-018)
- type: trade-off
- context / 背景: 负责人采纳 CI-C-018：`AiProcess.sources_dropped_total` 可选，≥ 列表长度。/ The owner took CI-C-018: optional `AiProcess.sources_dropped_total`, at least the list's length.
- decision / 决定: 服务器给的总数可能小于列表长度（契约不允许，但页面不能显示矛盾的数字）。/ A server total could be below the list's length (the contract forbids it, but the page must not show numbers that contradict each other).
- how found / 发现: 写 `droppedText` 单元测试时列出边界情况。/ Listing edge cases for the `droppedText` unit test.
- fix / choice / 做法: 取 max(总数, 列表长度)；总数大于列表时列表标题写「列出其中 N 个」；没有总数保持旧规则（20 条为「至少 20 个」）。没选：总数小于列表时报错或隐藏。/ max(total, list length); a larger total labels the list 「列出其中 N 个」; no total keeps the old rule (「至少 20 个」 at 20). Not taken: an error or hiding the count on a bad total.
- result / 结果: 3 个新测试，`bountyAiProcess.test.tsx` 10/10 通过。/ 3 new tests; `bountyAiProcess.test.tsx` 10/10 green.
- follow-up / 后续: none
