# 仲裁完成也写公开时间，参数在调用方事务上读 / Arbitrated completions set the public time; the parameter is read on the caller's transaction
- agent: a-ledger
- feature: FR-BT-9, CI-A-031 (2)(3)(4)
- type: trade-off, performance
- context: 中文：B14、B16 现在和 B10 一样写 `result_public_at`；公开后非当事人也拿到材料。English: B14 and B16 now set `result_public_at` as B10 does; once public, non-parties get the materials too.
- problem / decision: 中文：`CloseArbitration` 跑在仲裁模块已打开的事务里，四条调用路径各自在事务前读参数；`bounty.result_public_days` 不能再走连接池读（AGENTS.md §8）。English: `CloseArbitration` runs inside the arbitration module's open transaction, whose four call paths each read their parameters before it; `bounty.result_public_days` may not be read through the pool there (AGENTS.md §8).
- fix / choice: 中文：在同一个 `tx` 上用一个新的 `params.Reader` 读一次（review 模块已有先例），只在 B14/B16 读，多一条语句。没有选"把天数加进 `arbitration.BountyClose`"：要改仲裁模块的接口和四条路径，让它读别的模块的参数。English: one read on the same `tx` with a fresh `params.Reader` (module review does the same), on B14/B16 only, one statement more. Not chosen: a field in `arbitration.BountyClose`, which changes the arbitration interface and four paths and makes it read another module's parameter.
- result: 中文：`TestFR_BT_9_*` 全部通过（B14、B16 写列，B15 不写，旧的 NULL 行按完成事件算）；迁移 0020 的索引在 15 000 条评分时往返时间减半，150 000 条时短 7 倍，1 500 条时看不出差别。English: all `TestFR_BT_9_*` pass (B14 and B16 set the column, B15 does not, an old NULL row counts from the completion event); the 0020 index halves the round trip at 15 000 ratings, 7× shorter at 150 000, no visible gain at 1 500.
- follow-up: 中文：B17 做的时候同样写这一列。English: B17 sets the column too when it is built.
