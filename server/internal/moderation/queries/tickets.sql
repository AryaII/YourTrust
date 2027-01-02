-- Tickets seen by their users (docs/state-machines.md §4): createReport (FR-MD-1), listMyTickets (FR-MD-3, FR-MD-6).

-- name: InsertReportTicket :one
-- A new report ticket for a target, unless an open one exists (uq_tickets_open_report_target, E16): then nothing is
-- inserted, no row comes back, and the caller merges into the open ticket. ON CONFLICT waits for a concurrent insert
-- of the same target to commit, so the caller's next statement sees that ticket.
INSERT INTO tickets (id, kind, target_type, target_id, subject_user_id, creator_id, status, stage, due_at, created_at, updated_at)
VALUES (@id, 'report', @target_type, @target_id, @subject_user_id, @creator_id, 'pending', 'submitted', @due_at, @now, @now)
ON CONFLICT (target_type, target_id) WHERE kind = 'report' AND status <> 'done' DO NOTHING
RETURNING id, kind, stage, status, resolution, due_at, created_at;

-- name: LockOpenReportTicket :one
-- The open report ticket of a target, locked until the commit so two reports of the same reporter cannot both be
-- added (FOR NO KEY UPDATE does not block the reports foreign key, which takes FOR KEY SHARE).
SELECT id, kind, stage, status, resolution, due_at, created_at
FROM tickets
WHERE kind = 'report' AND target_type = @target_type AND target_id = @target_id AND status <> 'done'
FOR NO KEY UPDATE;

-- name: FirstReportOfTicket :one
-- The report that opened a ticket: later reports of the same target point at it (reports.merged_into).
SELECT id FROM reports WHERE ticket_id = @ticket_id AND merged_into IS NULL ORDER BY created_at, id LIMIT 1;

-- name: ReporterOnTicket :one
-- The category of the reporter's first report on this ticket; no row when they have none.
SELECT category FROM reports WHERE ticket_id = @ticket_id AND reporter_id = @reporter_id ORDER BY created_at, id LIMIT 1;

-- name: InsertReport :exec
INSERT INTO reports (id, target_type, target_id, reporter_id, category, detail, ticket_id, merged_into, created_at, updated_at)
VALUES (@id, @target_type, @target_id, @reporter_id, @category, sqlc.narg(detail), @ticket_id, sqlc.narg(merged_into), @now, @now);

-- name: InsertTicketLog :exec
-- ticket_logs is append-only. actor_id stays NULL for a report, so the log does not name the reporter (PRD FR-MD-1).
-- The reporters are in reports.reporter_id and, for the first one, tickets.creator_id: an admin read of either must
-- go through adminViewReporter, which writes an audit row (CI-B-037 (10)).
INSERT INTO ticket_logs (id, ticket_id, actor_id, action, from_status, to_status, basis, created_at)
VALUES (@id, @ticket_id, sqlc.narg(actor_id), @action, sqlc.narg(from_status), sqlc.narg(to_status), sqlc.narg(basis), @now);

-- name: ListMyTickets :many
-- listMyTickets: the tickets the caller created plus the report tickets their reports were merged into, newest first.
-- my_category is the category of the caller's own first report on the ticket (the summary never shows another
-- reporter's report).
SELECT t.id, t.kind, t.stage, t.status, t.target_type, t.resolution, t.due_at, t.created_at,
       COALESCE((SELECT r.category FROM reports r WHERE r.ticket_id = t.id AND r.reporter_id = @user_id
        ORDER BY r.created_at, r.id LIMIT 1), '')::text AS my_category
FROM tickets t
WHERE t.creator_id = @user_id
   OR t.id IN (SELECT r.ticket_id FROM reports r WHERE r.reporter_id = @user_id)
ORDER BY t.created_at DESC, t.id DESC
LIMIT @lim OFFSET @off;

-- name: CountMyTickets :one
SELECT count(*) FROM tickets t
WHERE t.creator_id = @user_id
   OR t.id IN (SELECT r.ticket_id FROM reports r WHERE r.reporter_id = @user_id);
