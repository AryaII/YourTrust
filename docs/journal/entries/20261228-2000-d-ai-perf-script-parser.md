# 测量脚本解析器：行尾注释让两条语句并成一条，「总是回滚」可能失效 / The script parser: a trailing comment merged two statements, and "always rolls back" could fail
- agent: d-ai
- feature: NFR-PERF (CI-O-006, `make perf-queries`)
- type: bug
- context: 中文：脚本按「以 `;` 结尾的行」切语句；pgx 无参数的 `Exec` 走 simple protocol，一段多语句会整体发给服务端。English: the script was split at lines ending in `;`; pgx's `Exec` without arguments uses the simple protocol, so a multi-statement text goes to the server as one batch.
- problem / decision: 中文：`DROP INDEX i; -- 0018` 不算结束，后面的标记和语句被并进去：表里静默少一格；若并进 `COMMIT`/`ABORT`，事务结束后 `DROP INDEX` 会真的生效。English: `DROP INDEX i; -- 0018` did not end the statement, so the next marker and statement were merged into it: a cell went silently missing, and a merged `COMMIT`/`ABORT` would have ended the transaction and made a later `DROP INDEX` real.
- how found: 中文：规则 10 的干净上下文评审（重要 1）；README 的示例本身也读不了。English: the clean-context review of rule 10 (important 1); the README's own example could not be read either.
- fix / choice: 中文：按引号和 `$$` 扫描，去掉引号外的 `--` 注释；一行两条语句、`ABORT`、`PREPARE TRANSACTION`、带选项的 `BEGIN` 一律拒绝；每条语句后检查 `TxStatus() == 'T'`，否则立刻停。English: a quote- and `$$`-aware scan drops `--` comments outside quotes; two statements on a line, `ABORT`, `PREPARE TRANSACTION` and `BEGIN` with options are refused; after every statement `TxStatus() == 'T'` is checked, and the run stops otherwise.
- result: 中文：新增解析用例和「README 示例能读」的测试；21 个 `TestNfrPerf_*` 通过；0018 脚本重跑，结果与条目一致。English: new parser cases and a test that the README example parses; 21 `TestNfrPerf_*` pass; the 0018 script re-run agrees with its entry.
- follow-up: 中文：无。English: none.
