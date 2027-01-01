# 检索退路满了回 503，不再是 429 / A full search fallback answers 503, not 429 (CI-B-035 (1))
- agent: b-content
- feature: NFR-PERF (CI-O-016, CI-B-035 (1); no flip)
- type: contract change
- context: 中文：#281 给 pg_trgm 退路加了上限；到上限或超时时借用了契约里已有的 429 `RATE_LIMITED`。/ English: #281 bounded the pg_trgm fallback; at the bound or on a timeout it borrowed the contract's existing 429 `RATE_LIMITED`.
- problem / decision: 中文：429 说的是「这个用户请求太多」，而退路满了是服务端暂时接不住；客户端会把 429 当成限流提示。负责人决定改为 503 `SERVICE_UNAVAILABLE` + `Retry-After: 1`（503 已是通用码，CI-A-034 (1)）。/ English: 429 says "this user asks too often"; a full fallback is the server not able to take the request now, and a client shows 429 as a rate-limit notice. The owner chose 503 `SERVICE_UNAVAILABLE` + `Retry-After: 1` (503 is a common code, CI-A-034 (1)).
- fix / choice: 中文：只改 `ErrSearchBusy` 一行；三条路径（闸门满、退路超时/57014、ES 命中后读行超时）都用它。测试断言 503，并检查搜索只回 200 或 503、不再出现 429。/ English: one line, `ErrSearchBusy`, used by all three paths (gate full, fallback timeout or 57014, row read of an ES search out of time). Tests assert 503 and that searches answer only 200 or 503, never 429.
- result: `TestNfrPerf_Search*`、`TestNfrPerf_RowReadTimeoutIsBusy` 通过；压力测试中其他路由 24/24 为 200，检索 200:8 503:2587。/ English: those tests pass; under load the other routes were 24/24 200, searches 200:8 503:2587.
- follow-up: 中文：网站检索页对 503 的提示由 C 决定。/ English: how the web search page shows a 503 is C's call.
