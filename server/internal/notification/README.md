# internal/notification — the notification centre (agent B, FR-AC-5)

In-site notifications: three Kafka consumer groups write rows into `notifications`; two operations read and mark
them; `UserMe.unread_notifications` is the red dot (CI-C-016 (4)(5)). No migration: `title`, `body` and `link` live
in `notifications.payload` and are served as the top-level fields of `Notification`.

## Operations

| operationId | Route | Notes |
|---|---|---|
| `listNotifications` | `GET /api/v1/notifications` | `Gates.Required()` (a banned user may read). The caller's rows, newest first (`created_at DESC, id DESC`); `unread_only` (`true`/`false`, else 400); `page` ≥ 1, `page_size` 1–50 (default 20), page × page_size ≤ 10 000; `total` counted; the page and the total on one read-only REPEATABLE READ transaction. A stored row → `Notification`: `title`, `body`, `link` taken out of the payload, every other key stays `payload`. 200 `NotificationPage` |
| `markNotificationsRead` | `POST /api/v1/notifications/read` | `Gates.Active()` (banned → 403 `ACCOUNT_BANNED`). No `Idempotency-Key` (`x-idempotent: false`): idempotent by its effect. `{"all": true}` marks every unread row of the caller; otherwise `ids` (1–100 ULIDs; none, a bad id or more than 100 → 400 naming the field). Only the caller's unread rows change: another user's id or an unknown one is ignored, a row already read keeps its first `read_at`. 200 `Ok` |

`UserMe.unread_notifications` (module account): `UnreadCount` (`api.go`) through `cmd/api`'s `accountUnread`, on the
pool; an error leaves the field out (logged), as `pending_arbitrations` does.

## Who is told what

The text is written here (`templates.go`), from the facts of the event, when the row is made: Chinese plain text,
body ≤ 200 characters, a quoted claim title cut to 40. Types are `<category>.<event>`.

| Group (topic) | Event | Type | Recipients | Title | Link |
|---|---|---|---|---|---|
| `notifier-bounties` (`bounty.events`) | `arbitration.status_changed` → `awaiting_statements` (A2 drew the panel) | `arbitration.assigned` | each of `arbitrator_ids` | 你被指派为仲裁员 | `arbitration` |
| same | same | `arbitration.statement_requested` (CI-B-028) | the poster and the taker | 你的案件请你陈述 | `arbitration` |
| same | `bounty.status_changed`, by `reason` | `bounty.status_changed` | `taken` → poster; `precheck_passed`/`precheck_skipped` → poster (待验收); `accepted`/`auto_accepted` → taker; `rejected` → taker; `result_accepted`/`auto_result_accepted` → poster; `deadline_missed`, `arbitrated`, `mediated` → both; `no_taker`, `reopened`, `ai_failed` → poster; `precheck_failed` → the event's `taker_id` (CI-B-028 (3)) | per reason | `bounty` |
| `notifier-claims` (`claim.events`) | `review.panel_opened` (C1, C5, C6) | `review.assigned` | each of `reviewer_ids` | 你被抽选为评审员 | `review` (the panel) |
| same | `claim.status_changed` → `provisional` / `final` with a verdict, `in_review` → `no_verdict` | `claim.status_changed` | the claim's creator | 你发起的说法有了初步结论 / 有了定论 / 评审未形成结论 | `claim` |
| same | `review.arbitration_status_changed` → `awaiting_statements` (R3 drew the panel; CI-B-028 (2)) | `arbitration.assigned` | each of `arbitrator_ids` | 你被指派为仲裁员 | `arbitration` |
| same | same | `arbitration.statement_requested` | the dissenter (the only party who states, R3a); found by `Facts.ReviewDissenter` | 你的案件请你陈述 | `arbitration` |
| `notification-writer` (`notify.events`) | `notification.requested` `type=review.assigned`, written by module review on the transaction of a deadline replacement (CI-B-028 (4)) | `review.assigned` | `user_id` (the replacement) | 你被抽选为评审员 | `review` (the panel) |
| same | `notification.requested` `type=moderation.result` | `moderation.result` | `user_id` | 举报已处理 / 你的内容已被删除 | `claim` (optional) |
| same | `notification.requested` `type=certification.result` | `certification.result` | `user_id` | 认证已通过 / 认证未通过 / 认证需要补充材料 | `certification` |

`notification.requested` carries facts, never text: `payload.payload` is `Requested` (`templates.go`): for
`review.assigned` `panel_id` and `claim_id` (both required; the writer reads the claim's title, an unknown claim is
dead-lettered; module review writes it through `api.go` `Request` and `ReviewAssignedFacts`); for
`moderation.result` `role` (`reporter`/`author`), `outcome` (`removed`/`kept`), `target_type`
(`claim`/`evidence`/`comment`), optional `claim_id`; for `certification.result` `certification_id`, `cert_type`,
`outcome` (`approved`/`rejected`/`needs_more`). The producers of those two come with the moderation module
(`docs/deferred.md` row 47) and the certification review; nothing emits them yet. A type or a fact without a template
is dead-lettered.

The dissenter of a review-dissent arbitration: `cmd/internal/adapters.NotificationFacts.ReviewDissenter` reads the
claim's closed panels with a dissenter (`review.Dissenters`) and module arbitration's `PanelArbitrations` for them, and
takes the panel whose case is the event's `arbitration_id` (not the newest panel: a delayed message still finds the
right one). Not found → the arbitrators are told, the dissenter is not.

**Which taker (CI-B-028 (3)).** The parties come from `bounty.PartiesOf` (any state, the taker "" when none). The
taker told is the event's `taker_id` (the taker when the event happened), never the one read at consume time when the
event names one: after B7 `precheck_failed` the bounty may pass B8 and a new B2 before a late or replayed message is
read. Without `taker_id` (null, or an event written before the field existed) `precheck_failed` tells nobody, and the
other reasons fall back to the current taker (they end in a state where the taker is fixed). `reopened` tells the
poster only (owner decision); the removed taker sees the bounty page. Not told by design: `cancelled`, `published`,
`submitted`, `arbitration_requested`, `forced`: the actor is the only party, the arbitration events say it, or an
administrator ended it.

## How it works

`Handler.Handle` (`consumer.go`) decides from the envelope alone whether the event makes notifications in its group
(`EventsOf`); an event it does not read is skipped without a `processed_events` row. Otherwise one transaction: the
group's `processed_events` row (0 rows = handled before: nothing more), the facts (`Facts`, implemented by
`cmd/internal/adapters.NotificationFacts` over `bounty.PartiesOf`, `claim.Directory.Heads`,
`review.Dissenters` and `arbitration.PanelArbitrations`, read-only on
that transaction, never a second pool connection) and the rows. So a redelivered message writes nothing twice; a
message that can never succeed (bad JSON or ids, an unknown bounty or claim, `awaiting_statements` without
`arbitrator_ids`, a type without a template) is `kafka.Permanent` and goes to `<topic>.dlq`; other errors are retried
(1 s, 5 s, 30 s) then dead-lettered (`kafka.Consumer`). `cmd/worker/notification_jobs.go` registers the three jobs.

Index (`idx_notifications_user_read (user_id, read_at)`, EXPLAIN ANALYZE on 100 087 rows, 400 users × 250, 20 %
unread): the unread count is a Bitmap Index Scan with `Index Cond: user_id = … AND read_at IS NULL` (50 rows, 0.08
ms; an index-only scan once the visibility map is set); a page of the list is a Bitmap Index Scan on `user_id` and a
top-N heapsort of that user's rows (250 rows, 0.3 ms), with `unread_only` the same on `read_at IS NULL` (0.09 ms).

## Tests

`templates_test.go`: every bounty reason (parties, ≤ 200 characters, title cut), arbitration and review notes, claim
notes, the two requested types and their refusals, the stored payload → `Notification`, `MarkReadRequest` parsing.
`notification_integration_test.go`: arbitration assignment (5 rows, replay writes nothing, other changes skipped);
bounty, review and claim notes; `TestFR_AC_5_BountyWithoutTaker_Integration` (CI-B-028 (3): poster told for
`no_taker`, `reopened`, `ai_failed`; `precheck_failed` to the event's `taker_id`, never the current taker, nobody
without it; replay once) and its production twin in `cmd/api` over real bounty rows; unknown bounty or claim and bad
payloads (a malformed `taker_id` included) → Permanent,
nothing written; `notification.requested`; 12 deliveries of 3 events on a pool of 2 → each written once; the list and
mark-read API against the contract (paging, `unread_only`, another user's id ignored, read twice keeps `read_at`, 401,
400, banned 403). `cmd/api/notification_integration_test.go`: the production wiring end to end (real bounty and claim
rows through the adapters, `getMe.unread_notifications` 1 → 0). `TestFR_AC_5_ReviewArbitrationAssigned_Integration`
and `cmd/api/notification_review_integration_test.go`: review-dissent arbitration (fakes; then R3's real envelope
through the adapters, a second dissent panel of the same claim not told). `TestFR_AC_5_ReplacementReviewer_Integration`
and the deadline tests of module review: one `notification.requested` per replacement, none when nothing is replaced,
written once by twelve scanners on a pool of 2. `cmd/worker`: the groups read only events
`events/topics.yaml` lists for them.
