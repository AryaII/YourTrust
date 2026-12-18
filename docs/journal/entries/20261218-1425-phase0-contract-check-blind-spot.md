# contract_check 的枚举盲点 / Blind spot in contract_check enum comparison
- agent: phase0 · feature: NFR (contract consistency), brief acceptance "change one enum value → fails" · type: bug
- context: 在临时副本里证明“改一个枚举值，make contract-check 会失败” / proving in a temp copy that changing one enum value fails make contract-check
- problem / decision: 第一次把 `listBounties` 的 `pending_acceptance` 改名，检查仍 OK（exit 0）/ the first try renamed `pending_acceptance` in `listBounties` and the check still passed (exit 0)
- how found: `contract_check: OK` 而文件已改（`grep -c pending_acceptance_x` = 1）/ check said OK although the file had changed
- fix / choice: 原因是脚本按“含 pending_acceptance”找枚举；改 `rejected` 时能发现。没有改负责人的脚本，提了 CI-034 / root cause: enums are located by the member `pending_acceptance`; changing `rejected` is caught. Owner's script untouched; raised CI-034
- result: `FAIL: an OpenAPI bounty-status enum differs from SQL: ['rejected', 'rejected_x']` · `contract_check: FAILED (1)` exit 1
- follow-up: contract-issues CI-034
