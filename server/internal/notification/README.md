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
| same | `bounty.status_changed`, by `reason` | `bounty.status_changed` | `taken` → poster; `precheck_passed`/`precheck_skipped` → poster (待验收); `accepted`/`auto_accepted` → taker; `rejected` → taker; `result_accepted`/`auto_result_accepted` → poster; `deadline_missed`, `arbitrated`, `mediated` → both | per reason | `bounty` |
| `notifier-claims` (`claim.events`) | `review.panel_opened` (C1, C5, C6) | `review.assigned` | each of `reviewer_ids` | 你被抽选为评审员 | `review` (the panel) |
| same | `claim.status_changed` → `provisional` / `final` with a verdict, `in_review` → `no_verdict` | `claim.status_changed` | the claim's creator | 你发起的说法有了初步结论 / 有了定论 / 评审未形成结论 | `claim` |
| `notification-writer` (`notify.events`) | `notification.requested` `type=moderation.result` | `moderation.result` | `user_id` | 举报已处理 / 你的内容已被删除 | `claim` (optional) |
| same | `notification.requested` `type=certification.result` | `certification.result` | `user_id` | 认证已通过 / 认证未通过 / 认证需要补充材料 | `certification` |

`notification.requested` carries facts, never text: `payload.payload` is `Requested` (`api.go`): for
`moderation.result` `role` (`reporter`/`author`), `outcome` (`removed`/`kept`), `target_type`
(`claim`/`evidence`/`comment`), optional `claim_id`; for `certification.result` `certification_id`, `cert_type`,
`outcome` (`approved`/`rejected`/`needs_more`). Their producers come with FR-MD and the certification review; nothing
emits them yet. A type or a fact without a template is dead-lettered.

**Not told yet (CI-B-028):** a bounty without a taker (`no_taker`, `reopened`, `ai_failed` from `open`): module bounty
exports the poster only with a taker (`bounty.ArbitrationPartiesOf`); the event is processed and writes nothing. The
assignment of a review-dissent arbitration (`review.arbitration_status_changed` is not among `notifier-claims`'s events
in `events/topics.yaml`). A replacement reviewer (CI-B-017 (4): no event is written for a replacement). `precheck_failed`: the taker is read when the message is consumed (the event has no `taker_id`), and after B8 and a
new B2 a delayed or replayed message would reach the next taker. `cancelled`, `published`, `submitted`,
`arbitration_requested`, `forced`: the actor is the only party, or the arbitration events say it.

## How it works

`Handler.Handle` (`consumer.go`) decides from the envelope alone whether the event makes notifications in its group
(`EventsOf`); an event it does not read is skipped without a `processed_events` row. Otherwise one transaction: the
group's `processed_events` row (0 rows = handled before: nothing more), the facts (`Facts`, implemented by
`cmd/internal/adapters.NotificationFacts` over `bounty.ArbitrationPartiesOf` and `claim.Directory.Heads`, read-only on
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
bounty, review and claim notes; no taker → processed, no row; unknown bounty or claim and bad payloads → Permanent,
nothing written; `notification.requested`; 12 deliveries of 3 events on a pool of 2 → each written once; the list and
mark-read API against the contract (paging, `unread_only`, another user's id ignored, read twice keeps `read_at`, 401,
400, banned 403). `cmd/api/notification_integration_test.go`: the production wiring end to end (real bounty and claim
rows through the adapters, `getMe.unread_notifications` 1 → 0). `cmd/worker`: the groups read only events
`events/topics.yaml` lists for them.
