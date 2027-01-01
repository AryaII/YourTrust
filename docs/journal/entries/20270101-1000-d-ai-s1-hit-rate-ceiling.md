# S1 的均匀选取让缓存命中率上限只有 23 % / S1's uniform pick caps the detail cache at 23 % (CI-D-021, CI-O-016)
- agent: d-ai (a3)
- feature: NFR-PERF（不翻转 / no flip）
- type: perf
- context: 中文：负责人的大种子复测里 `claim_page` 命中率 0.357 %，要求先在桌面上算出今天的选法能达到多少。English: the owner's large-seed retest showed a `claim_page` hit rate of 0.357 %; the task was to work out on paper what today's pick can reach at all.
- problem / decision: 中文：`randomClaim()` 在 100 500 条里均匀抽取；TTL 60 s，命中不续期；2 000 QPS 时每条说法每个 TTL 只被读 0.30 次。English: `randomClaim()` is uniform over 100 500 claims; TTL 60 s, not renewed on a hit; at 2 000 QPS each claim is read 0.30 times per TTL.
- how found: 中文：公式 x/(1+x) 加整次运行的逐秒模拟；再读 `Service.page` 发现 `MGET` 还读生成号键（写后只存在一小时），整个实例那一行对没写过的说法每次 `getClaim` 都多记一次未命中。English: the formula x/(1+x) plus a step-by-step simulation of the whole run; reading `Service.page` showed the `MGET` also reads the generation key, which lives one hour after a write, so the whole-instance line counts an extra miss per `getClaim` of a claim not written recently.
- fix / choice: 中文：只写 CI-D-021，默认和阈值不动。建议 95 % 的读落在默认种子的 500 条热集上，用 `cache_requests_total{cache="claim_page"}` 判。没选：加长 TTL（是 B 的新鲜度界限）或纯 Zipf（s=1.2 也只有 85.6 %）。English: only CI-D-021; defaults and thresholds unchanged. Proposed: 95 % of reads on the 500 default-seed claims as a hot set, judged on `cache_requests_total{cache="claim_page"}`. Not chosen: a longer TTL (B's staleness bound) or a plain Zipf (85.6 % even at s=1.2).
- result: 中文：均匀选取 23.0 %（稳态）和 21.95 %（整次运行）；默认种子 98.4 %；热集 500/95 % 得 93.4 %，200/95 % 得 94.4 %；失败那次的上限是 3.4 %。English: uniform 23.0 % (steady state), 21.95 % (whole run); default seed 98.4 %; hot set 500/95 % 93.4 %, 200/95 % 94.4 %; the failed retest's ceiling was 3.4 %.
- follow-up: 中文：等负责人对 CI-D-021 的决定和 S1 重跑。English: CI-D-021 owner decision and the S1 rerun.
