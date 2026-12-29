-- Service ratings (FR-BT-8, CI-O-008): the poster and the taker of a completed bounty rate each other once each.

-- name: InsertServiceRating :execrows
-- One rating per (bounty, author): a second one (another Idempotency-Key, or a racing request) inserts nothing, and the
-- caller answers 409 ILLEGAL_STATE_TRANSITION. A rating is never updated or deleted.
INSERT INTO service_ratings (id, bounty_id, from_user, to_user, stars, comment, created_at, updated_at)
VALUES (@id, @bounty_id, @from_user, @to_user, @stars, sqlc.narg(comment), @now::timestamptz, @now::timestamptz)
ON CONFLICT (bounty_id, from_user) DO NOTHING;

-- name: ListBountyRatings :many
-- At most two rows: the poster's and the taker's.
SELECT from_user, to_user, stars, comment, created_at FROM service_ratings WHERE bounty_id = @bounty_id
ORDER BY created_at, id;

-- name: BountyCompletedAt :many
-- The time the bounty became completed (its bounty_events row with to_status completed; terminal, so at most one).
-- The rating window starts there (no column on bounties: one fact in one place, migration 0019).
SELECT created_at FROM bounty_events WHERE bounty_id = @bounty_id AND to_status = 'completed' LIMIT 1;

-- name: ServiceRatingTotals :one
-- The ratings user_id received that user_id may see (PublicProfile.service_rating): those whose bounty's rating
-- window is closed (completed at or before closed_before = now - window), and those the user answered with a rating of
-- their own on the same bounty. A hidden rating is not counted, so the average does not give it away.
SELECT count(*)::bigint AS n, COALESCE(sum(r.stars), 0)::bigint AS stars
FROM service_ratings r
JOIN bounty_events e ON e.bounty_id = r.bounty_id AND e.to_status = 'completed'
WHERE r.to_user = @user_id
  AND (e.created_at <= @closed_before::timestamptz
       OR EXISTS (SELECT 1 FROM service_ratings x WHERE x.bounty_id = r.bounty_id AND x.from_user = r.to_user));
