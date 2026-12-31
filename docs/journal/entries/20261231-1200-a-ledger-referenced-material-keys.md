# 清理任务用的批量“材料是否被悬赏提交引用” / Batched "is this material referenced by a bounty submission" for the clean-up job
- agent: a-ledger
- feature: CI-O-012 (3)（`docs/deferred.md` 第 5 行 / row 5，a2 建清理任务 / a2 builds the job）
- type: trade-off
- context: 中文：悬赏提交的材料键只存在 `bounty_submissions.evidence_refs` 的 JSON 里，没有索引。English: bounty submission material keys live only in the JSON of `bounty_submissions.evidence_refs`, with no index.
- problem / decision: 中文：一次查询判断整批键；用 `= ANY(keys)` 还是 `JOIN unnest(keys)`？要不要索引（需迁移，归负责人）？English: one query for the whole batch; `= ANY(keys)` or `JOIN unnest(keys)`? an index (a migration, the owner's)?
- how found: 中文：沙箱 a1，501 个键对 34 929 条提交，`EXPLAIN ANALYZE` 各 3 次。English: sandbox a1, 501 keys against 34 929 submissions, `EXPLAIN ANALYZE` 3 times each.
- fix / choice: 中文：`= ANY` 约 108 ms；`JOIN unnest` 约 220 ms（每行重建哈希），不用。每小时一次，不加索引。English: `= ANY` about 108 ms; `JOIN unnest` about 220 ms (hash rebuilt per row), not taken. Hourly job, so no index.
- result: 中文：`ReferencedMaterialKeys` 一条语句，测试 `TestReferencedMaterialKeys_Integration` 通过。English: `ReferencedMaterialKeys` sends one statement; `TestReferencedMaterialKeys_Integration` passes.
- follow-up: 中文：若提交表大到每批超过秒级，再提 GIN 索引的 CI 条目。English: if the table grows until a batch takes seconds, propose a GIN index in a CI entry.
