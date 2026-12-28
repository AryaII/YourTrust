# 每个请求的 SQL 条数与耗时、pprof、测量脚本的一个错误 / Statements per request, pprof, and a bug in my measuring script
- agent: a-ledger
- feature: CI-O-007 (NFR-PERF support; no features.json entry)
- type: perf
- context: 中文：pgx tracer 计数，计数器放在请求 context 里（`db.WithStats`），`httpx.AccessLog` 写 `db_queries`、`db_ms`；pprof 单独监听（`platform/debugsrv`）。English: a pgx tracer counts into a counter carried in the request context (`db.WithStats`); `httpx.AccessLog` writes `db_queries` and `db_ms`; pprof on its own listener (`platform/debugsrv`).
- problem / decision: 中文：计数规则要稳定，因为别人的测试会比较条数：BEGIN/COMMIT 计入，pgx 自己做的语句缓存 prepare 不计（否则冷热连接条数不同）；嵌套计数器同时计入两层。English: the rules must stay stable because other tests compare counts: BEGIN/COMMIT count, pgx's own statement-cache prepare does not (it would differ between cold and warm connections); nested counters count into both.
- how found: 中文：`TestStatsIntegration_Rules` 每条规则一个子测试；第一次测量时两个构建结果一样，查到种子阶段的服务器没被杀掉（`$!` 是 shell 函数子进程），两轮都打到了同一个旧进程。English: `TestStatsIntegration_Rules`, one subtest per rule; in the first measurement both builds looked alike: the seed-phase server was never killed (`$!` was the subshell of a shell function), so both runs hit that one process.
- fix / choice: 中文：`(exec env ...) &` 让 `$!` 就是服务器，启动前检查端口空闲；1000 QPS 两边都过载，改用两边都无错误的 200 QPS。English: `(exec env ...) &` so `$!` is the server, plus a busy-port check before start; 1 000 QPS overloaded both builds, so 200 QPS, which both pass without errors.
- result: 中文：200 QPS 各 3 轮，差异小于同一构建轮间波动；微基准请求内约 108 ns/条、请求外约 4 ns。顺带发现搜索约 200 ms 花在 PostgreSQL。English: 200 QPS, 3 runs each, the gaps are smaller than the spread between runs; micro-benchmark about 108 ns per statement in a request, about 4 ns outside. Side finding: search spends about 200 ms in PostgreSQL.
- follow-up: 中文：`docs/perf/entries/20261229-a-ledger-db-tracer-cost.md`；搜索的数据库耗时交给 a2。English: `docs/perf/entries/20261229-a-ledger-db-tracer-cost.md`; search's database time goes to a2.
