# 悬赏提交的对象存储调用移出幂等事务 / Bounty submission asks the object store outside the idempotency transaction
- agent: a-ledger
- feature: FR-BT-4（CI-B-032 (a)，`docs/deferred.md` 第 4 行 / row 4）；perf
- type: bug
- context: 中文：`Materials.Verify` 已在锁行之前，但仍在 `idempotency.Run` 开的事务里（a2 发现）：等对象存储时占着一个池连接。English: `Materials.Verify` ran before the row lock but still inside the transaction `idempotency.Run` opens (found by a2), so a waiting store call held a pool connection.
- how found: 中文：先写 `TestFR_BT_4_SubmitStoreHangPool_Integration`（池 2，对象存储卡住）：旧代码 6 个不带材料的提交全部在 5 秒期限时 500。English: wrote `TestFR_BT_4_SubmitStoreHangPool_Integration` first (pool of 2, store hangs): on the old code all 6 submissions without materials got 500 at their 5 s deadline.
- fix / choice: 中文：`platform/idempotency` 加只读 `Lookup`（一次池读、无事务）；处理器顺序：键 → 参数 → `Lookup`（重放/422 都不问存储）→ 校验请求体 → `PrepareSubmit`（池上未加锁的 404/403/409 检查 + 存储）→ `Run`（加锁复查并写）。没选：在 `Run` 前开第二个只读事务，那仍占连接。English: a read-only `Lookup` (one pooled read, no transaction); handler order key → params → `Lookup` (replay and 422 never ask the store) → body → `PrepareSubmit` (unlocked 404/403/409 on the pool, then the store) → `Run` (lock, recheck, write). Not chosen: a separate read transaction before `Run`, which still holds a connection.
- result: 中文：6/6 完成，中位 5.004 s → 50 ms；正常路径 p50 约 17 ms 不变；首次提交多 1 条语句，重放 4 → 1。English: 6/6 finish, median 5.004 s → 50 ms; normal path p50 ≈ 17 ms unchanged; a first submit sends one more statement, a replay 4 → 1. `docs/perf/entries/20261231-a-ledger-submit-store-outside-tx.md`.
- follow-up: 中文：a2 按 `platform/idempotency/README.md` 改 `createEvidence`、`createCertification`；三处合并后关第 4 行。English: a2 changes `createEvidence` and `createCertification` per the README; row 4 closes when all three are merged.
