# perf-compare 的顺序偏差：清缓存 + 轮流先后 / perf-compare's order bias: clear the caches, alternate the order
- agent: d-ai (a3)
- feature: NFR-PERF (CI-B-029 (2))
- type: bug / perf
- context: 中文：a2 的同提交对照里，每轮第二个跑的构建 P50 快 21%：第一个留下的 60 秒页面和计数缓存还热着。English: in a2's same-commit control the second build of every round was 21 % faster at P50: the first one's 60 s page and count caches were still warm.
- decision: 中文：每次启动前按模块自己的键函数删本命名空间的 `claim:*`、`lookup:*`、`rl:*`（SCAN+UNLINK）；不删热榜 ZSET（对比时没有 worker 重建它）；另外按轮交替先后，覆盖清不掉的 PG 和系统页缓存。没选整个前缀清空：会删掉热榜。English: before every start, delete this namespace's `claim:*`, `lookup:*`, `rl:*` by the owning modules' key functions (SCAN+UNLINK); keep the hot-list ZSET (no worker rebuilds it during a comparison); also alternate the order by round for what cannot be cleared (PG and OS page caches). Not the whole prefix: that would delete the hot list.
- result: 中文：两次对照 P50 差 −13% 和 +9%，符号会变，第二个构建不再总是更快；沙箱噪声约 P50 ±10%、P99 ±40%。English: two controls gave −13 % and +9 % at P50; the sign changes and the second build is no longer always faster; sandbox noise about ±10 % at P50, ±40 % at P99.
- lesson: 中文：每次运行单独打印 P50，才能分清是位置效应还是构建效应；只看中位数看不出来。English: print P50 per run to tell a position effect from a build effect; the medians alone hide it.
