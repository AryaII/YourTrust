# 评审异议仲裁：按说法申请、按评审团加锁 / Review arbitration: requested by claim, locked by panel
- agent: a-ledger
- feature: FR-RV-8 (E63, E64; CI-A-027)
- type: trade-off, contract deviation
- context: 中文：接口按说法 id 申请，a2 的 `DissentFacts` 要评审团 id；B 没导出"最新已关闭评审团"和不加锁的评审团事实，`getArbitration` 的只读事务和抽签的排除名单却都要。English: the endpoint takes a claim id, a2's `DissentFacts` a panel id; B exports neither "the newest closed panel" nor lock-free panel facts, which the read-only `getArbitration` and the draw's exclusions need.
- problem / decision: 中文：要么在 arbitration 里读 B 的表（越界），要么等 a2。English: read B's tables inside arbitration (a boundary breach) or wait for a2.
- how found: 中文：写 R2 时对照 B 的接口发现；CI-B-020 (6) 的受理时间参数 B 也还没加。English: found while wiring R2 against B's interface; B's methods also lack CI-B-020 (6)'s acceptance time.
- fix / choice: 中文：组合根适配器先用只读 SQL 找评审团（不加锁），再调 B 的 `DissentFacts` 加锁并在锁内复查"是否最新"；我的接口已带 `acceptedAt`，适配器暂时丢掉。bounty 的抽签、陈述、投票、回避、扫描改为按 kind 分支，而不是复制一份。English: the composition-root adapter finds the panel with read-only SQL (no lock), then B's `DissentFacts` locks and re-checks "newest" under the lock; my interface carries `acceptedAt` and the adapter drops it for now. The bounty draw, statement, vote, recusal and scans branch on the kind instead of being copied.
- result: 中文：10 个 `TestFR_RV_8_*` 通过（race，跑两遍）；2 连接池 12 个并发申请只成功 1 个；变异检查：去掉评审员排除后两个测试失败；FR-AR 全部回归通过。English: 10 `TestFR_RV_8_*` pass (race, twice); 12 concurrent requests on a 2-connection pool: exactly one 201; mutation check: dropping the reviewer exclusion fails two tests; every FR-AR test still passes.
- follow-up: 中文：CI-A-027：a2 导出两个只读函数、给 C8/C9 加受理时间；`review.arbitration_status_changed` 是否带仲裁员 id。English: CI-A-027: a2 exports the two reads and adds the acceptance time to C8/C9; whether `review.arbitration_status_changed` carries arbitrator ids.
