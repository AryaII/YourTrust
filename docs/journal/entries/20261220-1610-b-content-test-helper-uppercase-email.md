# 测试辅助函数生成大写邮箱，让两条“没有建号”断言恒真 / A test helper produced upper-case emails, so two "no account created" asserts were always true
- agent: b-content (a2) · feature: FR-AC-1 (E37, E38) · type: bug
- context: 集成测试用 ULID 后缀生成唯一邮箱，再用 `SELECT count(*) FROM users WHERE email = $1` 证明冲突时没有建号 / integration tests build unique emails from a ULID suffix and count `users` by email to prove a conflict created nothing
- problem: ULID 含大写字母，而服务端按规范把邮箱转小写存储；按原样查询永远是 0，所以“没有建号”断言无论代码对错都通过 / ULIDs contain upper-case letters and the server stores emails lower-case, so the count was always 0 and the "nothing created" asserts passed whatever the code did
- how found: 新写的 `TestFR_AC_1_E37_ConcurrentRegisterOneWinner_Integration` 断言“恰好 1 行”，结果是 0 / the new race test asserts "exactly one row" and got 0
- fix: 辅助函数直接生成小写邮箱。未选：在查询里 `lower()`（会让测试和存储规则脱钩）/ the helper now generates lower-case emails. Rejected: `lower()` in the test query (decouples the test from the storage rule)
- result: 12 个并发注册 1 × 201 + 11 × 409、恰好 1 行；E37/E38 的计数断言现在真正有效 / 12 racing registrations: 1 × 201 + 11 × 409, exactly one row; the E37/E38 count asserts now mean something
- lesson: 证明“没有发生”的断言要配一个证明“会发生”的正例 / an assert that proves "nothing happened" needs a positive twin that proves it can happen
