# 测试用 SQL 改发起人，破坏了全库账本不变量 / A test moved a bounty's poster by SQL and broke a whole-database ledger invariant
- agent: a-ledger
- feature: `listMyArbitrations` tests (FR-AC-7), PR #214 CI
- type: bug
- context: 中文：两个 FR-AC-7 集成测试为了让同一用户有多个案件，用 `UPDATE bounties SET poster_id` 把悬赏转给另一个用户。English: to give one user several cases, two FR-AC-7 integration tests handed a bounty to another user with `UPDATE bounties SET poster_id`.
- problem / decision: 中文：冻结的赏金和保证金（10+2）留在原发起人账上，新发起人的冻结余额不够覆盖。`internal/bounty` 的 `requireLedgerInvariants` 检查整个库，而且在 `cmd/api` 之后跑，所以 92 个子测试在 CI 里失败，自己的测试却是绿的。English: the frozen reward and hold (10+2) stayed on the old poster, so the new poster's frozen balance no longer covered the bounty. `internal/bounty`'s `requireLedgerInvariants` checks the whole database and runs after `cmd/api`, so 92 subtests failed in CI while my own tests stayed green.
- how found: 中文：CI server-integration 红；本地跑完整的 `go test -tags integration -p 1 ./...` 复现，再用临时诊断测试列出违规的发起人。English: CI server-integration was red; I reproduced it locally with the full `go test -tags integration -p 1 ./...`, then listed the offending posters with a temporary diagnostic test.
- fix / choice: 中文：新增 `inProgressBy/pendingAcceptanceBy/rejectedBy/acceptedBy(poster, …)`，用真实接口为指定发起人建悬赏；测试不再用 SQL 改发起人。本地命名空间里留下的 3 行已改回原发起人。English: added `inProgressBy/pendingAcceptanceBy/rejectedBy/acceptedBy(poster, …)`, which create the bounty for a given poster through the real endpoints; tests no longer move posters by SQL. The 3 leftover rows in my namespace were given back to their original posters.
- result: 中文：完整集成测试全部通过。English: the full integration suite passes.
- follow-up: 中文：只跑自己改动的测试不够；共享库上的测试要跑完整套件。English: running only the touched tests is not enough; tests on a shared database need the full suite.
