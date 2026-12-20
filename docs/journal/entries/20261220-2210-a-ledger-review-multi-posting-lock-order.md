# 评审发现：一次转换有多笔过账时逐笔加锁会死锁，改为 PostAll 一次按升序锁完 / Review: locking posting by posting deadlocks when a transition has several postings; PostAll locks them all in one ascending pass
- agent: a-ledger (a1) · feature: FR-BT-2 (shared `Apply`, affects B10/B12/B17) · type: bug
- context: 干净上下文评审 FR-BT-2 的 diff / clean-context review of the FR-BT-2 diff
- problem: `P-SETTLE`（poster.frozen、taker.available）和 `P-RELEASE`（poster.available）分两次加锁；A、B 互为发起人/接单人同时验收两张悬赏 → 40P01。另外 `Apply` 出错时，已写的 UPDATE 和事件行留在调用方事务里 / two lock passes; two users who are each other's poster and taker accepting at once → 40P01. Also, on error `Apply` left its UPDATE and event row in the caller's transaction
- how found: 评审 S1、S2；新测试 `TestFR_BT_2_SettleRoleSwapNoDeadlock_Integration` 在旧代码上 3 次运行都报 `deadlock detected (SQLSTATE 40P01)` / review S1, S2; the new test hit 40P01 in all 3 runs on the old code
- fix: `ledger.Poster.PostAll` 先锁所有过账涉及账户的并集（升序）再逐笔写；`Apply` 包在 savepoint 里。未选：在 bounty 里自己预锁账户（会读 ledger 的表，违反模块边界）/ `PostAll` locks the union of accounts first, then writes; `Apply` runs in a savepoint. Rejected: pre-locking in bounty (it would read ledger's tables, breaking the module boundary)
- result: 角色互换测试 20 轮 × 5 次全部通过；注入过账失败后照常提交，悬赏、事件、outbox、余额都不变 / role-swap test 20 rounds × 5 runs green; with an injected posting failure and a commit, bounty, events, outbox and balances are unchanged
- follow-up: none
