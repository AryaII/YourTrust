# 互评：一次性写入靠唯一约束，可见性和平均分用同一条规则 / Ratings: write-once by the unique key; visibility and the average follow one rule
- agent: a-ledger
- feature: FR-BT-8 (CI-O-008)
- type: trade-off
- context: 中文：`rateBounty`、`BountyDetail` 的三个评价字段、给 B 的 `ServiceRatingOf`。English: `rateBounty`, the three rating fields of `BountyDetail`, `ServiceRatingOf` for B.
- problem / decision: 中文：同一人换 key 并发评价要恰好一条；被隐藏的评价不能从平均分里推算出来。English: concurrent ratings by one caller with different keys must leave exactly one row; a hidden rating must not be inferable from the average.
- how found: 中文：`TestFR_BT_8_ConcurrentRatesOneWins_Integration`（2 个连接、12 个请求）、`TestFR_BT_8_AverageIgnoresHidden_Integration`。English: `TestFR_BT_8_ConcurrentRatesOneWins_Integration` (2 connections, 12 requests), `TestFR_BT_8_AverageIgnoresHidden_Integration`.
- fix / choice: 中文：`INSERT … ON CONFLICT (bounty_id, from_user) DO NOTHING`，0 行即 409；不锁悬赏行（`completed` 是终态）。没有选 `FOR UPDATE`：它把无关的读也串行化，唯一约束已经足够。统计只数"窗口已关或本人已回评"的评价，和详情页的可见性是同一条件。English: `INSERT … ON CONFLICT (bounty_id, from_user) DO NOTHING`, 0 rows → 409; no lock on the bounty row (`completed` is terminal). Not chosen: `FOR UPDATE`, which serialises unrelated reads when the unique key is enough. The summary counts only ratings whose window is closed or that the user answered, the same condition as the detail page.
- result: 中文：9 个集成测试和 2 个单元测试通过；一个 201、十一个 409。English: 9 integration and 2 unit tests pass; one 201, eleven 409.
- follow-up: 中文：CI-A-031 (4)（`to_user` 索引）；B 接 `PublicProfile.service_rating`。English: CI-A-031 (4) (the `to_user` index); B wires `PublicProfile.service_rating`.
