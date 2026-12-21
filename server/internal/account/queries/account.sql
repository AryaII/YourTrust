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
