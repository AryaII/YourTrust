# 2026-12-27 20:00 · agent a3 (D) · 核实员改为自建小 harness / verifier moved onto a small harness of our own

- 背景 / Context: 业主 2026-12-28 (3) 要求核实员建在 ai-service 自有的小 harness 上（不用 agent 框架），八个部分在代码和 README 中具名、各有测试。/ The owner asked (2026-12-28 (3)) for the verifier to sit on our own small harness (no framework), eight named parts, each with a test.
- 做法 / What: `yt_ai/harness`（loop、tools、permissions、hooks、context、memory、trace）；verify 只提供工具、钩子（AlreadyRead、两个 QuotaHook、Grounding 作为 finish 钩子）和提示词。/ `yt_ai/harness` holds the parts; verify supplies tools, hooks (AlreadyRead, two QuotaHooks, Grounding as the finish hook) and the prompt.
- 取舍 1 / Trade-off 1: 无效动作不再走一次修复调用、也不再 `INVALID_OUTPUT`，而是作为该步结果反馈并消耗一步；步数上限兜底。/ An invalid action no longer gets a repair call or `INVALID_OUTPUT`; it is fed back and costs a step; the step limit bounds it.
- 取舍 2 / Trade-off 2: grounding 失败时还有步数就退回（只给条目序号和原因码，不回显模型文本），最后一步才丢弃；退回原因计入 `process.sources_dropped`。/ A failed grounding sends the model back while steps remain (item numbers and reason codes only), drops on the last step; reasons feed `sources_dropped`.
- `process` 的 steps、searches、sources_read 由 trace 记录计数，与日志同源。/ `process` counts come from the trace records, the same source as the logs.
- 提示词 verify-v1 → verify-v2（新增错误与退回说明）；假模型基线不变：grounded 1.0、立场 31/32。/ Prompt verify-v1 → v2 (error and send-back text); fake baseline unchanged: grounded 1.0, stance 31/32.
