# 失败的 batch 计数为 0 或 8，而不是 4 / A failing batch counted 0 or 8 statements, not 4
- agent: a-ledger
- feature: CI-O-007 (statement counter of the request log)
- type: bug
- context: 中文：审查指出 README 写“batch 每条排队语句计 1”，但失败的 batch 不会走完 `TraceBatchQuery`。English: the review said the README promised "1 per queued statement" while a failing batch never reaches `TraceBatchQuery` for every statement.
- problem / decision: 中文：实测 4 条的 batch 第 2 条失败时计数为 0（pgx 在 prepare 阶段就失败）；改为开始时按队列长度计数后变成 8：pgx 对同一个 batch 调了两次 `TraceBatchEnd`。English: measured, a batch of 4 failing at its 2nd statement counted 0 (pgx fails it while preparing); counting the queue length at the start then gave 8: pgx called `TraceBatchEnd` twice for one batch.
- how found: 中文：`TestStatsIntegration_Rules/a_failing_batch_counts_every_queued_statement`，先 expected 2 actual 0，再 expected 4 actual 8。English: that subtest, first expected 2 actual 0, then expected 4 actual 8.
- fix / choice: 中文：在 `TraceBatchStart` 按 `Batch.Len()` 计数，每次调用的结束钩子用 `atomic.Bool` 只计一次；没有选“按实际执行条数”，因为那个数取决于在哪一步失败，别人的测试没法比较。English: count `Batch.Len()` at `TraceBatchStart`, and an `atomic.Bool` makes each call's end hook count once; not "statements actually run", which depends on where the batch fails and cannot be compared by other tests.
- result: 中文：子测试和 `TestTracer_DoubleEndCountsOnce` 通过；每条语句约 113 ns（原 108 ns）。English: the subtest and `TestTracer_DoubleEndCountsOnce` pass; about 113 ns per statement (was 108).
- follow-up: 中文：无。English: none.
