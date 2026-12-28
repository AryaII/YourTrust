# 我的仲裁列表：待办优先，待办数与列表同一套条件 / My arbitrations: pending first, the pending count on the same conditions
- agent: a-ledger
- feature: `listMyArbitrations` + `arbitration.PendingCount` (CI-B-025 (1); operation tagged FR-AC-7, B's feature)
- type: trade-off
- context: 中文：仲裁员在通知上线前只能靠链接进入案件；新接口按 role 列出调用者的案件，并给 B 的 `UserMe.pending_arbitrations` 一个只读计数函数。English: until notifications exist an arbitrator reaches a case only by its URL; the new operation lists the caller's cases by role and gives B's `UserMe.pending_arbitrations` a read-only count.
- problem / decision: 中文：仲裁表没有发起人列（悬赏仲裁的被申请人），只有 bounty 模块知道；B 调 `PendingCount` 时无法给仲裁模块传适配器。English: the arbitration tables have no poster column (the respondent of a bounty case); only module bounty knows it, and B cannot hand the arbitration module an adapter when it calls `PendingCount`.
- how found: 中文：写查询时；`EXPLAIN` 还显示当事人查询在 `requested_by` 上没有索引（关掉顺序扫描仍是 `Seq Scan`）。English: while writing the queries; `EXPLAIN` also shows the party query has no index on `requested_by` (still `Seq Scan` with seq scans disabled).
- fix / choice: 中文：仲裁模块直接调用 bounty `api.go` 的两个只读函数（两个模块都归 A，lint-deps 允许），"待办"按 allowed_actions 的同一套条件写在 SQL 里，测试检查计数与两个列表的待办行一致。没选：在 arbitrations 加 poster 列（要迁移、要回填）。索引写进 CI-A-029 (2)。English: the arbitration module calls two read-only functions of bounty's `api.go` directly (both modules are A's; lint-deps allows it); "pending" repeats the allowed_actions conditions in SQL, and a test checks the count equals the pending rows of both lists. Not taken: a poster column on arbitrations (migration and backfill). The index is CI-A-029 (2).
- result: 中文：7 个 `TestFR_AC_7_ListMyArbitrations_*` 集成测试和 2 个单元测试通过；2 连接池 12 个并发请求全部 200。English: 7 `TestFR_AC_7_ListMyArbitrations_*` integration tests and 2 unit tests pass; 12 concurrent lists on a 2-connection pool all 200.
- follow-up: 中文：CI-A-029 (2) 索引；B 在 `/me` 接入 `PendingCount`。English: CI-A-029 (2) index; B wires `PendingCount` into `/me`.
