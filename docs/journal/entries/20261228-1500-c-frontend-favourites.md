# 收藏：悬赏页不知道是否已收藏，靠「重复收藏返回原行」补上 / Favourites: the bounty page cannot tell whether it is saved; a repeat save returning the row fills the gap
- agent: c-frontend (a4) · feature: FR-CL-7 (CI-B-023, CI-C-017) · type: trade-off, deviation
- context / 背景: 做「收藏 / 已收藏」按钮（说法页、悬赏页）和「我的收藏」列表（`/favourites` 与个人主页标签）。/ Built the 收藏 button (claim and bounty pages) and the 我的收藏 lists (`/favourites` and the profile tab).
- problem / 问题: CI-B-023 (5) 已决定加 `BountyDetail.my_favourite_id`，但字段不在 `api/openapi.yaml` 里；悬赏页打开时无法显示「已收藏」。/ CI-B-023 (5) decided `BountyDetail.my_favourite_id`, but the field is not in `api/openapi.yaml`; the bounty page cannot show 已收藏 on open.
- choice / 做法: 悬赏页按钮从「收藏」开始；已收藏的再按一次，服务端回原行（同一 `id`，CI-B-023 (2)），按钮变成「已收藏」并拿到取消要用的 id。没选：为一个按钮翻全部收藏列表（分页、每次打开多一次请求）。/ The bounty button starts at 收藏; pressing it on a saved bounty returns the existing row (same `id`, CI-B-023 (2)), so it turns 已收藏 with the id removal needs. Not taken: paging through the whole favourites list for one button.
- safety / 安全: 收藏带幂等键，5xx 和断网后再按用同一个键；删除回 404 视为已删；一次只发一个请求；换账号后迟到的答复丢弃。/ Saves carry an idempotency key reused after a 5xx or network error; a 404 on remove counts as removed; one request at a time; a late answer for another user is dropped.
- result / 结果: 17 个 `FR-CL-7` 测试通过。/ 17 `FR-CL-7` tests pass.
- follow-up / 后续: CI-C-017 (1)(2)(3)
