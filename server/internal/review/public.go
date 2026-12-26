package review

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/review/reviewdb"
)

// ClaimReviews returns the closed review panels of claimID for viewerID ("" = guest), newest round first (FR-RV-2,
// listClaimReviews, CI-B-017 (2)). Only closed panels are read: the votes of an open panel are never returned, to
// anyone, so the reviewers of a panel vote independently. Each panel lists its cast votes with the reviewer's public
// reference, decision, signed reason and vote time; a reviewer who was replaced without voting (recused) is not
// listed. result is the panel's own outcome by Decide (C2 → supported or refuted; C3 → null), so a later state of the
// claim (C4 final, C9 flip by arbitration) does not rewrite what the panel decided. closed_at is the time of the vote
// that closed the panel (the newest voted_at; the panel closes inside that vote's transaction, app clock), not
// review_panels.updated_at, which the touch trigger sets from the database clock on any later update.
//
// A claim viewerID may not see by the rule of getClaim (unknown, or folded and not the creator's) is errNotFound.
// Everything is read in one read-only REPEATABLE READ transaction on one connection (no second pool connection).
func (s *Service) ClaimReviews(ctx context.Context, claimID, viewerID string) (oapi.ClaimReviews, error) {
	out := oapi.ClaimReviews{Items: []oapi.ClaimReviewPanel{}}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return out, fmt.Errorf("begin read: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	ok, err := claim.Viewable(ctx, tx, claimID, viewerID)
	if err != nil {
		return out, err
	}
	if !ok {
		return out, errNotFound
	}
	rows, err := reviewdb.New(tx).ClosedPanelVotes(ctx, claimID)
	if err != nil {
		return out, fmt.Errorf("closed panel votes: %w", err)
	}
	reviewers := make([]string, 0, len(rows))
	seen := map[string]bool{}
	for _, r := range rows {
		if !seen[r.ReviewerID] {
			seen[r.ReviewerID] = true
			reviewers = append(reviewers, r.ReviewerID)
		}
	}
	names, err := account.Directory{}.Nicknames(ctx, tx, reviewers)
	if err != nil {
		return out, err
	}
	return BuildClaimReviews(rows, names), nil
}

// BuildClaimReviews groups the rows of ClosedPanelVotes (ordered by round descending, then panel, then vote time)
// into panels, in that order. A reviewer without a nickname in names (cannot happen: users are never deleted) gets
// an empty nickname rather than being dropped, so a panel never shows fewer votes than decided it.
func BuildClaimReviews(rows []reviewdb.ClosedPanelVotesRow, names map[string]string) oapi.ClaimReviews {
	out := oapi.ClaimReviews{Items: []oapi.ClaimReviewPanel{}}
	var decisions map[string]string
	flush := func() {
		if len(out.Items) == 0 {
			return
		}
		p := &out.Items[len(out.Items)-1]
		if res := Decide(decisions).Result; res == DecisionSupported || res == DecisionRefuted {
			r := oapi.ClaimReviewPanelResult(res)
			p.Result = &r
		}
	}
	for _, r := range rows {
		if len(out.Items) == 0 || out.Items[len(out.Items)-1].PanelId != r.PanelID {
			flush()
			out.Items = append(out.Items, oapi.ClaimReviewPanel{
				PanelId: r.PanelID, Round: int(r.Round), Votes: []oapi.ClaimReviewVote{},
			})
			decisions = map[string]string{}
		}
		p := &out.Items[len(out.Items)-1]
		v := oapi.ClaimReviewVote{Decision: oapi.ClaimReviewVoteDecision(r.Decision), Reason: r.Reason, VotedAt: r.VotedAt}
		v.Reviewer.Id, v.Reviewer.Nickname = r.ReviewerID, names[r.ReviewerID]
		p.Votes = append(p.Votes, v)
		decisions[r.ReviewerID] = r.Decision
		if r.VotedAt.After(p.ClosedAt) {
			p.ClosedAt = r.VotedAt
		}
	}
	flush()
	return out
}
