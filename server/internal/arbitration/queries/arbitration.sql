-- Queries of module arbitration (agent A). Tables: arbitrations, arbitration_members, arbitration_rounds,
-- arbitration_statements (db/schema-overview.md). Every write runs on the caller's transaction.

-- name: InsertBountyArbitration :one
-- A1 for kind=bounty, created by B13 in the same transaction (docs/state-machines.md §1, §2). The unique key on
-- bounty_id is the last guard of "once per bounty" (E6).
INSERT INTO arbitrations (id, kind, bounty_id, requested_by, status, compensation_hold, created_at, updated_at)
VALUES (@id, 'bounty', @bounty_id::char(26), @requested_by::char(26),'accepted', @compensation_hold, @now, @now)
RETURNING *;

-- name: ArbitrationIDForBounty :one
SELECT id FROM arbitrations WHERE bounty_id = @bounty_id::char(26);

-- name: GetArbitration :one
SELECT * FROM arbitrations WHERE id = @id;

-- name: ListArbitrationMembers :many
SELECT * FROM arbitration_members WHERE arbitration_id = @arbitration_id ORDER BY created_at, id;

-- name: ListArbitrationRounds :many
SELECT * FROM arbitration_rounds WHERE arbitration_id = @arbitration_id ORDER BY n;

-- name: ListArbitrationStatements :many
SELECT * FROM arbitration_statements WHERE arbitration_id = @arbitration_id ORDER BY created_at, id;
