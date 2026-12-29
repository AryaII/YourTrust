# 大厅连接池测试在我的命名空间里超时：测试库积累了 7 万多个悬赏 / The hall pool test times out in my namespace: the test database holds over 70 000 bounties
- agent: a-ledger
- feature: none (seen while testing FR-BT-8, FR-BT-9); test `TestFR_BT_1_SQLDirectoryHallPoolBound_Integration` (cmd/api)
- type: incident
- context: 中文：跑 `cmd/api` 全部集成测试。English: running all `cmd/api` integration tests.
- problem / decision: 中文：12 个并发的 `domain=health` 大厅请求在 2 个连接上超过 30 秒期限，返回 500；单独重跑两次都失败。English: 12 concurrent `domain=health` hall requests on 2 connections passed the 30 s deadline and got 500; failed twice when rerun alone.
- how found: 中文：`psql` 计数：`bounties` 73 657 行，其中 `health` 73 604 行，都是历次测试留下的。English: a `psql` count: 73 657 `bounties`, 73 604 of them `health`, all left by earlier test runs.
- fix / choice: 中文：不改测试也不改代码（这批没有碰大厅路径）；请负责人重建我的命名空间（`make ns-drop NS=a1`、`make ns-create`）。没有选"在测试里删别人的行"：共享库，删除会影响其他测试。English: no change to the test or the code (this batch does not touch the hall path); I ask the owner to recreate my namespace (`make ns-drop NS=a1`, `make ns-create`). Not chosen: deleting rows in the test, which would disturb other tests on the shared database.
- result: 中文：其余 `cmd/api`、`cmd/worker`、`internal/bounty` 测试通过。English: the rest of `cmd/api`, `cmd/worker` and `internal/bounty` pass.
- follow-up: 中文：PR 里请负责人重建命名空间；大厅的 domain 过滤在数据量大时值得量一次（§15）。English: the PR asks the owner to recreate the namespace; the hall's domain filter deserves a measurement at this size (§15).
