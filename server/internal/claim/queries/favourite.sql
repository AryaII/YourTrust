-- Favourites (FR-CL-7). Module claim owns the table favourites (db/schema-overview.md); a bounty target is checked
-- through module bounty's exported function, never by reading bounties here.

-- name: FavouriteClaimTarget :one
-- The claim a favourite would point at: its status and creator, for the same visibility rule as getClaim (a folded
-- claim is visible to its creator only). FOR SHARE: a fold cannot commit between the check and the insert.
SELECT status, creator_id FROM claims WHERE id = @id FOR SHARE;

-- name: InsertFavourite :one
-- One row per (user, target): a second save inserts nothing (uq_favourites), and the caller reads the first row.
INSERT INTO favourites (id, user_id, target_type, target_id, created_at, updated_at)
VALUES (@id, @user_id, @target_type, @target_id, @now, @now)
ON CONFLICT ON CONSTRAINT uq_favourites DO NOTHING
RETURNING id, target_type, target_id, created_at;

-- name: GetFavouriteByTarget :one
SELECT id, target_type, target_id, created_at FROM favourites
WHERE user_id = @user_id AND target_type = @target_type AND target_id = @target_id;

-- name: DeleteFavourite :execrows
-- Only the caller's own row: another user's id deletes nothing and answers 404 like an unknown id.
DELETE FROM favourites WHERE id = @id AND user_id = @user_id;

-- name: ListFavourites :many
-- Newest first; ties broken by id so paging is stable.
SELECT id, target_type, target_id, created_at FROM favourites
WHERE user_id = @user_id
ORDER BY created_at DESC, id DESC
LIMIT @lim OFFSET @off;

-- name: CountFavourites :one
SELECT count(*) FROM favourites WHERE user_id = @user_id;

-- name: MyFavouriteID :one
-- getClaim's my_favourite_id: the caller's favourite of one target, or no row.
SELECT id FROM favourites WHERE user_id = @user_id AND target_type = @target_type AND target_id = @target_id;
-- name: FavouriteClaimTitles :many
-- The titles for listFavourites (CI-B-023 (4)): one read for the claims of a page (claim targets and the claims of
-- bounty targets). A folded claim is returned with its status and creator, so the caller shows its title to its creator
-- only, as getClaim shows the claim.
SELECT id, title, status, creator_id FROM claims WHERE id = ANY(@ids::bpchar[]);
