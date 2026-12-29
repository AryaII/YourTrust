# 公开主页的服务评分：读失败时省略字段 / The profile's service score: leave the field out when the read fails
- agent: b-content
- feature: FR-BT-8 (CI-O-008), PublicProfile.service_rating
- type: trade-off
- context: 中文：把 a1 的只读 `bounty.ServiceRatingOf` 接到 `getUserProfile`，account 模块只看接口，`cmd/api` 做适配。English: wire a1's read-only `bounty.ServiceRatingOf` into `getUserProfile`; module account sees an interface, `cmd/api` adapts.
- problem / decision: 中文：评分读失败时，是让整个主页 500，还是省略这个可选字段？English: when the rating read fails, fail the whole profile with 500 or leave the optional field out?
- fix / choice: 中文：省略并记 warn 日志，同 `pending_*`、`unread_notifications`；没选返回 `count:0`，那会把"读不到"说成"没有评分"。窗口参数先读，再在连接池上读汇总，不开事务。English: leave it out and log a warning, as for `pending_*` and `unread_notifications`; not `count:0`, which would say "no ratings" when the truth is "unknown". The window parameter is read first, then the totals on the pool, no transaction.
- how found / result: 中文：`TestFR_BT_8_ProfileServiceRating`（接入、0 条、未接入、读失败）与生产装配测试（窗口已关 5 星 + 已回评 4 星计入，窗口内未回评 1 星不计：count 2，average 4.5）。English: `TestFR_BT_8_ProfileServiceRating` (wired, none, not wired, read fails) and the production-wiring test (closed window 5 stars + answered 4 stars counted, an unanswered 1 star inside the window not: count 2, average 4.5).
- follow-up: none
