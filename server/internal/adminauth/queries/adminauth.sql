-- Queries of module adminauth (agent A, CI-A-035): admin roles, the TOTP second factor, trusted devices.
-- Tables of migration 0022. users is module account's: this module never reads it (cmd/api adapts account data).

-- name: LockAdminCreate :exec
-- Serialises two `api admin-create` runs for one account (transaction-scoped advisory lock).
SELECT pg_advisory_xact_lock(hashtext('adminauth.create:' || @user_id::text));

-- name: RevokeAllDevices :execrows
-- GREATEST: a device enrolled by another process whose clock is ahead still satisfies ck_admin_devices_revoked.
UPDATE admin_devices SET revoked_at = GREATEST(@now::timestamptz, created_at)
 WHERE user_id = @user_id AND revoked_at IS NULL;

-- name: ListRoles :many
SELECT role FROM admin_roles WHERE user_id = @user_id ORDER BY role;

-- name: GrantRole :execrows
INSERT INTO admin_roles (user_id, role, granted_by) VALUES (@user_id, @role, sqlc.narg(granted_by))
ON CONFLICT (user_id, role) DO NOTHING;

-- name: PutSecondFactor :exec
-- A new secret; one left from an earlier admin period of the account is replaced (its codes die with it).
INSERT INTO admin_second_factors (user_id, secret_enc) VALUES (@user_id, @secret_enc)
ON CONFLICT (user_id) DO UPDATE SET secret_enc = EXCLUDED.secret_enc, last_used_step = 0,
  version = admin_second_factors.version + 1;

-- name: HasSecondFactor :one
SELECT EXISTS (SELECT 1 FROM admin_second_factors WHERE user_id = @user_id);

-- name: LockSecondFactor :one
SELECT secret_enc, last_used_step FROM admin_second_factors WHERE user_id = @user_id FOR UPDATE;

-- name: UseStep :execrows
UPDATE admin_second_factors SET last_used_step = @step, version = version + 1
 WHERE user_id = @user_id AND last_used_step < @step;

-- name: LiveDeviceByHash :one
SELECT id FROM admin_devices
 WHERE token_hash = @token_hash AND user_id = @user_id AND revoked_at IS NULL AND expires_at > @now;

-- name: DeviceIsLive :one
SELECT EXISTS (SELECT 1 FROM admin_devices
 WHERE id = @id AND user_id = @user_id AND revoked_at IS NULL AND expires_at > @now);

-- name: LiveDevices :many
SELECT id FROM admin_devices
 WHERE user_id = @user_id AND revoked_at IS NULL AND expires_at > @now
 ORDER BY created_at, id;

-- name: RevokeDevice :execrows
UPDATE admin_devices SET revoked_at = @now WHERE id = @id AND revoked_at IS NULL;

-- name: InsertDevice :exec
INSERT INTO admin_devices (id, user_id, token_hash, created_at, expires_at)
VALUES (@id, @user_id, @token_hash, @created_at, @expires_at);
