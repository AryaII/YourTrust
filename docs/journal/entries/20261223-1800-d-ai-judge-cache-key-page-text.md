# 同一说法判断的缓存键加入页面文字 / Judge cache key includes the page text
- agent: d-ai
- feature: FR-PL-6 (E15), CI-D-004 (1)(2)(5), CI-D-003 (1)
- type: contract change
- context: 中文：负责人决定缓存只在 ai-service、键加入 `sha256(title + snippet)`、服务端超时 3 秒。English: owner decided the cache lives in ai-service only, the key gains `sha256(title + snippet)`, the server timeout is 3 s.
- problem / decision: 中文：旧键只有 url_hash 和候选 id，一个人的注入片段得到的 `ok` 会给同网址的所有人 24 小时；`YT_AI_JUDGE_TIMEOUT_S` 上限还是 8 秒，设到 3 秒以上时 `timeout` 回答会晚于服务端放弃。English: the old key held only url_hash and candidate ids, so one person's injected snippet could hand its `ok` to everyone on that URL for 24 h; `YT_AI_JUDGE_TIMEOUT_S` still allowed up to 8 s, so a value ≥ 3 s would answer `timeout` after the server gave up.
- fix / choice: 中文：键 = sha256(url_hash + 排序后的候选 id + sha256(title, snippet))；title 和 snippet 按 JSON 数组拼接（不是直接相加），因为 "ab"+"c" 与 "a"+"bc" 对模型是不同输入；没有 snippet 与空 snippet 相同（模型都看到 ""）。单飞用同一个键，所以并发请求只在页面文字相同时共用一次调用。超时配置改为 < 3 秒。代价：命中率下降（同一网址不同选中文字不再命中）。English: key = sha256(url_hash + sorted ids + sha256(title, snippet)); title and snippet are joined as a JSON array, not plain concatenation, because "ab"+"c" and "a"+"bc" are different model inputs; no snippet equals an empty one (the model sees "" for both). Single flight uses the same key, so concurrent requests share a call only with identical page text. Timeout setting now < 3 s. Cost: lower hit rate (other selected text on the same URL misses).
- result: 中文：`pytest -k test_fr_pl_6_` 534 passed；全部 1002 passed。English: `pytest -k test_fr_pl_6_` 534 passed; full suite 1002 passed.
- follow-up: 中文：契约里的键说明仍是旧文字，等负责人的下一个契约 PR。English: the key text in `api/ai-service.openapi.yaml` is still the old one; waits for the owner's next contract PR.
