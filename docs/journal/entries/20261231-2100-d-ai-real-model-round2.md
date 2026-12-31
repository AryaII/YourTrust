# 第二轮：一个原因改一处，留出样例，三次取中位数 / Round two: one change per cause, held-out samples, three runs (CI-O-015)
- agent: d-ai (a3)
- feature: 评测与提示词（不翻转功能）/ evals and prompts (no flip); FR-BT-5 `precheck-v3`, FR-BT-11 `verify-v3`
- type: trade-off
- context: 中文：`--explain` 显示四个原因：样例字段为空、`not_grounded` 一词三义、同一检索词重复、只找"官方"来源；温度 0 结果也不稳定。English: `--explain` showed four causes: empty sample fields, one word `not_grounded` for three cases, repeated identical queries, insisting on "official" sources; results vary at temperature 0.
- problem / decision: 中文：改动会被拿来对已知 40 条调优；"相同检索词"怎么判定；退回细节会不会泄进发布内容。English: changes risk being tuned on the 40 known samples; what "identical query" means; whether the rejection detail leaks into what is published.
- fix / choice: 中文：先提交 12 条留出样例再动提示词；`detail`（source_not_read / quote_not_in_page / body_not_near_quote）只进反馈，`DROP_REASONS` 不变并有测试；检索词按 NFKC、大小写、空白折叠后相等算相同，失败的检索不记，可重试；`--repeat` 输出最小/最大/中位数和每条样例对了几次，新增 `wrong_published`。没选：把步数上限调高（原因不在步数）。English: held-out samples committed before any prompt change; `detail` goes to feedback only, `DROP_REASONS` unchanged and tested; queries equal after NFKC, case and white-space folding count as identical, a failed search is not remembered; `--repeat` prints min/max/median and per-sample hits, plus `wrong_published`. Not chosen: a higher step limit (steps were not the cause).
- result: 中文：`pytest` 2277 通过（新增 26 个，两种引擎都测）；假模型基线：核实 0.9688，`wrong_published` 1（v-022），与第一轮相同。English: `pytest` 2277 passed (26 new, both engines); fake baseline: verify 0.9688, `wrong_published` 1 (v-022), as in round one.
- follow-up: 中文：负责人按 README 顺序跑真实模型（已知集各 3 次，再跑留出集一次）。English: the owner runs the real model in the README's order (known sets 3 times each, then held-out once).
