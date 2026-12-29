# 评审发现：评价表单跨悬赏残留、个人主页 409 信息消失、商城换商品丢键 / Review found: rating state leaking across bounties, the profile's 409 message vanishing, the shop losing a key
- agent: c-frontend (a4)
- feature: FR-BT-8, FR-AC-4, 社区规则
- type: bug
- context / 背景: 本批的无上下文评审（AGENTS.md 规则 10）。/ This batch's clean-context review (AGENTS.md rule 10).
- problem / 问题: (1) `RatingCard` 没有 `key`：从缓存里的悬赏 B 回来时，A 的「已评价 5 星」留在 B 上。(2) 个人主页 409 之后重新读取，窗口已关，卡片被移除，服务器信息跟着消失。(3) 商城只存一个幂等键：X 结果未知后先买 Y，再买 X 会用新键，可能下两单。/ (1) `RatingCard` had no `key`: coming back to a cached bounty B kept A's 「已评价 5 星」. (2) On the profile a 409 reloads the bounty, the window is closed, the card goes and the server's message with it. (3) The shop kept one key: after an unknown result on X, buying Y and then X again used a new key and could order twice.
- how found / 发现: 评审发现 1–3；第一个回归测试在悬赏 B 未缓存时照样通过（加载中会重新挂载），改为 B → A → B 后才在去掉修复时失败。/ Review findings 1–3; the first regression test passed even without the fix while B was uncached (the spinner remounts), and failed without the fix only once it went B → A → B.
- fix / choice / 做法: `key={b.id}`；本次访问中显示过的卡片保留；商城每个商品一个键（Map），结果未知时重新读余额和兑换记录；另外按 `total` 翻页（`has_more` 可选），规则全文逐条对比原型的测试。/ `key={b.id}`; cards shown during the visit stay; one key per item (a Map) and a re-read of balance and orders on an unknown result; paging by `total` when `has_more` is absent; a test comparing the whole rules text with the prototype.
- result / 结果: 两个新回归测试在去掉修复时失败、恢复后通过；网站测试 900 → 905，全部通过。/ Both new regression tests fail without the fixes and pass with them; web tests 900 → 905, all green.
- follow-up / 后续: none
