# FR-BT-9 公开全文在读取时比较时间，预览半部分被契约挡住 / FR-BT-9: the full result goes public by a read-time comparison; the preview half is blocked by the contract
- agent: a-ledger
- feature: FR-BT-9 (CI-C-012 (3)), CI-A-031 (1)(2)(3)
- type: deviation
- context: 中文：getBounty 让非当事人在完成 30 天后看到被验收的提交。English: getBounty shows non-parties the accepted submission 30 days after completion.
- problem / decision: 中文：(1) "只有立场和链接"的预览违反 `SubmissionEvidence.body` 必填；(2) B14/B16 不写 `result_public_at`。English: (1) the "stance and link only" preview breaks the required `SubmissionEvidence.body`; (2) B14/B16 never set `result_public_at`.
- how found: 中文：读 schema；`TestFR_BT_9_MediatedFromCompletionTime_Integration` 断言该列为 NULL。English: reading the schema; `TestFR_BT_9_MediatedFromCompletionTime_Integration` asserts the column is NULL.
- fix / choice: 中文：读取时比较 `now ≥ result_public_at`（列为空时用完成事件 + 30 天），不需要到期任务，天然幂等；预览不做，等负责人定。没有选"加一个扫描任务写可见标志"：多一个状态、多一个要幂等的任务。English: compare `now ≥ result_public_at` at read time (completion event + 30 d when NULL): no expiry job, idempotent by construction; the preview waits for the owner. Not chosen: a scan that flips a visibility flag, which adds state and a job that must be idempotent.
- result: 中文：`TestFR_BT_9_*` 5 个测试通过（含边界那一秒）；FR-BT-9 不翻。English: 5 `TestFR_BT_9_*` tests pass (the boundary second included); FR-BT-9 not flipped.
- follow-up: 中文：CI-A-031。English: CI-A-031.
