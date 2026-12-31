# 检索退路不能拖垮连接池 / The search fallback can no longer take the pool (CI-O-016)
- agent: b-content
- feature: NFR-PERF (CI-O-016; E36, FR-CL-2)
- type: bug + perf + trade-off
- context: 中文：S1 大种子复测：`SearchClaims`+`CountSearchClaims` 占 96 % 的数据库时间，24 个连接全被检索占满，`getClaim` 500、`lookupClaims` 503。/ English: the S1 retest on the large seed: the two search statements took 96 % of database time, all 24 connections were held by searches, `getClaim` 500 and `lookupClaims` 503.
- problem / decision: 中文：取行失败（`ErrSearchDatabase`）不跳闸，但仍然退到更贵的 pg_trgm；退路没有并发上限，也没有超时；两个汉字的词没有三元组，每次读全部说法，总数还再读一遍。/ English: a failed row read did not trip the breaker but still went to the dearer pg_trgm; the fallback had no bound and no timeout; a two-character word has no trigram, reads every claim, and the count read them all again.
- how found: 中文：读代码 + `EXPLAIN (ANALYZE, BUFFERS)`（17 万条：页面 412 ms + 计数 373 ms）；ES 自己 2–8 ms。/ English: the code, and the plans (170 000 claims: page 412 ms + count 373 ms); ES itself 2–8 ms.
- fix / choice: 中文：每进程最多 4 条退路检索，满了立刻 429 + `Retry-After`（契约已有，CI-B-035 问是否改 503）；每条 2 s、每个语句 1 s；取行失败直接返回；ES 和取行各有自己的时限；页面带 `count(*) OVER ()`。/ English: at most 4 fallback searches per process, a full gate answers 429 + `Retry-After` at once (the contract's code; CI-B-035 asks about 503); 2 s each, 1 s per statement; a failed row read is returned; ES and the row read get separate budgets; the page carries `count(*) OVER ()`.
- result: 中文：连接池 8、检索全慢时，其他 24 个请求从全部 500 变成全部 200（中位约 110 ms）；退路一次请求 785 → 417 ms。/ English: pool of 8 with every search slow, the other 24 requests went from all 500 to all 200 (median about 110 ms); one fallback request 785 → 417 ms.
- follow-up: 中文：负责人重跑 S1；两个字的词要走索引需要迁移（CI-B-035 (2)）。/ English: the owner reruns S1; an index for two-character words needs a migration (CI-B-035 (2)).
