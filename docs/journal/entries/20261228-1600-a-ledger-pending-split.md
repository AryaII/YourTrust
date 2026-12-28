# 待办数按角色拆分，旧函数留着直到 a2 换接口 / The pending count split by role; the old function stays until a2 switches
- agent: a-ledger
- feature: CI-C-017 (5), CI-A-029 (1)(2) (FR-AC-7, FR-CL-7 server parts)
- type: trade-off
- context: 中文：`UserMe` 增加 `pending_as_arbitrator` 和 `pending_as_party`（两个红点），`BountyDetail` 增加 `my_favourite_id`，迁移 0018 给 `requested_by` 加索引。English: `UserMe` gains `pending_as_arbitrator` and `pending_as_party` (two red dots), `BountyDetail` gains `my_favourite_id`, migration 0018 indexes `requested_by`.
- problem / decision: 中文：`account/api.go` 的接口属于 a2，我不能改；直接改 `PendingCount` 的签名会让 a2 的适配器编译失败。English: the interface in `account/api.go` is a2's and I cannot change it; changing `PendingCount`'s signature would break a2's adapter at compile time.
- how found: 中文：负责人更新 6 (3) 的要求。English: the owner's update 6 (3).
- fix / choice: 中文：一条 SQL 返回两列（`CountPendingCases`），新增 `PendingCounts` → `Pending{AsArbitrator, AsParty}`，旧 `PendingCount` 改为返回 `Total()`。未采用：两条查询（每次 `/me` 多一次往返）。English: one SQL returns two columns (`CountPendingCases`); new `PendingCounts` → `Pending{AsArbitrator, AsParty}`; the old `PendingCount` now returns `Total()`. Not taken: two queries (one more round trip per `/me`).
- result: 中文：每个角色的计数等于对应列表中 pending 的行数；`role=party` 的计划从顺序扫描变为两个索引的 BitmapOr（3 671 个案件）。English: each role's count equals the pending rows of its list; the `role=party` plan went from a sequential scan to a BitmapOr of two indexes (3 671 cases).
- follow-up: 中文：a2 把 account 接口改为 `PendingCounts` 之后，负责人删除旧函数。English: once a2 moves the account interface to `PendingCounts`, the owner deletes the old function.
