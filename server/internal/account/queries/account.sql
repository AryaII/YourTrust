-- name: CreateUser :one
INSERT INTO users (id, nickname, email, phone, password_hash, kind)
VALUES (@id, @nickname, sqlc.narg(email), sqlc.narg(phone), @password_hash, 'human')
RETURNING created_at;

-- name: GetUserByEmail :one
SELECT * FROM users WHERE email = @email;

-- name: GetUserByPhone :one
SELECT * FROM users WHERE phone = @phone;

-- name: GetUserByID :one
SELECT * FROM users WHERE id = @id;

-- name: ListReputation :many
SELECT domain::text AS domain, score FROM user_domain_reputation WHERE user_id = @user_id ORDER BY domain;

-- name: ListApprovedCertifications :many
SELECT type, COALESCE(domain::text, '')::text AS domain FROM certifications -- '' = no domain (real_name, media)
WHERE user_id = @user_id AND status = 'approved' ORDER BY created_at, id;

-- name: GetNicknames :many
-- Directory.Nicknames: public nicknames of a page of authors in one read (listComments). bpchar[] matches the
-- char(26) primary key, so the index is used (text[] would cast the column).
SELECT id, nickname FROM users WHERE id = ANY(@ids::bpchar[]);

-- name: LockUserRoles :one
-- switchReviewer and switchArbitrator (FR-AC-6): the row is locked so two switches of one user apply one after the
-- other and the eligibility read below sees the switches they decide on.
SELECT kind, is_reviewer, is_arbitrator FROM users WHERE id = @id FOR UPDATE;

-- name: BestReputation :one
-- The caller's highest domain score (ties: the first domain by name), for the eligibility of a switch; no row when the
-- user has no reputation row yet (score 0 everywhere).
SELECT domain::text AS domain, score FROM user_domain_reputation WHERE user_id = @user_id
ORDER BY score DESC, domain LIMIT 1;

-- name: SetUserRoles :exec
-- ck_users_arbitrator_is_reviewer and ck_users_ai_roles stay the last guard.
UPDATE users SET is_reviewer = @is_reviewer, is_arbitrator = @is_arbitrator, version = version + 1, updated_at = @now
WHERE id = @id;

-- name: ListMyCertifications :many
-- listMyCertifications (FR-AC-2, CI-C-016 (6)): the caller's requests in every status, newest first. The user_id
-- prefix of idx_certifications_user finds them; the sort covers one user's few rows.
SELECT id, type, COALESCE(domain::text, '')::text AS domain, status, created_at FROM certifications
WHERE user_id = @user_id ORDER BY created_at DESC, id DESC LIMIT @lim OFFSET @off;

-- name: CountMyCertifications :one
SELECT count(*) FROM certifications WHERE user_id = @user_id;
