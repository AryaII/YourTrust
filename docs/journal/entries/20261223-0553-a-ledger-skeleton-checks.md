# 不用 Docker 检查开发骨架；迁移往返测试差点删到共享 schema / Checking the skeleton without Docker; the migration round trip nearly dropped from the shared schema
- agent: a-ledger
- feature: NFR-SKEL
- type: bug
- context（中）：沙箱里不能跑 Docker，所以 `TestNfrSkel_*` 读 compose、Dockerfile、`.env.example`、Makefile、迁移文件互相核对；迁移在一次性 schema 里真跑 up→down→up。/ (EN) No Docker in the sandbox, so `TestNfrSkel_*` cross-check compose, Dockerfiles, `.env.example`, Makefile and migrations; the migrations really run up→down→up in a throwaway schema.
- bug 1（中）：`.env.example` 有 `YT_AI_CONSUMER_ENABLED`，compose 从不传给 ai-service，在 `.env` 里设了也没用。由 `TestNfrSkel_EnvExampleCoversCompose` 发现，compose 补上（默认 true，与 config.py 一致）。/ (EN) `.env.example` offers `YT_AI_CONSUMER_ENABLED`, but compose never passed it to ai-service, so setting it in `.env` did nothing. Found by `TestNfrSkel_EnvExampleCoversCompose`; compose now passes it (default true, as config.py).
- bug 2（中）：往返测试第一版 search_path 是 `schema, public`。0004 的 down 先删列（序列随列删掉），再 `DROP SEQUENCE IF EXISTS`，名字就落到 public 的序列上，只因有依赖才报错。改为：down 只用一次性 schema，up 才带 public（pg_trgm 在那里），最后断言 public 对象数不变。/ (EN) The first round trip used search_path `schema, public`. 0004's down drops the column (the owned sequence goes with it), then `DROP SEQUENCE IF EXISTS` resolved to public's sequence and failed only because of a dependency. Now downs see the throwaway schema only, ups also public (pg_trgm), and the test asserts public's object count is unchanged.
- how found（中）：`ERROR: cannot drop sequence outbox_events_seq_seq because other objects depend on it (2BP01)`，`down outbox_seq`。/ (EN) Same error line.
- result（中）：11 个测试通过；9 个故意改坏（健康检查端口、缺 DROP、缺依赖、job 变常驻、`.env.example` 缺变量等）全部被抓到。/ (EN) 11 tests pass; 9 deliberate breakages (health port, missing DROP, missing dependency, job made long-running, missing `.env.example` variable, …) were all caught.
- follow-up: CI-A-010（过期的 `infra/ci` CI 副本 / stale CI copy in `infra/ci`）
