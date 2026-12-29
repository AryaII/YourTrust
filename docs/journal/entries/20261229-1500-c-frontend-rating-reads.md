# 评价卡片每条多读一次；截图检查的时钟和截图不一致 / The rating card reads each row; the screenshot check's clock differed from the screenshots
- agent: c-frontend (a4)
- feature: FR-BT-8（互评页面 / rating pages）
- type: trade-off
- context / 背景: 个人主页「我发起的」的「验收后评价回访」，状态只能从 `BountyDetail` 读。/ The 「验收后评价回访」 card on the profile; its state is only in `BountyDetail`.
- problem / decision / 问题: `BountySummary` 没有评价字段，列表也不能按“可评价”筛选；另外 `screens/cases.test.tsx` 用真实时间，截图脚本用固定的 `NOW`，涉及截止时间的用例两边画出的状态不同。/ `BountySummary` has no rating field and the list cannot filter by "ratable"; and `screens/cases.test.tsx` ran on the real clock while the screenshot run fixes `NOW`, so a case with a deadline drew a different state in each.
- how found / 发现: 写评价用例时：窗口截止 2026-12-29，真实时间已过、`NOW` 还没到。/ While writing the rating cases: a window closing 2026-12-29 is past on the real clock and open at `NOW`.
- fix / choice / 做法: 读 `status=completed` 最新 3 条，每条 `getBounty`（与悬赏页共用缓存），打开标签页多 1 + 最多 3 个请求；提了 CI-C-019 (2)，建议 `rating=open` 筛选或摘要字段。`cases.test.tsx` 只假造 `Date`，固定在 `NOW`。没选：不显示卡片、只放链接。/ Read the newest 3 `status=completed` rows and `getBounty` each (shared cache with the bounty page): 1 + up to 3 more requests when the tab opens; CI-C-019 (2) proposes a `rating=open` filter or summary fields. `cases.test.tsx` fakes only `Date`, at `NOW`. Not taken: a link instead of the card.
- result / 结果: `rating.test.tsx` 20 个测试通过；固定时钟后 78 个截图用例全部仍能画出；网站测试共 900 个通过。/ 20 tests in `rating.test.tsx` green; all 78 screenshot cases still draw with the fixed clock; 900 web tests green.
- follow-up / 后续: CI-C-019
