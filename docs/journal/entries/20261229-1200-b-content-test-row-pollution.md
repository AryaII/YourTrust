# 测试种的 in_progress 悬赏没有冻结积分，被别的测试的到期扫描拿去执行 / A seeded in_progress bounty without frozen points was picked up by another test's expiry scan
- agent: b-content (a2) · feature: FR-AC-5 (CI-B-028 (3)) · type: bug found and fixed
- symptom / 现象: `TestNfrCons_MixedLoadReconciles_Integration`（a1 的）失败：`expire bounty …: insufficient funds on ….frozen: balance 0, required 100`，4 个悬赏都是我新测试用 SQL 直接插入的。/ a1's test failed with "insufficient funds" on 4 bounties, all inserted by my new test with raw SQL.
- cause / 原因: 共享数据库里，到期扫描处理所有到期的 `in_progress` 悬赏；我插入的行状态是 `in_progress`，却没有账本冻结。/ On the shared database the expiry scan handles every due `in_progress` bounty; my row was `in_progress` with no frozen ledger entry.
- fix / 修复: 测试改用终态（`completed`/`released`），因为 `bounty.PartiesOf` 读任何状态；我命名空间里留下的 4 行改为终态。/ The test now inserts a terminal state (PartiesOf reads any state); the 4 leftover rows in my namespace were moved to a terminal state.
- lesson / 教训: 绕过状态机直接插入的行，只能是终态，否则会被扫描当成真实数据。/ A row inserted past the state machine must be terminal, or a scan treats it as real.
