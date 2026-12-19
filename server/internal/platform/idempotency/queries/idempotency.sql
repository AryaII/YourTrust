-- name: ClaimKey :one
-- Inserts the key inside the caller's transaction. A concurrent insert of the same (user, key) waits for the first
-- transaction; when that one commits, this returns no row (pgx.ErrNoRows) and the caller replays the stored response.
INSERT INTO idempotency_keys (id, user_id, key, request_hash, state, expires_at)
VALUES ($1, $2, $3, $4, 'in_progress', $5)
ON CONFLICT ((COALESCE(user_id, '')), key) DO NOTHING
RETURNING id;

-- name: GetKey :one
SELECT id, request_hash, state, response_status, response_body
FROM idempotency_keys
WHERE COALESCE(user_id, '') = @user_scope::bpchar AND key = @key;   -- same expression and type as uq_idempotency_keys

-- name: CompleteKey :exec
UPDATE idempotency_keys SET state = 'done', response_status = $2, response_body = $3 WHERE id = $1;
