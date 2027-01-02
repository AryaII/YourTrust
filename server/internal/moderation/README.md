# moderation — reports, tickets, appeals (agent B)

Tickets (工单, `docs/state-machines.md` §4) as their users see them. The admin side (`adminListTickets` to
`adminResolveTicket`, FR-AD-1, FR-AD-2) comes after a1's admin sign-in; it is not here yet.

| operation | route | gate | feature |
|---|---|---|---|
| `createReport` | `POST /api/v1/reports` (Idempotency-Key) | `Active` (banned → 403 `ACCOUNT_BANNED`) | FR-MD-1, E16 |
| `listMyTickets` | `GET /api/v1/tickets/mine` | `Required` (a banned user may read) | FR-MD-3, FR-MD-6 |

`contactModerators` (FR-MD-6) is not built: the contract has no column for its subject and body (CI-B-037 (1)).

## createReport (FR-MD-1)

- Targets: `claim`, `comment`, `evidence`, `bounty`, `user`. Who a target is about (`tickets.subject_user_id`) comes
  from `Targets`, which cmd/api implements with `claim.Directory.ReportSubject`, `bounty.PartiesOf` and
  `account.Directory.Nicknames` (`cmd/api/moderation_targets.go`), on the request's transaction. This module reads no
  other module's table.
- An unknown target, or one the reporter cannot see (a folded claim of someone else and what hangs off it), is 400
  `VALIDATION_FAILED` on `target_id`: the operation declares no 404 (as `addFavourite`, CI-B-023 (1)).
- The first report of a target opens a `report` ticket: `pending`, stage `submitted`, `due_at` = now +
  `ticket.sla_hours.report` (read before the transaction). A later report of the same target while that ticket is open
  joins it (E16): `uq_tickets_open_report_target` decides the race (`INSERT … ON CONFLICT DO NOTHING`, then the open
  ticket `FOR NO KEY UPDATE`), the new `reports` row points at the first report (`merged_into`), and the log gets
  `report_merged`. A reporter who already has a report on the open ticket gets the ticket back and nothing is written
  (CI-B-037 (4)). A ticket that is `done` is not joined: the next report opens a new one.
- Anonymity: the ticket log's `actor_id` is NULL for reports, so who reported is read only through
  `adminViewReporter` (audited). The reported user never sees the ticket. `detail` is not logged.
- No AI pre-screen yet (FR-MD-2, a3): no `ai.screen_requested` is written and the ticket stays at `submitted`
  (CI-B-037 (8)).

## listMyTickets (FR-MD-3, FR-MD-6)

- 我的工单: the tickets the caller created plus the report tickets their reports joined, newest first, with `stage`,
  `status`, `created_at`, `due_at` and `result` (the action of `tickets.resolution` once resolved). Page and total on
  one read-only REPEATABLE READ transaction; `Cache-Control: private, no-store`.
- `summary`: a report shows 「举报<对象>：<类别>」 with the caller's own category, never another reporter's; other kinds
  show the kind's name (CI-B-037 (3)). The reported user does not see reports about them.
- `can_appeal` is always false for now: nothing resolves a ticket before the admin side (FR-MD-5).
- `tickets.creator_id` has no index (CI-B-037 (7)); the route is not in the load test.

## Tests

`make test-fr FR=FR-MD-1`, `FR=FR-MD-3`, `FR=FR-MD-6`. Module tests use a fake `Targets` that reads on the handler's transaction; the production
wiring of the five target types is `cmd/api/moderation_integration_test.go`. Concurrency: 12 reporters of one target
on a pool of 2 connections → one ticket, 12 reports, 11 merged.
