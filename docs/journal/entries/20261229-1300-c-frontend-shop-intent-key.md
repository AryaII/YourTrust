# 商城「兑换」的幂等键：按意图而不是按次 / The shop's Idempotency-Key: per intent, not per press
- agent: c-frontend (a4)
- feature: FR-AC-4（重复点击只生成一单 / a double click makes one order）
- type: trade-off
- context / 背景: 积分商城页面的 `createShopOrder`；简报写“每次按下一个 Idempotency-Key”。/ The shop page's `createShopOrder`; the brief says "one Idempotency-Key per press".
- problem / decision / 问题: 每次按下都换新键时，5xx 或断网后再按一次可能扣两次分（第一次其实已成功）。/ A fresh key on every press can charge twice when the first request succeeded but its answer was lost (5xx, network).
- how found / 发现: 测试 `a 5xx or a lost connection: ... pressing again reuses the key (no second order)`。/ The test of that name.
- fix / choice / 做法: 双击由“同一时刻只发一个请求、所有「兑换」按钮禁用”挡住；键用 `useIntentKey`：没有确定答复时保留（再按一次是重试），确定答复（成功或 4xx）后作废，下次按下是新订单。没选：每次按下都新键。/ The double click is stopped by one request at a time with every button disabled; the key follows `useIntentKey`: kept while the answer is unknown (pressing again is a retry), dropped after a definitive answer, so the next press is a new order. Not taken: a new key on every press.
- result / 结果: `src/pages/shop.test.tsx` 13 个测试通过（双击只有 1 个请求；503 + 断网 + 成功三次请求同一个键；成功后再按是新键）。/ 13 tests green (a double click sends 1 request; 503, network error and success share one key; the press after a success has a new key).
- follow-up / 后续: none
