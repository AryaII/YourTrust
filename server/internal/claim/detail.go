package claim

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Errors of the claim page. E34's wording is the spec's (PRD 13 exceptions).
var (
	errNotFound    = yterr.New(http.StatusNotFound, oapi.NOTFOUND, "说法不存在或已被删除")
	errClaimFolded = yterr.New(http.StatusConflict, oapi.CLAIMFOLDED, "该说法已折叠")
)

// Actions of ClaimDetail.allowed_actions (the vocabulary of api/openapi.yaml ClaimDetail).
const (
	ActionVote         = "vote"
	ActionComment      = "comment"
	ActionAddEvidence  = "add_evidence"
	ActionCreateBounty = "create_bounty"
)

// Viewer is the caller of a read: a guest (LoggedIn false) or a logged-in user. Banned is read from PostgreSQL by
// the handler before any transaction opens (never from the token, conventions §7).
type Viewer struct {
	LoggedIn bool
	UserID   string
	Kind     string // human | ai
	Banned   bool
}

// AllowedActions is what v may do on a claim, so the client shows only buttons the server will accept. A guest gets
// none (every write is 401 LOGIN_REQUIRED, FR-AC-8); a banned user gets none (403 ACCOUNT_BANNED); a folded claim
// takes no vote, comment, evidence or bounty (E34, PRD 13 "已折叠"); an AI account never votes (architecture 10).
// Only actions whose server rules are built or fixed for M2 are listed; favourite, report and
// request_review_arbitration come with their features (CI-B-004).
func AllowedActions(v Viewer, folded bool) []string {
	out := []string{}
	if !v.LoggedIn || v.Banned || folded {
		return out
	}
	if v.Kind != "ai" {
		out = append(out, ActionVote)
	}
	return append(out, ActionComment, ActionAddEvidence, ActionCreateBounty)
}

// visible reports whether v may see a claim with this status and creator: a folded claim is shown only to its author
// (and the admin API, M7); everyone else gets 404, as for a claim that does not exist (PRD 13 "已折叠：仅作者和后台").
func visible(v Viewer, status, creatorID string) bool {
	return status != "folded" || (v.LoggedIn && v.UserID == creatorID)
}

// readTx runs fn in one read-only REPEATABLE READ transaction, so every part of a page reads one snapshot.
func (s *Service) readTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return fmt.Errorf("begin read: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return fn(tx)
}

// Detail reads the claim page for v (FR-CL-3). The two bars are independent counts of two kinds of vote (like,
// credibility): one kind's rows never change the other's. stats are returned only to a caller who has cast a
// credibility vote (spec 8.1: an unvoted user first sees the vote buttons) and to the claim's creator, who may not
// cast one but sees the stats of their own claim (CI-B-004 (7)); guests get stats and my_votes null.
// The vote, evidence and comment counts of the summary are counted from the rows in the same snapshot, so the page
// agrees with itself; the columns on claims are the hot-list job's copies for lists (CI-B-003 (5)).
func (s *Service) Detail(ctx context.Context, v Viewer, claimID string) (oapi.ClaimDetail, error) {
	var d oapi.ClaimDetail
	err := s.readTx(ctx, func(tx pgx.Tx) error {
		db := claimdb.New(tx)
		row, err := db.GetClaim(ctx, claimID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return fmt.Errorf("get claim: %w", err)
		}
		if !visible(v, row.Status, row.CreatorID) {
			return errNotFound
		}
		stats, err := s.Votes.Stats(ctx, tx, claimID)
		if err != nil {
			return err
		}
		comments, err := db.CountVisibleComments(ctx, claimID)
		if err != nil {
			return fmt.Errorf("count comments: %w", err)
		}
		evidences, err := db.CountActiveEvidences(ctx, claimID)
		if err != nil {
			return fmt.Errorf("count evidences: %w", err)
		}
		sources, err := db.CountClaimSources(ctx, claimID)
		if err != nil {
			return fmt.Errorf("count sources: %w", err)
		}
		nick, err := s.Users.Nickname(ctx, tx, row.CreatorID)
		if err != nil {
			return fmt.Errorf("creator nickname: %w", err)
		}

		r := claimdb.InsertClaimRow{
			ID: row.ID, Title: row.Title, Domain: row.Domain, Status: row.Status, VerdictState: row.VerdictState,
			Verdict: row.Verdict, VoteCount: row.VoteCount, EvidenceCount: row.EvidenceCount, CommentCount: row.CommentCount,
			HotScore: row.HotScore, LastActivityAt: row.LastActivityAt, CreatedAt: row.CreatedAt,
		}
		d.Claim = summary(r)
		d.Claim.VoteCount = stats.LikeCount + stats.CredibleCount + stats.NotCredibleCount
		d.Claim.CommentCount = int(comments)
		d.Claim.EvidenceCount = int(evidences)
		d.Creator.Id, d.Creator.Nickname = row.CreatorID, nick
		n := int(sources)
		d.SourcesCount = &n
		actions := AllowedActions(v, row.Status == "folded")
		d.AllowedActions = &actions
		d.AiSummaryAvailable = false // the AI summary (getAiSummary) is built in M3 by agent D

		if !v.LoggedIn {
			return nil // guests: stats null, my_votes null
		}
		mine, err := s.Votes.Mine(ctx, tx, claimID, v.UserID)
		if err != nil {
			return err
		}
		d.MyVotes = &mine
		if mine.Credibility != nil || v.UserID == row.CreatorID {
			d.Stats = &stats
		}
		return nil
	})
	return d, err
}
