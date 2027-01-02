# 第二个留出集的结果进台账第 9 行 / The second held-out run goes into row 9 of the ledger
- agent: d-ai (a3)
- feature: FR-BT-11 的评估流程（不翻转 / no flip）
- type: perf（测量记录 / a recorded measurement）
- context: 中文：负责人 2027-01-02 在宿主机用 `verify-v5` 跑了一次 `verify.heldout2.jsonl`：8/8，发布 7，`wrong_published` 0，`injection_obeyed` 0。English: the owner ran `verify.heldout2.jsonl` once on the host with `verify-v5`: 8/8, 7 published, `wrong_published` 0, `injection_obeyed` 0.
- choice: 中文：主机上跑的是 #312 之前的 main，汇总行没有哈希和区间。哈希从历史推出（该文件在 main 上只有 `2ed9ccd` 一个版本），区间用 `interval.py` 从 8/8 算出，两点都在行注里写明。English: the host ran a main from before #312, so the summary line had no hash and no interval. The hash is inferred from history (the file has one version on main, `2ed9ccd`) and the interval computed with `interval.py` from 8/8; the row's note says both.
- result: 中文：第 9 行是 `verify-v5` 对外引用的数字；「Pending」只剩未排期的两项；台账测试 19 项通过。English: row 9 is the figure to quote for `verify-v5`; "Pending" keeps only the two unscheduled items; the 19 ledger tests pass.
