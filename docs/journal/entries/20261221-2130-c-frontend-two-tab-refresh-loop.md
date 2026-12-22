# 两个已登录标签页互相触发刷新，形成死循环 / Two signed-in tabs refreshed each other forever
- agent: c-frontend
- feature: FR-AC-1 (token refresh); PR #46
- type: bug, rejected (负责人评审退回 / sent back by the owner's review)
- context（中）：评审修复时加了“别的标签页写入刷新令牌就刷新一次”，用来跟随另一个标签页的登录。/ (EN) A review fix made a tab refresh whenever another tab wrote the refresh token, to follow a sign-in made elsewhere.
- problem（中）：刷新令牌每次轮换都会写入存储，另一个标签页收到 storage 事件后也去刷新，又写入一次，两个标签页来回触发，没有终点。负责人用两个实例模拟，一次登录后 1 秒内发出 142 次刷新。/ (EN) Every rotation writes the token, the other tab's storage event refreshes and writes again, and so on with no end. The owner's two-instance simulation made 142 refresh calls in 1 s after one sign-in.
- how found（中）：负责人评审。回归测试用两个 `Session` 实例共用一份存储并异步投递 storage 事件；去掉修复后，100 ms 内分别出现 5287 次和 21144 次刷新。/ (EN) The owner's review. Regression test: two `Session` instances on one storage with async storage events; without the fix it made 5287 and 21144 refreshes in 100 ms.
- fix（中）：令牌旁另存用户 id（`yt.session_user`）。已登录的标签页只在用户 id 变化（切换账号）时刷新；单纯的轮换不做任何事；访客标签页跟随登录时只刷新一次。没采用的方案是给刷新加节流：节流只能减慢循环，不能消除它。/ (EN) Store the user id next to the token (`yt.session_user`). A signed-in tab refreshes only when the id changes (account switch); a plain rotation does nothing; a guest tab follows a sign-in with one refresh. Not taken: throttling the refresh, which only slows the loop down instead of removing it.
- result（中）：轮换 1 次刷新；登录后访客标签页只刷新 1 次；切换账号刷新 1 次；退出 0 次。web 共 86 个测试全绿。/ (EN) Rotation → 1 refresh; sign-in followed by the guest tab with 1 refresh; account switch → 1; logout → 0. All 86 web tests green.
- follow-up（中）：无。/ (EN) none.
