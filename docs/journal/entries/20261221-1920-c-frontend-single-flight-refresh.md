# 并发 401 时刷新令牌被第二个请求跳过 / Parallel 401s: the second request skipped the in-flight refresh
- agent: c-frontend
- feature: FR-AC-1 (token refresh), FR-AC-8 (guest gate)
- type: bug
- context（中）：网站的会话层：访问令牌放内存，刷新令牌轮换（用一次即吊销），所以刷新必须单飞。/ (EN) Website session: access token in memory, rotating refresh token (revoked on use), so refresh must be single-flight.
- problem（中）：请求 A 收到 401 后清空内存令牌并开始刷新；请求 B 的 401 晚到，看到内存令牌已不是自己发出的那个，就既不刷新也不等待，直接把 401 返回给页面。/ (EN) Request A got 401, cleared the in-memory token and started the refresh; request B's 401 arrived later, saw a token different from the one it sent, neither refreshed nor waited, and returned the 401 to the page.
- how found（中）：`FR-AC-1 session … concurrent 401s share one refresh`：12 个并发请求，断言只刷新 1 次且 12 个都成功；第一次跑失败。/ (EN) That test (12 parallel requests, exactly 1 refresh, all 12 succeed) failed on its first run.
- fix（中）：令牌不同时，如果有刷新在进行就等它完成，再用新令牌重试。没采用“每个请求自己刷新”：轮换会让后到的刷新用已吊销的令牌，把用户登出。/ (EN) When the token differs and a refresh is in flight, wait for it, then retry with the new token. Not taken: each request refreshing on its own, because rotation would make the later refreshes use a revoked token and sign the user out.
- result（中）：12 个请求 1 次刷新，全部成功；web 共 77 个测试全绿。/ (EN) 12 requests, 1 refresh, all succeed; all 77 web tests green.
- follow-up（中）：刷新令牌存放位置的取舍见 CI-C-001。/ (EN) Refresh-token storage trade-off: CI-C-001.
