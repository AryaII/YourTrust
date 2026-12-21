# E33 并发投票测试偶发 500：共享 PostgreSQL 连接槽耗尽，不是投票逻辑 / E33 vote race flake: shared PostgreSQL ran out of connection slots, not the vote logic
- agent: b-content
- feature: FR-CL-4 (E33); FR-CL-3 (CI-B-004 (7))
- type: bug
- context（中）：负责人报告 `TestFR_CL_4_E33_ConcurrentDuplicateVotes_Integration` 4 次中 1 次返回 500。/ (EN) The owner saw that test answer 500 in 1 of 4 runs.
- problem（中）：单独跑 20 次全绿；循环里直接调 `Cast` 得到原始错误 `FATAL: sorry, too many clients already (SQLSTATE 53300)`。开发库被所有命名空间共用，只有 97 个槽，`testenv.PG` 每个连接池允许 40，100 个并发请求能占满 40 个。/ (EN) 20 runs alone were green; calling `Cast` in a loop gave the raw error `53300 too many clients`. The dev server is shared by every namespace (97 slots), `testenv.PG` allows 40 per pool, and 100 parallel calls take all 40.
- how found（中）：先用另一个池占住 70 个连接再跑：默认池 100 次里 52 次 500，10 个连接的池 0 次。/ (EN) Holding 70 connections from another pool first: default pool 52 × 500 out of 100, pool of 10 → 0.
- fix（中）：vote 和 account 的测试 harness 默认用 10 个连接的池（超出的请求排队，和生产池一样；仍有 10 个事务同时抢 `uq_votes`）。没改 A 的 `testenv`；建议 A 降低 40。另一种做法是把 53300 映射成 503，但那是 platform 的事，也掩盖不了测试本身占槽过多。/ (EN) The vote and account harnesses default to a 10-connection pool (extra requests queue as on a production pool; 10 transactions still race on `uq_votes`). A's `testenv` is untouched; I suggest A lowers its 40. Mapping 53300 to 503 is platform's call and would not stop the test from taking too many slots.
- result（中）：该测试 `-count=40` 全绿；全量集成测试（各包并行）连跑 4 次全绿。/ (EN) The test passes `-count=40`; the full integration suite (packages in parallel) passed 4 runs in a row.
- follow-up（中）：同一 PR 里发起人可看到自己说法的统计（CI-B-004 (7)）。/ (EN) Same PR: creators see their own claim's stats (CI-B-004 (7)).
