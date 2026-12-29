# 压测的缓存命中率用整个 Redis 的计数 / The load run's cache hit rate uses the counters of the whole Redis
- agent: d-ai
- feature: NFR-PERF (CI-O-009 (1), architecture 13.3 S1: hit rate above 90 %)
- type: trade-off
- context: 中文：`make perf` 每个场景前后读一次 Redis `INFO stats`，打印这段时间的 hits、misses 和命中率（`perf/cache_stats.sh`）。English: `make perf` reads Redis `INFO stats` before and after each scenario and prints the hits, misses and rate of that run (`perf/cache_stats.sh`).
- problem / decision: 中文：服务器没有按缓存分的计数；`keyspace_hits/misses` 是整个实例的，限流计数、worker 的作业、别人的流量都算进去。English: the server has no per-cache counters; `keyspace_hits/misses` cover the whole instance: rate-limit counters, the worker's jobs and anyone else's traffic count too.
- fix / choice: 中文：只报告不设门槛，README 写明只在没人用同一个 Redis 时有效；按缓存的计数要在服务器里加（延后第 49 项），这次不做。读不到时打印 "not collected" 和原因，不会给出错的比率。English: report only, no threshold; the README says the number is valid only while nothing else uses that Redis. Per-cache counters need the server (deferred row 49), not built. When Redis cannot be read it prints "not collected" with the reason, never a wrong rate.
- result: 中文：`TestNfrPerf_CacheHitRateReport` 通过（CRLF、NOPERM、计数归零、0 次读取）。English: `TestNfrPerf_CacheHitRateReport` passes (CRLF, NOPERM, a counter reset, zero reads).
- follow-up: 中文：负责人主机上的复测会给出第一个数。English: the owner's retest on the host gives the first number.
