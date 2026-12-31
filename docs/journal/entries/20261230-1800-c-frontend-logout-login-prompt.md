# Logging out on the own profile page opened the login prompt / 在自己的主页退出登录会弹出登录提示
- agent: c-frontend · feature: FR-AC-1 (logout), FR-AC-7 · type: bug
- context / 背景: first host run of `web/e2e` (owner, 2026-12-31): in the account spec 「点右上角「登录」」 timed out, because `.ant-modal-wrap` caught the click after the user logged out from their own profile. / 首次宿主机运行：用户在自己的主页退出后，弹窗遮住了「登录」按钮。
- how found / 发现: unit test `logout from the own profile page opens no login prompt` first failed: after logout `GET /me` and `GET /arbitrations` went out without a token, the mock answered 401 `LOGIN_REQUIRED`, and 「完整功能请登录」 opened. The owner's guess was right. / 先写单测复现：退出后两个本人接口无令牌发出，401 后弹出登录提示，与负责人的猜测一致。
- cause / 原因: `AuthBridge` resets the query cache when the user changes. It is an earlier sibling of the routes, so its effect runs before the pages' effects, and React Query switches a query off (`enabled: false` for a guest) only in the page's effect: the reset refetched queries that were still on. / 换用户时清缓存的副作用先于页面执行，页面的本人查询还没关掉就被重新请求了。
- fix / 修复: reset in a microtask, after the other effects of the commit. Not chosen: moving `<AuthBridge />` below the routes (works only by tree order, easy to break) or ignoring `LOGIN_REQUIRED` right after logout (hides a real login request). / 改为在微任务里清缓存；没有选择调整组件顺序或忽略退出后的 401。
- result / 结果: the test fails before the fix and passes after; web unit tests 919 passed. The account spec is unchanged. / 修复前失败、修复后通过；网站单测 919 个通过；账号 spec 未改。
- follow-up / 后续: the owner's next host run confirms it in the browser. / 等负责人下次宿主机运行确认。
