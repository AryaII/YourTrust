# 悬赏广场三种排序各用一条查询，EXPLAIN 找到两个缺失索引 / One query per sort order on the bounty hall; EXPLAIN found two missing indexes
- agent: a-ledger
- feature: FR-BT-1 (listBounties `mode`, `sort`, `mine`; CI-C-011, CI-O-004)
- type: trade-off, perf
- context: 中文：`listBounties` 增加 `mode`、`sort`、`mine`；sqlc 不能动态 ORDER BY。English: `mode`, `sort`, `mine` on `listBounties`; sqlc cannot build a dynamic ORDER BY.
- problem / decision: 中文：一条查询用 `CASE` 排序键，任何索引都匹配不上；改成三条查询，共用 WHERE（Go 里做结构体转换，不重复代码）。English: one query with a `CASE` sort key matches no index; three queries share the WHERE clause instead (struct conversion in Go, no duplicated mapping).
- how found: 中文：命名空间库约 4.5 万条悬赏（5 222 条 open）上的 EXPLAIN。English: EXPLAIN on ~45 000 bounties (5 222 open) in the namespace database.
- fix / choice: 中文：newest 用 `idx_bounties_list`（成本约 29），deadline_asc 用 `idx_bounties_scan_deadline`（约 22），reward_desc 没有索引（位图扫描 + 排序，约 1 780）；`mine=taken` 不带进行中状态时全表扫描（约 2 260）。迁移只有负责人能写，所以开了 CI-A-021，不自己加索引。English: newest uses `idx_bounties_list` (cost ~29), deadline_asc `idx_bounties_scan_deadline` (~22), reward_desc has no index (bitmap scan + sort, ~1 780); `mine=taken` without an active status is a seq scan (~2 260). Only the owner writes migrations, so CI-A-021 instead of an index of mine.
- result: 中文：结果正确，测试覆盖 domain × status × mode × sort 的全部组合及分页。English: results correct; tests cover every domain × status × mode × sort combination with paging.
- follow-up: CI-A-021
