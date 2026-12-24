package vote

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/vote/votedb"
)

// Vote kinds and values (votes.kind, votes.value; VoteRequest in api/openapi.yaml).
const (
	KindLike        = "like"
	KindCredibility = "credibility"
	ValueLike       = "like"    // of kind like
	ValueDislike    = "dislike" // of kind like (CI-O-002, migration 0008)

	ValueCredible       = "credible"        // of kind credibility
	ValuePartlyCredible = "partly_credible" // of kind credibility (CI-O-003, migration 0009)
	ValueNotCredible    = "not_credible"    // of kind credibility
)

// TopicClaim is the topic of vote.cast (events/topics.yaml).
const TopicClaim = "claim.events"

// Errors of this module. Wording: E34 is the spec's text (PRD 13 exceptions); the two FORBIDDEN texts are drafts
// (CI-B-003 decided the code, not the words).
var (
	errClaimFolded    = yterr.New(http.StatusConflict, oapi.CLAIMFOLDED, "该说法已折叠")
	errNotFound       = yterr.New(http.StatusNotFound, oapi.NOTFOUND, "说法不存在或已被删除")
	errAIAccount      = yterr.New(http.StatusForbidden, oapi.FORBIDDEN, "AI 账号不能投票")
	errOwnCredibility = yterr.New(http.StatusForbidden, oapi.FORBIDDEN, "不能给自己发起的说法投可信度票")
)

// Request is a validated castVote body.
type Request struct {
	Kind, Value string
}

// validValues maps each kind to its values (ck_votes_value).
var validValues = map[string]map[string]bool{
	KindLike:        {ValueLike: true, ValueDislike: true},                                    // each replaces the other (CI-O-002)
	KindCredibility: {ValueCredible: true, ValuePartlyCredible: true, ValueNotCredible: true}, // each replaces the others (CI-O-003)
}

// ParseRequest validates a castVote body (VoteRequest: like → like | dislike; credibility → credible |
// partly_credible | not_credible).
func ParseRequest(body []byte) (Request, error) {
	obj, ok := jsonx.Object(body)
	if !ok {
		return Request{}, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	kind, _ := jsonx.String(obj["kind"])
	values := validValues[kind]
	if values == nil {
		return Request{}, yterr.Validation("投票内容不正确", yterr.FieldError{Field: "kind", Rule: "enum", Message: "投票类型须为 like 或 credibility"})
	}
	value, ok := jsonx.String(obj["value"])
	if !ok || !values[value] {
		msg := "喜爱度的取值须为 like 或 dislike"
		if kind == KindCredibility {
			msg = "可信度的取值须为 credible、partly_credible 或 not_credible"
		}
		return Request{}, yterr.Validation("投票内容不正确", yterr.FieldError{Field: "value", Rule: "enum", Message: msg})
	}
	return Request{Kind: kind, Value: value}, nil
}

// voteCast is the payload of vote.cast (events/schemas/domain-events.v1.json). It never carries the value: a vote's
// value is not logged or published (AGENTS.md §8, PRD 12 vote_cast).
type voteCast struct {
	ClaimID string `json:"claim_id"`
	UserID  string `json:"user_id"`
	Kind    string `json:"kind"`
	Removed bool   `json:"removed"`
}

// Service holds the vote use cases.
type Service struct {
	Clock  clock.Clock
	Claims Claims
	Out    outbox.Writer
	Reader Reader
}

// claim checks that claimID exists and is not folded (when writing), and keeps its row locked FOR SHARE.
func (s *Service) claim(ctx context.Context, tx pgx.Tx, claimID string, refuseFolded bool) (ClaimInfo, error) {
	c, err := s.Claims.Claim(ctx, tx, claimID)
	if errors.Is(err, ErrClaimNotFound) {
		return ClaimInfo{}, errNotFound
	}
	if err != nil {
		return ClaimInfo{}, err
	}
	if refuseFolded && c.Folded {
		return ClaimInfo{}, errClaimFolded
	}
	return c, nil
}

func (s *Service) event(ctx context.Context, tx pgx.Tx, claimID, userID, kind string, removed bool) error {
	if _, err := s.Out.Write(ctx, tx, outbox.Event{
		Topic: TopicClaim, EventType: "vote.cast", Version: 1, AggregateType: "claim", AggregateID: claimID, PartitionKey: claimID,
		Payload: voteCast{ClaimID: claimID, UserID: userID, Kind: kind, Removed: removed},
	}); err != nil {
		return fmt.Errorf("outbox vote.cast: %w", err)
	}
	return nil
}

// Cast records userID's vote in tx and returns the caller's votes after it (FR-CL-4). One row per (claim, user, kind)
// is kept by uq_votes (E33), so concurrent duplicates cannot create a second row; another value replaces the old one.
// A vote that changes nothing (same value again) writes no event. A folded claim refuses (409 CLAIM_FOLDED, E34).
// The claims row is not updated here: counters on one row would make a hot claim's row a lock hot spot under
// concurrent votes (architecture 13 S3); the counts come from the rows (Reader.Stats) and claims.vote_count is
// to be rebuilt by the hot-list job (FR-CL-1; until it ships, claims.vote_count stays 0).
func (s *Service) Cast(ctx context.Context, tx pgx.Tx, claimID, userID string, r Request, now time.Time) (oapi.MyVotes, error) {
	c, err := s.claim(ctx, tx, claimID, true)
	if err != nil {
		return oapi.MyVotes{}, err
	}
	if r.Kind == KindCredibility && c.CreatorID == userID { // CI-B-003 (1): a like is allowed, a credibility vote is not
		return oapi.MyVotes{}, errOwnCredibility
	}
	_, err = votedb.New(tx).UpsertVote(ctx, votedb.UpsertVoteParams{
		ID: ids.NewULID(), ClaimID: claimID, UserID: userID, Kind: r.Kind, Value: r.Value, Now: now,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows): // the same value was already there: nothing changed
	case err != nil:
		return oapi.MyVotes{}, fmt.Errorf("upsert vote: %w", err)
	default:
		if err := s.event(ctx, tx, claimID, userID, r.Kind, false); err != nil {
			return oapi.MyVotes{}, err
		}
	}
	return s.Reader.Mine(ctx, tx, claimID, userID)
}

// RemoveLike deletes userID's vote of kind like in tx, a like or a dislike (CI-O-002; deleting nothing is not an
// error), and returns the caller's votes. The contract lists no CLAIM_FOLDED for removeLike, so a like or a dislike
// on a folded claim can still be withdrawn (CI-B-003).
func (s *Service) RemoveLike(ctx context.Context, tx pgx.Tx, claimID, userID string) (oapi.MyVotes, error) {
	if _, err := s.claim(ctx, tx, claimID, false); err != nil {
		return oapi.MyVotes{}, err
	}
	n, err := votedb.New(tx).DeleteLike(ctx, votedb.DeleteLikeParams{ClaimID: claimID, UserID: userID})
	if err != nil {
		return oapi.MyVotes{}, fmt.Errorf("delete like: %w", err)
	}
	if n > 0 {
		if err := s.event(ctx, tx, claimID, userID, KindLike, true); err != nil {
			return oapi.MyVotes{}, err
		}
	}
	return s.Reader.Mine(ctx, tx, claimID, userID)
}
