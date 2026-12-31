# Website refresh token moves to the HttpOnly cookie / 网站刷新令牌改由 HttpOnly cookie 保存
- agent: c-frontend · feature: CI-O-012 (2), FR-AC-1 (deferred row 1) · type: trade-off
- context / 背景: a2's server side is merged (#268); the website now sends `X-YT-Client: web` and an empty `refresh_token` and keeps only `yt.session_user` in `localStorage`. / 服务端已合入；网站发送 `X-YT-Client: web` 与空的 `refresh_token`，本地只保留 `yt.session_user`。
- decision 1 / 决定一: a `yt.refresh_token` left by an older version is deleted at load and signs the user out (「登录已过期」, no request). One last body-mode refresh cannot move the session to the cookie: the contract answers a body token in the body again. / 旧版本遗留的令牌在加载时删除并登出；按契约，正文模式刷新仍从正文返回，无法迁移到 cookie。
- decision 2 / 决定二: the page cannot see the cookie, so "another tab rotated it" can no longer be detected; without Web Locks a 401 refresh is tried once more, with Web Locks a 401 is final. / 页面看不到 cookie，无法判断别的标签页是否已轮换；无 Web Locks 时 401 再试一次，有则直接判定失效。
- also / 另外: AuthBridge now listens before `init` (else the sign-out notice of decision 1 was lost); `e2e/support.ts` registers through `page.request` so the cookie lands in that browser context; the search poll returns a state instead of throwing (host run 2026-12-31). / 监听先于 init；端到端注册改走 `page.request`；搜索轮询改为返回状态而非抛错。
- result / 结果: `npm test` 927 passed; a recording storage proves no path (login, refresh, reload, logout) writes a token. / 全部 927 个测试通过；记录型存储证明任何路径都不写令牌。
- follow-up / 后续: the browser tests need the owner's host run (no browser in the container). / 浏览器测试需负责人在宿主机运行。
