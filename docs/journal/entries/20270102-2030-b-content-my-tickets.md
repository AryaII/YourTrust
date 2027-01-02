# 我的工单：合并进别人工单的举报也列出，摘要只用自己的类别 / My tickets: a report merged into someone else's ticket is listed too, and the summary uses only the caller's own category (FR-MD-3)
- agent: b-content
- feature: FR-MD-3 (FR-MD-6 not flipped); CI-B-037 (3), (5), (7)
- type: design trade-off; contract gap
- context: 中文：合并后的举报工单的 `creator_id` 是第一个举报人，后来的举报人只在 `reports` 里。/ English: a merged report ticket's `creator_id` is the first reporter; later reporters are only in `reports`.
- problem / decision: 中文：列表条件是 `creator_id = 我` 或 `id IN (我的 reports.ticket_id)`，所以每个举报人都能看到进度。`summary` 必填却没定义：取调用者自己那条举报的类别，不显示别人的类别或说明；被举报人看不到这张工单。/ English: the list is `creator_id = me` or `id IN (my reports' ticket_id)`, so every reporter follows the progress. `summary` is required but undefined: it takes the caller's own report's category and never shows another reporter's category or detail; the reported user does not see the ticket.
- result: 中文：3 个 `TestFR_MD_3` 通过；`tickets.creator_id` 没有索引，这条路由不在压测里，已写进 CI-B-037 (7)。/ English: 3 `TestFR_MD_3` tests pass; `tickets.creator_id` has no index and the route is not in the load test, noted in CI-B-037 (7).
- follow-up: 中文：FR-MD-3 验收里的「时间」现在是提交时间和截止时间，要不要到达当前节点的时间等负责人定（CI-B-037 (5)）。/ English: the "time" of FR-MD-3's acceptance is now the submit time and the due time; whether the time the stage was reached is wanted is the owner's call (CI-B-037 (5)).
