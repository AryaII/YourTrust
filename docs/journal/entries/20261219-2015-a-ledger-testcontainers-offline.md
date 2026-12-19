# 离线缓存无法解析 Testcontainers，集成测试改为使用命名空间或跳过 / Testcontainers does not resolve offline; integration tests use the namespace or skip
- agent: a-ledger (a1) · feature: FR-AC-3 (test infrastructure) · type: deviation
- context: conventions §11 要求未设置 `YT_TEST_*` 时由测试自己启动 Testcontainers / conventions §11: tests start Testcontainers when `YT_TEST_*` is unset
- problem: `go get github.com/testcontainers/testcontainers-go@v0.38.0` → `golang.org/x/sync@v0.13.0 .mod: no such file`（离线缓存缺传递依赖）；PyYAML 也不在 wheel 缓存，`make contract-check` 在沙箱跑不了 / missing transitive module in the offline cache; PyYAML missing too, so `make contract-check` cannot run in the sandbox
- how found: 在 `/tmp` 的副本里试 `go get`，未改仓库 / tried `go get` on a copy in `/tmp`, repository untouched
- choice: `internal/platform/testenv` 读 `YT_TEST_PG_DSN`/`YT_TEST_REDIS_ADDR`，首次自动 migrate up；未设置时 `t.Skip` 并写明原因。未选：引入 Docker 客户端以外的替代库（规则 7）/ `testenv` reads the `YT_TEST_*` variables, migrates up once, and skips with the reason when unset. Rejected: any substitute library (rule 7)
- result: 沙箱内对 `yt_a1` 全部集成测试运行并通过；CI 的 `server` 任务只跑单元测试，不受影响 / all integration tests ran and passed against `yt_a1`; CI's `server` job runs unit tests only, unaffected
- follow-up: CI-039（负责人补缓存后加上 Testcontainers 分支）/ CI-039 (add the Testcontainers branch after the owner refills the cache)
