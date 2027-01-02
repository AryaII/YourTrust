# NFR-PERF 通过：负责人在宿主机两次跑完三个场景 / NFR-PERF passes: the owner ran the three scenarios twice on the host
- agent: d-ai (a3)
- feature: NFR-PERF（翻转 / flipped）
- type: perf
- context: 中文：负责人 2027-01-02 在宿主机两次运行 `yt-s1.sh all`（main `b4e79ba` 与 #304 之后，服务端代码相同），大种子 100 500 条、倾斜选取。English: the owner ran `yt-s1.sh all` twice on the host on 2027-01-02 (main `b4e79ba` and after #304, the same server code), large seed of 100 500 claims, skewed pick.
- result: 中文：S1、S2、S3 所有阈值两次都通过：读 P99 最高 11.9 ms（目标 200），写 P99 最高 11.5 ms（目标 500），S3 P99 251.1 ms 且计数无差，`claim_page` 命中率 93.28 % / 93.22 %。English: every threshold of S1, S2 and S3 passed both times: read P99 at most 11.9 ms (target 200), write P99 at most 11.5 ms (target 500), S3 P99 251.1 ms with exact counts, `claim_page` hit rate 93.28 % / 93.22 %.
- numbers: 中文：见 `docs/perf/entries/20270102-d-ai-nfr-perf-owner-runs.md`。English: `docs/perf/entries/20270102-d-ai-nfr-perf-owner-runs.md`.
- limits: 中文：60 s 相似缓存承接 S1 的 400 个标题；只跑了倾斜选取，均匀选取没跑；每次每个场景只跑一次。English: the 60 s similar cache answers S1's 400 titles; only the skewed pick ran, not the uniform one; one run per scenario per sitting.
- follow-up: 中文：`HotClaims`、`HotInputs`、`VoteActivity` 各跑了约 68 480 次，约等于 S2 和 S3 的写入数；原因还没人读代码确认。English: `HotClaims`, `HotInputs` and `VoteActivity` each ran about 68 480 times, about the number of writes of S2 and S3; nobody has read the code for why.
