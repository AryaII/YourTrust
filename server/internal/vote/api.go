package vote

// api.go is the only part of this package other modules may use (make lint-deps). It also declares what this module
// needs from others; cmd/api fills it in, so vote never reads another module's tables (AGENTS.md §3).

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/vote/votedb"
)

// ErrClaimNotFound is what a Claims implementation returns for an unknown claim id.
var ErrClaimNotFound = errors.New("claim not found")

// ClaimInfo is what vote needs to know about a claim before it writes a vote.
type ClaimInfo struct {
	Folded    bool   // E34: a folded claim takes no votes
	CreatorID string // the creator may like the claim but not cast a credibility vote on it (CI-B-003 (1))
}

// RateLimiter admits or refuses one request of subject for action: at most limit per window, with the time until a
// slot frees up. cmd/api passes claim.Limiter (Redis Lua sliding window, stricter in-process fallback), so this module
// does not import claim (AGENTS.md §3). A nil RateLimiter in Deps means no limit (module tests).
type RateLimiter interface {
	Allow(ctx context.Context, action, subject string, limit int64, window time.Duration) (bool, time.Duration)
}

// Claims reads a claim on the caller's transaction and keeps its row locked FOR SHARE until tx ends, so a fold that
// runs at the same time cannot slip between the check and the vote (module claim owns the claims table; cmd/api
// adapts claim.Directory).
type Claims interface {
	Claim(ctx context.Context, tx pgx.Tx, claimID string) (ClaimInfo, error)
}

// ClaimPages drops the cached claim page of a claim (module claim owns the cache; cmd/api adapts claim.PageCache).
// castVote and removeLike call Forget after their transaction commits and before they answer. It never fails: a
// Redis problem is logged and left to the cache's TTL.
type ClaimPages interface {
	Forget(ctx context.Context, claimID string)
}

// Reader gives other modules the vote data of a claim (getClaim, FR-CL-3). It runs on the caller's querier: a pool
// for a plain read, or the caller's transaction (never a second connection inside one, AGENTS.md §8).
type Reader struct{}

// Stats counts the votes of claimID from the rows (PostgreSQL is the truth). A changed vote is visible as soon as
// its transaction commits, well inside the 5 seconds of FR-CL-4. Showing the stats only to a user who has cast a
// credibility vote (spec 8.1) is the caller's rule.
func (Reader) Stats(ctx context.Context, q votedb.DBTX, claimID string) (oapi.ClaimStats, error) {
	r, err := votedb.New(q).VoteStats(ctx, claimID)
	if err != nil {
		return oapi.ClaimStats{}, fmt.Errorf("vote stats %s: %w", claimID, err)
	}
	s := NoStats()
	s.LikeCount, *s.DislikeCount = int(r.LikeCount), int(r.DislikeCount)
	s.CredibleCount, *s.PartlyCredibleCount, s.NotCredibleCount = int(r.CredibleCount), int(r.PartlyCredibleCount), int(r.NotCredibleCount)
	s.ParticipantCount = int(r.ParticipantCount)
	return s, nil
}

// Mine returns userID's votes on claimID (like and dislike false, credibility null when there are none). dislike is
// always sent, so a client never has to guess whether false or an older server is meant (CI-O-002). like and dislike
// are never both true: they are two values of the one row of kind like.
func (Reader) Mine(ctx context.Context, q votedb.DBTX, claimID, userID string) (oapi.MyVotes, error) {
	rows, err := votedb.New(q).MyVotes(ctx, votedb.MyVotesParams{ClaimID: claimID, UserID: userID})
	if err != nil {
		return oapi.MyVotes{}, fmt.Errorf("my votes %s: %w", claimID, err)
	}
	m := NoVotes()
	for _, r := range rows {
		switch r.Kind {
		case KindLike:
			m.Like = r.Value == ValueLike
			*m.Dislike = r.Value == ValueDislike
		case KindCredibility:
			c := oapi.MyVotesCredibility(r.Value)
			m.Credibility = &c
		}
	}
	return m, nil
}

// NoVotes is the MyVotes of a user who has cast nothing: like and dislike false, credibility null.
func NoVotes() oapi.MyVotes {
	f := false
	return oapi.MyVotes{Dislike: &f}
}

// RecentVoters returns, per claim id, the distinct users who cast or changed a vote at or after since (updated_at
// moves on both), for all claimIDs in one query (ClaimSummary.recent_participants, CI-C-010 (3)). A claim without
// such votes is absent. It runs on the caller's querier.
func (Reader) RecentVoters(ctx context.Context, q votedb.DBTX, claimIDs []string, since time.Time) (map[string][]string, error) {
	out := map[string][]string{}
	if len(claimIDs) == 0 {
		return out, nil
	}
	rows, err := votedb.New(q).RecentVoters(ctx, votedb.RecentVotersParams{ClaimIds: claimIDs, Since: since})
	if err != nil {
		return nil, fmt.Errorf("recent voters: %w", err)
	}
	for _, r := range rows {
		out[r.ClaimID] = append(out[r.ClaimID], r.UserID)
	}
	return out, nil
}

// NoStats is the ClaimStats of a claim without votes: every count 0, dislike_count (CI-O-002) and
// partly_credible_count (CI-O-003) included. Both optional fields are always sent, so a client never has to tell
// "none" from "older server".
func NoStats() oapi.ClaimStats {
	z, p := 0, 0
	return oapi.ClaimStats{DislikeCount: &z, PartlyCredibleCount: &p}
}

// ClaimActivity is the vote activity of one claim for the hot-list job (FR-CL-1). A change between like and dislike
// is participation as a changed credibility vote is: it moves LastAt, but it is no new row, so Recent and Total stay
// (one row per user and kind, however often the value flips; CI-O-002, CI-B-009).
type ClaimActivity struct {
	Total  int64     // all vote rows of both kinds, dislikes included (claims.vote_count, CI-B-003 (5))
	Recent int64     // rows created at or after since: new votes in the window, counted as rows (CI-B-003 (6))
	LastAt time.Time // the latest vote write (created, or a value changed: credibility, or like ↔ dislike)
}

// Activity returns the vote activity per claim id: of every claim with votes when claimIDs is nil, otherwise of those
// claims only. A claim without votes is absent from the map. It runs on the caller's querier (the hot job's read
// transaction, so the votes and the claim's own rows come from one snapshot).
func (Reader) Activity(ctx context.Context, q votedb.DBTX, since time.Time, claimIDs []string) (map[string]ClaimActivity, error) {
	ids := claimIDs
	if ids == nil {
		ids = []string{} // never SQL NULL; @every_claim decides
	}
	rows, err := votedb.New(q).VoteActivity(ctx, votedb.VoteActivityParams{Since: since, EveryClaim: claimIDs == nil, ClaimIds: ids})
	if err != nil {
		return nil, fmt.Errorf("vote activity: %w", err)
	}
	out := make(map[string]ClaimActivity, len(rows))
	for _, r := range rows {
		out[r.ClaimID] = ClaimActivity{Total: r.Total, Recent: r.Recent, LastAt: r.LastAt}
	}
	return out, nil
}
