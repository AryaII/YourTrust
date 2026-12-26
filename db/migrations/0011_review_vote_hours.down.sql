-- 0011_review_vote_hours.down.sql
DELETE FROM config_params WHERE key = 'review.vote_hours';
