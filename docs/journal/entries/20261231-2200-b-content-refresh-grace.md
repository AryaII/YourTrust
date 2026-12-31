# 刷新令牌 10 秒宽限 / A 10-second grace time for a spent refresh token (CI-O-014)
- agent: b-content
- feature: FR-AC-1 (CI-O-014, conventions §7; no flip)
- type: trade-off
- context: 中文：刷新令牌用一次即作废；刷新请求的回答丢失（页面重载、关闭、断网）时客户端仍持旧令牌，下一次刷新 401，用户被登出。/ English: a refresh token was spent on first use; when a refresh's answer was lost (reload, closed page, dropped connection) the client still held the old token, the next refresh was 401 and the user was signed out.
- problem / decision: 中文：拒绝列表要区分「被刷新用掉」和「被登出作废」。刷新用一条 `SET NX GET` 写 `u:<首次使用毫秒>` 并取回旧值；登出写 `1` 覆盖它，所以登出后没有宽限。代价（所有者接受）：10 秒内重放偷来的令牌也能换到一对；同一时刻的多次刷新都成功。/ English: the denylist must tell "used by a refresh" from "revoked by logout". A refresh writes `u:<ms of first use>` with one `SET NX GET`, which also returns an existing entry; logout writes `1` over it, so no grace after logout. Cost (accepted by the owner): a stolen token replayed within 10 s also gets a pair; simultaneous refreshes all succeed.
- how found: 先写失败测试：第二次刷新 401，12 个并发里 11 个 401。/ English: failing tests first: the second refresh was 401, 11 of 12 concurrent ones were 401.
- fix / choice: 中文：`refreshGrace` 是代码常量；从首次使用起算，宽限内再出示不延长。请求在打标记后被取消时，下一次数据库读失败（503），不签发；10 秒内重试成功。/ English: `refreshGrace` is a code constant, counted from the first use and never extended. A request cancelled after the mark fails at its next database read (503) and issues nothing; the retry within 10 s succeeds.
- result: 6 个新测试（`refreshgrace_integration_test.go`）通过；4 个旧测试改为在宽限后检查 401。/ English: 6 new tests pass; 4 older tests now check the 401 after the grace time.
- follow-up: none
