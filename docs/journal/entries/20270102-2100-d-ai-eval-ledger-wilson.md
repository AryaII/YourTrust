# 评估结果台账、文件哈希和 Wilson 区间 / An eval results ledger, the file hash and the Wilson interval
- agent: d-ai (a3)
- feature: FR-BT-11 / FR-BT-5 的评估流程（不翻转 / no flip）
- type: design trade-off
- context: 中文：负责人 2027-01-02 要求：结果台账、汇总行打印评估文件哈希、准确率的 95 % Wilson 区间（只报告）、「Before a round」一节和固定标准。English: the owner asked on 2027-01-02 for a results ledger, the evals file's hash on the summary line, a 95 % Wilson interval (report only), a "Before a round" section and standing criteria.
- choice: 中文：`--repeat` 行列出每次运行各自的区间，不合并成一个：三次运行评的是同一批样本，合并会把每个样本算三次、区间偏窄。旧轮次的哈希从 git 历史推出（运行当时没打印），台账里写明是推断。English: the `--repeat` line lists each run's own interval and does not pool them: the runs score the same samples, so pooling counts each sample three times and gives too narrow an interval. The hashes of past rounds are inferred from git history (the runs printed none), and the ledger says so.
- guard: 中文：测试要求台账里每个评估文件的「(current)」哈希等于磁盘上的文件，改文件就必须加一行版本。English: a test requires each evals file's "(current)" hash in the ledger to equal the file on disk, so changing a file forces a new version line.
- result: 中文：ai-service 全部测试通过，ruff、mypy 通过；区间从不影响退出码（有测试）。English: all ai-service tests pass, ruff and mypy clean; the interval never changes an exit code (tested).
