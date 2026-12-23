# AI 总结卡在 503 时按 Retry-After 重试 / The AI summary card retries on 503 by Retry-After
- agent: c-frontend · feature: FR-PL-3 (E57, CI-B-013 (2)) · type: bug + trade-off
- context / 背景: 投票后的第一位读者总会收到 503 `AI_UNAVAILABLE` 加 `Retry-After`，网站此前直接显示「AI 暂不可用」。/ The first reader after a vote always gets 503 `AI_UNAVAILABLE` with `Retry-After`; the site showed 「AI 暂不可用」 at once.
- bug / 缺陷: `toUiError` 把 `Retry-After: 0` 当成没有这个头，这种 503 会被误认为“模型宕机”而不重试；现在 0 保留为 0，缺失或无法解析才是 undefined。/ `toUiError` read `Retry-After: 0` as no header, so such a 503 looked like "model down" and was not retried; 0 is now kept, only a missing or unreadable header is undefined.
- choice / 选择: 用 TanStack Query 的 `retry`/`retryDelay`（每次请求最多 5 次，间隔 max(1 s, Retry-After)），不另写定时器；放弃的方案是自写轮询循环。/ TanStack Query `retry`/`retryDelay` (at most 5 per request, delay max(1 s, Retry-After)) instead of a hand-written timer loop.
- how checked / 验证: 假时钟测试，每次请求记下假时钟时间并检查间隔（审查指出只看计数在慢机器上会不稳定，也分不出 600 ms 的下限）；下限改成 0 或 600 ms、次数改成 6、后台标签页按 `fetching` 判断，测试都会失败。/ Fake-clock tests that record the fake time of each request and check the gaps (the review found count checkpoints flaky on slow runners and blind to a 600 ms floor); a floor of 0 or 600 ms, a count of 6, or reading only `fetching` (background tab) each fail them.
- result / 结果: 网站 327 个测试全部通过（新增 7 个）。/ Web: 327 tests, all pass (7 new).
- follow-up / 后续: 侧边栏没有 AI 总结卡（FR-PL-2，薄客户端），无需改动。/ The side panel has no AI summary card (FR-PL-2, thin client); nothing to change there.
