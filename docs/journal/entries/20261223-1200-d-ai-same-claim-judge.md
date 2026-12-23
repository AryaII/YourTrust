# 同一说法判断：模型只写序号，id 由代码映射 / Same-claim judge: the model writes a number, code maps the id
- agent: d-ai
- feature: FR-PL-6 (E15)
- type: trade-off
- context: 中文：把 `/v1/judge-same-claim` 从 503 桩换成真实判断（同步 HTTP，用户在等）。English: replaced the 503 stub of `/v1/judge-same-claim` with a real judgement (synchronous HTTP, the user is waiting).
- problem / decision: 中文：模型若直接输出 claim id，注入文本可以让它回一个任意 id；同步路径也不能像 Kafka 任务那样 1/5/30 秒重试。English: if the model wrote the claim id, injected text could make it return any id; a synchronous path cannot retry 1/5/30 s like the Kafka tasks.
- how found: 中文：设计时；`test_fr_pl_6_injection_obeying_output_is_rejected`（含 `id-instead-of-number`、`extra-keys`）。English: at design time; `test_fr_pl_6_injection_obeying_output_is_rejected` (incl. `id-instead-of-number`, `extra-keys`).
- fix / choice: 中文：输出 `{"match": 0..n, "reason"}`，代码按序号取请求里的 id；模型看不到 id。不重试，总时限 2.5 秒含一次修复，超时回 `timeout`；预算用完 503 不调用；只缓存 `ok`（24 h，进程内，单飞）。未选：模型输出 id 再校验是否属于候选（仍能被引导选错，且多一类失败）。风险：进程内缓存和预算重启即丢、多实例各算各的（同 CI-D-001 的预算说明）；被操纵但格式正确的答案代码识别不了，靠用户确认绑定。English: output `{"match": 0..n, "reason"}`; code takes the id from the request by number; the model never sees ids. No retry; 2.5 s total including one repair, then `timeout`; budget used up → 503 with no call; only `ok` is cached (24 h, in process, single flight). Not chosen: model writes the id and code checks it is a candidate (can still be steered, and adds a failure kind). Risk: in-process cache and budget reset on restart and are per instance; a well-formed manipulated answer cannot be caught by code, the user's confirmation is the defence.
- result: 中文：`pytest -k test_fr_pl_6_` 527 passed；全部 991 passed。English: `pytest -k test_fr_pl_6_` 527 passed; full suite 991 passed.
- follow-up: CI-D-004（3 秒还是 8 秒、缓存在哪一侧 / 3 s or 8 s, which side caches）
