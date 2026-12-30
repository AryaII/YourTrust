# Browser tests met the login rate limit / 浏览器测试撞上登录限流
- agent: c-frontend · feature: CI-O-011 (4) browser tests · type: bug
- context / 背景: first host run of `web/e2e` (owner, 2026-12-31): 5 of 7 failures came from the Nginx zone `yt_login` (10 a minute per address, burst 5), shared by login, register and refresh. / 首次宿主机运行 7 个失败中 5 个来自登录类限流区。
- how found / 发现: `register <nick> answered 429: {"code":"RATE_LIMITED",...}` in three specs; `user-entry` missing after a reload in `signIn` and `bounty-status` missing after a reload (a 429 on refresh leaves the page as a guest). / 三个 spec 注册收到 429；刷新后找不到登录标记。
- cause / 原因: all test users share one address, every load of a signed-in page calls refresh, the search and AI pre-check polls reloaded every 1–5 s, and the workers ran in parallel. / 所有用户同一地址，每次加载都要刷新令牌，轮询刷新频繁，且多进程并行。
- fix / 修复: `registerByApi` waits on 429 (`Retry-After`, else 7 s), at most 4 times; `reloadSignedIn` loads again after 7 s, at most 4 times, while the header shows the guest; the search poll runs on a visitor's page (no refresh); the AI pre-check poll loads every 8 s (90 s); `signIn` can end on the target page (one load less); one worker and a 180 s timeout with `E2E_BASE_URL`. The limit is unchanged and no internal route is used. / 注册遇 429 重试；刷新后仍是访客就等 7 秒再刷新；搜索轮询改用访客页；初审轮询放慢；单进程运行。未改限流，未调内部接口。
- result / 结果: compiled, linted and listed only (no browser in the container). / 只编译、lint、列出，未在浏览器里运行。
- follow-up / 后续: the owner decides separately whether refresh leaves `yt_login`. / 刷新是否移出该限流区由负责人另行决定。
