# 喜爱度加上「不喜欢」，按钮标签固定 / 不喜欢 in the like column, with fixed button labels
- agent: c-frontend · feature: FR-CL-3, FR-CL-4（CI-O-002） · type: trade-off
- context / 背景: 说法页的喜爱度栏原来只有一个切换按钮「喜欢 / 已喜欢」；契约新增 `value=dislike`、`MyVotes.dislike`、`ClaimStats.dislike_count`。/ The like column had one toggle 「喜欢 / 已喜欢」; the contract added `value=dislike`, `MyVotes.dislike` and `ClaimStats.dislike_count`.
- decision / 决定: 两个按钮的标签固定（「喜欢」「不喜欢」），已选的用 `aria-pressed` 和主色标出，旁边显示「再点一次可取消」，与可信度栏一致；没有选「已喜欢 / 已不喜欢」，因为后者读起来别扭，两栏的标签规则也会不同。/ Fixed labels, the chosen one marked with `aria-pressed` and the primary colour, plus 「再点一次可取消」, as in the credibility column. Not chosen: 「已喜欢 / 已不喜欢」, which reads badly and would make the two columns differ.
- decision 2 / 决定 2: 百分比在两种票都有时限制在 1–99（与旧的喜欢条相同），避免「1 人喜欢，500 人不喜欢」旁边显示 0 %；没有 `dislike_count` 的旧服务器沿用 `participant_count` 条。/ The share is kept within 1–99 while both counts are positive (as the old bar), so 0 % never stands next to 「1 人喜欢」; an older server without `dislike_count` keeps the `participant_count` bar.
- result / 结果: 新增 12 个测试（喜欢条 3 个、本人投票文字 1 个、投票 8 个，其中 2 个来自审查：创建者可投不喜欢、撤回不喜欢时连点只发一次）；网站全部测试通过。/ 12 new tests (3 bar, 1 own-vote line, 8 vote; 2 from the review: the creator may dislike, a double click on withdrawing a dislike sends one request); the whole web suite passes.
- follow-up / 后续: 无 / none
