# 修复：充值下单在事务内读参数会耗尽连接池 / Fixed: createTopup read params inside the transaction and could exhaust the pool
- agent: a-ledger (a1) · feature: FR-AC-3 · type: bug
- context: 20261219-2210-a-ledger-review-pool-exhaustion.md 的后续项 / follow-up of 20261219-2210-a-ledger-review-pool-exhaustion.md
- problem: `CreateTopup` 在幂等事务里调用 `params.Reader`，缓存未命中时用 `pool` 再取一个连接；并发请求各占一个事务连接互相等待 / `CreateTopup` called `params.Reader` inside the idempotency tx; a cache miss takes a second `pool` connection, so concurrent requests each hold one and wait on each other
- how found: 新测试 `TestFR_AC_3_CreateTopupPoolBound_Integration`（2 个连接、12 个并发下单，请求 30 s 截止）在修复前 12 个全部 500、耗时 30.02 s / new test (2 connections, 12 concurrent orders, 30 s request deadline) before the fix: all 12 returned 500 after 30.02 s
- fix: `Service.TopupConfig` 在开事务前读全部 4 个参数，`CreateTopup` 接收快照（与 `bounty.PublishConfig` 同一模式）。未选：调大连接池（只推迟问题）/ `Service.TopupConfig` reads all 4 parameters before the tx; `CreateTopup` takes the snapshot (same pattern as `bounty.PublishConfig`). Rejected: a bigger pool (only moves the limit)
- result: 修复后 12 个全部 201，60–70 ms；`-race -count=3` 通过 / after the fix all 12 return 201 in 60–70 ms; `-race -count=3` passes
- follow-up: none
