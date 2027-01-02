-- Report targets (FR-MD-1): module moderation asks, through claim.Directory.ReportSubject, who a report on a claim,
-- a comment or an evidence item is about and whether the reporter can see it. Read-only, no lock.

-- name: ReportCommentTarget :one
-- The author of a comment and the claim it hangs off (status and creator, for getClaim's visibility rule).
SELECT c.user_id AS author_id, cl.status AS claim_status, cl.creator_id AS claim_creator_id
FROM comments c JOIN claims cl ON cl.id = c.claim_id
WHERE c.id = @id;

-- name: ReportEvidenceTarget :one
-- The author of an evidence item and the claim it hangs off (status and creator, for getClaim's visibility rule).
SELECT e.author_id, cl.status AS claim_status, cl.creator_id AS claim_creator_id
FROM evidences e JOIN claims cl ON cl.id = e.claim_id
WHERE e.id = @id;
