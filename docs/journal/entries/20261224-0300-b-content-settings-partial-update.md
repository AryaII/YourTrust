# 设置接口：部分更新用 COALESCE 单条 UPDATE；触发器盖掉了 updated_at / Settings: partial update as one COALESCE UPDATE; a trigger overwrote updated_at
- agent: b-content
- feature: FR-PL-4 服务端（`getSettings`、`updateSettings`，CI-C-007 (3)）/ FR-PL-4 server side (`getSettings`, `updateSettings`, CI-C-007 (3))
- type: trade-off + bug found and fixed
- context（中）：插件已上线设置页，但服务端没有这两个接口。`skip_domains` 整体替换，服务端按 13.1 规范化并去重，规则与插件 `normalizeSkipDomain` 一致。/ (EN) The extension's settings page shipped, but the server had neither route. `skip_domains` is replaced as a whole and normalised by the server as in 13.1, with the same rules as the extension's `normalizeSkipDomain`.
- choice（中）：先 `INSERT … ON CONFLICT DO NOTHING` 建默认行，再用一条 `UPDATE SET col = COALESCE($n, col)` 只改请求里出现的字段。行锁让不同字段的并发更新都保留，不需要事务和 `version`。没选：读出整行、在 Go 里合并再写回，因为并发时会丢掉别人的修改。/ (EN) `INSERT … ON CONFLICT DO NOTHING` creates the default row, then one `UPDATE SET col = COALESCE($n, col)` changes only the fields present. The row lock keeps concurrent updates of different fields, with no transaction and no `version`. Not taken: reading the row, merging in Go and writing it back, because concurrent writers would lose each other's changes.
- problem（中）：测试「空更新不改 `updated_at`」失败。原因是 0001 给每张带 `updated_at` 的表都加了 `touch_updated_at` 触发器，SQL 里显式写的值会被覆盖。/ (EN) The test "an empty update keeps `updated_at`" failed. Migration 0001 adds a `touch_updated_at` trigger to every table with `updated_at`, so a value set in SQL is overwritten.
- how found: `TestFR_PL_4_SettingsPartialUpdate_Integration` 第一次运行就失败 / (EN) failed on its first run.
- fix（中）：不在 SQL 里写 `updated_at`；没有字段的更新直接按读取处理，什么都不写。/ (EN) `updated_at` is no longer set in SQL; an update with no field is treated as a read and writes nothing.
- result（中）：2 连接池、12 个并发首次更新（三种字段）全部 200，只有一行，三个字段都保留；连续运行 10 次全绿。/ (EN) On a pool of 2, 12 concurrent first updates (three fields) all returned 200, left one row and kept all three fields; 10 runs in a row passed.
