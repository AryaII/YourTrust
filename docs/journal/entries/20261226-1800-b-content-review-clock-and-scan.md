# 评审“新证据”判断混用了两个时钟；入口扫描会被饿死 / "New evidence" compared two clocks; the entry scan could starve
- agent: b-content (a2) · feature: FR-RV-1 · type: bug (found by the clean-context review and a test)
- context / 背景: C3 之后，只有“新证据”才再开评审；我用评审团 `updated_at` 当关闭时间。/ After C3 only new evidence opens another round; I used the panel's `updated_at` as its close time.
- problem / 问题: `touch_updated_at` 触发器用数据库 `now()` 覆盖 `updated_at`，证据 `created_at` 用应用时钟；假时钟测试里比较结果反了。另外扫描 `LIMIT 100` 没有游标，C3 后一直被跳过的说法会永远占满前 100。/ The `touch_updated_at` trigger overwrites `updated_at` with the database `now()`, while evidence `created_at` uses the app clock; with a fake clock the comparison flipped. The scan had `LIMIT 100` and no cursor, so claims skipped forever after C3 could fill the top 100 for good.
- how found / 发现: `TestFR_RV_1_AfterEvidenceAfterC3_EarlierTimestamp_Integration` 失败；评审发现 1、2。/ That test failed; review findings 1 and 2.
- fix / 修复: 比较评审团 `created_at`（应用时钟）；提交证据后的尝试不做时间比较；扫描用 `(latest, id)` 键集游标跨轮继续。/ Compare with the panel's `created_at` (app clock); the post-commit attempt skips the time check; the scan carries a `(latest, id)` keyset cursor between runs.
- result / 结果: 新增 2 个测试，review 包连跑 3 次通过。/ 2 new tests; the review package passes 3 runs in a row.
