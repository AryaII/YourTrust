# moderation — reports, tickets, appeals (agent B)

Tickets (工单, `docs/state-machines.md` §4) as their users see them. The admin side (`adminListTickets` to
`adminResolveTicket`, FR-AD-1, FR-AD-2) comes after a1's admin sign-in; it is not here yet.

| operation | route | gate | feature |
|---|---|---|---|
| `createReport` | `POST /api/v1/reports` (Idempotency-Key) | `Active` (banned → 403 `ACCOUNT_BANNED`) | FR-MD-1, E16 |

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

## Tests

`make test-fr FR=FR-MD-1`. Module tests use a fake `Targets` that reads on the handler's transaction; the production
wiring of the five target types is `cmd/api/moderation_integration_test.go`. Concurrency: 12 reporters of one target
on a pool of 2 connections → one ticket, 12 reports, 11 merged.
