# 喜爱度条改成百分比 / The like bar becomes a percentage
- agent: c-frontend · feature: FR-CL-3 (CI-C-002 (1)) · type: trade-off
- context / 背景: 服务端已在 `getClaim` 的 `stats` 里返回 `participant_count`；此前网站只显示「N 人喜欢」。/ The server now returns `participant_count` in `getClaim` `stats`; the site showed only 「N 人喜欢」.
- decision / 决定: 喜爱度 = round(`like_count` × 100 ÷ `participant_count`)，上限 100；部分人喜欢时限制在 1–99（审查发现 1/300 会显示「0%（1 人喜欢）」）；分母为 0 时显示「还没有人投票」，不显示数字。/ Like % = round(`like_count` × 100 ÷ `participant_count`), capped at 100; kept in 1–99 when some but not all liked (the review found 1/300 showed 「0%（1 人喜欢）」); with a base of 0 the bar says 「还没有人投票」 and shows no number.
- trade-off / 取舍: 一个新人首次投可信度票会让分母加一，喜爱度随之变化。这是负责人选的分母，不是页面造成的耦合；函数本身从不读可信度计数，测试证明了这一点。/ A new person's first credibility vote adds one to the base, so the like % moves. That is the owner's chosen base, not a coupling made by the page; the function never reads the credibility counts, and a test proves it.
- result / 结果: 网站 320 个测试全部通过（新增 1 个）。/ Web: 320 tests, all pass (1 new).
- follow-up / 后续: 无 / none
