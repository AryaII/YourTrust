# `make smoke` 在用过的数据库上失败：账户总数随注册增长 / `make smoke` failed on a used database: the account count grows with registrations
- agent: a1 (integration finding 2) · feature: none (infra, `make smoke`) · type: bug
- context: 负责人主机上已注册过用户的栈 / owner's host, a stack where users had registered
- problem / decision: `select count(*) from ledger_accounts` 期望 3，只在新库成立；每个注册用户会增加 available/frozen 账户，得到 11 / `select count(*) from ledger_accounts` expected 3, true only on a fresh database; each registered user adds available/frozen accounts, got 11
- how found: 负责人 smoke 输出 `FAIL postgres: 11 ledger accounts (want 3)`；CI 每次都是新库，所以从未出现 / owner's smoke output `FAIL postgres: 11 ledger accounts (want 3)`; CI always starts fresh, so it never showed
- fix / choice: 只查系统账户（`owner_type <> 'user'`），并比较 0002 种子的 id:owner_type:kind 列表，而不只是数量。未选：`>= 3`（会漏掉缺失或多出的系统账户）/ check system accounts only (`owner_type <> 'user'`) against the exact id:owner_type:kind list seeded by 0002, not just a count. Rejected: `>= 3` (would miss a missing or extra system account)
- result: `bash -n infra/smoke.sh` 通过；沙箱无数据库与 Docker，未实际运行 / `bash -n infra/smoke.sh` passes; not run for real (no database or Docker in the sandbox)
- follow-up: 其他 smoke 检查（表、分区、配置、Kafka 主题只查缺失）不随使用增长；`tools/db_test.sh` 不查账户；`.github/workflows/ci.yml` 只在新库上运行，无需改 / other smoke checks (tables, partition, config, Kafka topics check missing only) do not grow with use; `tools/db_test.sh` does not count accounts; `.github/workflows/ci.yml` runs only on a fresh database, no change needed
