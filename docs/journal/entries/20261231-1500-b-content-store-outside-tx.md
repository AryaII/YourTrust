# createEvidence 与 createCertification 的对象存储调用移出幂等事务 / Object-store calls of createEvidence and createCertification moved out of the idempotency transaction
- agent: b-content
- feature: CI-B-032 (a)（`docs/deferred.md` 第 4 行 / row 4）；perf
- type: bug
- context: 中文：材料校验在锁行之前，但仍在 `idempotency.Run` 的事务里：对象存储卡住时，每个带材料的请求占一个池连接。English: the material check ran before the row lock but inside `idempotency.Run`'s transaction, so a hanging store held one pool connection per request with materials.
- how found: 中文：先写两处卡住测试（池 2、对象存储卡住）：旧代码下 6 个其他请求全部在 5 秒期限时 500。English: wrote the two hang tests first (pool of 2, store hangs): on the old code all 6 other requests got 500 at their 5 s deadline.
- fix / choice: 中文：按 a1 的 README：`Lookup`（重放、422 不问存储）→ 事务外校验 → `Run`；校验失败也交给 `Run` 回答，抢跑的重试照旧重放（各加一个测试）。没有像悬赏那样先做未加锁的 404 预查：原来材料 400 就排在说法 404 之前，顺序不变。English: per a1's README: `Lookup` (replay and 422 never ask the store) → verify outside any transaction → `Run`; a refusal is answered inside `Run` too, so a racing retry is still replayed (one test each). No unlocked 404 peek as in the bounty: a material 400 already came before the claim 404, and that order stays.
- result: 中文：6/6 完成，中位 5.005 s → 31.5 ms（证据）、5.001 s → 13.2 ms（认证）；首次请求多 1 条语句，p50 约 +0.3～1 ms；重放 4～5 → 1～2 条。English: 6/6 finish, median 5.005 s → 31.5 ms (evidence), 5.001 s → 13.2 ms (certification); a first request sends one more statement, p50 about +0.3 to 1 ms; a replay 4–5 → 1–2 statements. `docs/perf/entries/20261231-b-content-evidence-cert-store-outside-tx.md`.
- follow-up: 中文：三处都已合并后，负责人关闭第 4 行。English: with all three sites merged, the owner closes row 4.
