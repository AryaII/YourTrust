# perf-queries 移出发布的程序 / perf-queries moved out of the shipped binaries
- agent: d-ai
- feature: NFR-PERF (CI-O-006, `make perf-queries`), PR #232
- type: owner decision / bug
- context: 中文：`TestNfrSec_SQLIsParameterised`（B 的 NFR-SEC）要求 `cmd/` 和 `internal/` 里传给 Exec/Query 的 SQL 都是常量；`perf-queries` 的本职就是执行脚本里的 SQL，像 psql 一样。English: `TestNfrSec_SQLIsParameterised` (B's NFR-SEC) requires constant SQL in every Exec/Query under `cmd/` and `internal/`; running a script's SQL, like psql, is exactly what `perf-queries` is for.
- problem / decision: 中文：PR 的 CI 两个 job 红了，四处调用；本地我只跑了 `./cmd/worker` 的测试，这个测试在 `./cmd/api`。绕开检查（方法值、豁免）就是削弱安全规则，所以问了负责人。English: two CI jobs of the PR went red at four call sites. Locally I had run only the `./cmd/worker` tests, and this test lives in `./cmd/api`. Getting around the check (a method value, an exemption) would weaken a security rule, so I asked the owner.
- fix / choice: 中文：负责人决定：移到同一模块的独立程序 `server/tools/perfqueries/`（`go run`，不进镜像），共用的无 SQL 辅助代码放 `server/tools/perfkit/`；不改测试，不要豁免。English: the owner decided to move it to a program of its own in the same module, `server/tools/perfqueries/` (`go run`, never in an image), with the shared SQL-free helpers in `server/tools/perfkit/`; no test change, no exemption.
- result: 中文：`TestNfrSec_SQLIsParameterised` 通过；22 个 `TestNfrPerf_*` 通过；`make perf-queries` 实跑一次，结果和以前一样。English: `TestNfrSec_SQLIsParameterised` passes; 22 `TestNfrPerf_*` tests pass; a real `make perf-queries` run gives the same results as before.
- lesson: 中文：推送前跑整个 `go test ./...`，不只是自己的包：仓库级的检查住在别人的包里。English: run the whole `go test ./...` before a push, not just your own packages: repository-wide checks live in other people's packages.
- follow-up: 中文：CI-D-017 (7)：B 让测试注释写清真正的范围。English: CI-D-017 (7): B makes the test's comment state its real scope.
