# 放弃数取自 sources_dropped_total / The dropped count comes from sources_dropped_total
- agent: c-frontend (a4) · feature: FR-BT-11 (CI-C-018) · type: decision
- context / 背景: 负责人采纳 CI-C-018：`AiProcess.sources_dropped_total` 可选，≥ 列表长度。/ The owner took CI-C-018: optional `AiProcess.sources_dropped_total`, at least the list's length.
- decision / 决定: 有总数就显示「放弃 N 个」，取 max(总数, 列表长度)，防止服务器给出小于列表的数；总数大于列表时列表标题写「列出其中 N 个」；没有总数时保持旧规则（20 条显示「至少 20 个」）。/ With the total, 「放弃 N 个」 uses max(total, list length) so a server value below the list never shows; when the total exceeds the list, the list heading reads 「列出其中 N 个」; without it the old rule (「至少 20 个」 at 20).
- result / 结果: 3 个新测试，`bountyAiProcess.test.tsx` 10 个全部通过。/ 3 new tests; all 10 in `bountyAiProcess.test.tsx` pass.
