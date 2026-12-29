package bounty

// rating.go: service ratings (服务评分, FR-BT-8, CI-O-008; api/openapi.yaml rateBounty, BountyDetail.my_rating,
// their_rating, rating_closes_at, PublicProfile.service_rating).
//
// The poster and the taker of a completed bounty rate each other once each, 1 to 5 stars and an optional comment.
// A rating is never changed or deleted. The window is bounty.rating_window_days from the completion: the time of
// the bounty's bounty_events row with to_status completed (no column on bounties, migration 0019). Who sees a
// rating: its author always; the rated user once both have rated or the window is closed; nobody else. Ratings do not
// touch reputation or points, and rating is not a state transition: no bounty_events row, no outbox event.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// ParamRatingWindowDays is the number of days after completion during which the parties may rate (migration 0019).
const ParamRatingWindowDays = "bounty.rating_window_days"

const maxRatingComment = 500

// The three reasons rateBounty answers 409 ILLEGAL_STATE_TRANSITION; the page tells them apart from my_rating and
// rating_closes_at, the message says it for a client that does not.
var (
	errRateNotCompleted = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "悬赏完成后才能互评")
	errRateClosed       = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "互评已截止")
	errRateDone         = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "你已经评价过，评价不能修改")
	errRateAI           = yterr.New(http.StatusForbidden, oapi.FORBIDDEN, "UTrust AI 不参与评价")
)

// RatingInput is a validated RatingRequest.
type RatingInput struct {
	Stars   int16
	Comment *string // nil when absent or blank
}

// ParseRating validates the raw RatingRequest body: stars a bare integer 1–5 ("5", 4.0, 5.5 are 400); comment
// optional, at most 500 characters as sent (the contract's maxLength), stored trimmed, no control characters
// except line breaks and tabs; a blank comment counts as none. All failing fields are listed.
func ParseRating(body []byte) (RatingInput, error) {
	obj, ok := jsonx.Object(body)
	if !ok {
		return RatingInput{}, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	var in RatingInput
	var bad []yterr.FieldError
	n, ok := jsonx.IntLiteral(string(obj["stars"]))
	if !ok || n < 1 || n > 5 {
		bad = append(bad, yterr.FieldError{Field: "stars", Rule: "range", Message: "评分须为 1 到 5 的整数"})
	} else {
		in.Stars = int16(n)
	}
	if raw, present := obj["comment"]; present && string(raw) != "null" {
		v, ok := jsonx.String(raw)
		long := utf8.RuneCountInString(v) > maxRatingComment // RatingRequest.comment maxLength applies to the request as sent
		v = strings.TrimSpace(v)
		switch {
		case !ok:
			bad = append(bad, yterr.FieldError{Field: "comment", Rule: "type", Message: "评价内容须为文字"})
		case long:
			bad = append(bad, yterr.FieldError{Field: "comment", Rule: "length", Message: fmt.Sprintf("评价内容最多 %d 个字", maxRatingComment)})
		case hasControl(v):
			bad = append(bad, yterr.FieldError{Field: "comment", Rule: "charset", Message: "评价内容不能包含控制字符"})
		case v != "":
			in.Comment = &v
		}
	}
	if len(bad) > 0 {
		return RatingInput{}, yterr.Validation(bad[0].Message, bad...)
	}
	return in, nil
}

// Rate is rateBounty (FR-BT-8) on the idempotency transaction tx; window is read before tx opens. Order: malformed or
// unknown id → 404; caller is neither the poster nor the taker → 403 FORBIDDEN (UTrust AI, the taker of a mode=ai
// bounty, is a party but rates nobody: 403 as well); the bounty is not completed, the window is closed (now ≥
// completion + window) or the caller has rated → 409 ILLEGAL_STATE_TRANSITION, nothing written. The unique
// (bounty_id, from_user) decides a race between two requests of the same caller with different keys: one row, the
// other gets 409. The bounty row is read without a lock: completed is terminal, and the ratings table is the only
// thing written.
func (s *Service) Rate(ctx context.Context, tx pgx.Tx, window time.Duration, callerID, bountyID string, in RatingInput, now time.Time) error {
	if !ids.ValidULID(bountyID) {
		return yterr.ErrNotFound
	}
	q := bountydb.New(tx)
	b, err := q.GetBounty(ctx, bountyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return yterr.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("rate: bounty: %w", err)
	}
	to, ok := otherParty(b, callerID)
	if !ok {
		return yterr.ErrForbidden
	}
	if b.Mode == ModeAI && b.TakerID != nil && callerID == *b.TakerID {
		return errRateAI
	}
	if Status(b.Status) != StatusCompleted {
		return errRateNotCompleted
	}
	closes, err := ratingClosesAt(ctx, q, b.ID, window)
	if err != nil {
		return err
	}
	if !now.Before(closes) {
		return errRateClosed
	}
	n, err := q.InsertServiceRating(ctx, bountydb.InsertServiceRatingParams{
		ID: ids.NewULID(), BountyID: b.ID, FromUser: callerID, ToUser: to, Stars: in.Stars, Comment: in.Comment, Now: now,
	})
	if err != nil {
		return fmt.Errorf("rate: insert: %w", err)
	}
	if n == 0 {
		return errRateDone
	}
	return nil
}

// otherParty returns the party that callerID rates: the taker for the poster, the poster for the taker. ok is false
// for anybody else (and for a caller "").
func otherParty(b bountydb.Bounty, callerID string) (string, bool) {
	switch {
	case callerID == "":
		return "", false
	case callerID == b.PosterID && b.TakerID != nil:
		return *b.TakerID, true
	case b.TakerID != nil && callerID == *b.TakerID:
		return b.PosterID, true
	case callerID == b.PosterID: // a poster of a bounty that never had a taker: a party, but nothing to rate
		return "", true
	}
	return "", false
}

// ratingClosesAt is the completion time of a completed bounty plus window. A completed bounty without its completion
// event is a broken invariant (every transition writes its event in the same transaction), not a user error.
func ratingClosesAt(ctx context.Context, q *bountydb.Queries, bountyID string, window time.Duration) (time.Time, error) {
	at, err := q.BountyCompletedAt(ctx, bountyID)
	if err != nil {
		return time.Time{}, fmt.Errorf("rate: completion time: %w", err)
	}
	if len(at) == 0 {
		return time.Time{}, fmt.Errorf("bounty %s: completed without a completed event", bountyID)
	}
	return at[0].Add(window), nil
}

// partyRatings fills my_rating, their_rating and rating_closes_at of d for a party of a completed bounty, and returns
// whether "rate" is allowed now (window open, not rated yet, not UTrust AI). completedAt comes from the timeline Get
// already read. Anybody else, and any bounty that is not completed, keeps the three fields null.
func partyRatings(ctx context.Context, q *bountydb.Queries, b bountydb.Bounty, d *oapi.BountyDetail, callerID string, completedAt *time.Time, window time.Duration, now time.Time) (bool, error) {
	if d.MyRole == oapi.BountyDetailMyRoleOther || Status(b.Status) != StatusCompleted {
		return false, nil
	}
	if completedAt == nil { // the same broken invariant Rate reports (ratingClosesAt)
		return false, fmt.Errorf("bounty %s: completed without a completed event", b.ID)
	}
	closes := completedAt.Add(window).UTC()
	d.RatingClosesAt = &closes
	rows, err := q.ListBountyRatings(ctx, b.ID)
	if err != nil {
		return false, fmt.Errorf("bounty %s: ratings: %w", b.ID, err)
	}
	var mine, theirs *oapi.ServiceRating
	for _, r := range rows {
		v := oapi.ServiceRating{Stars: int(r.Stars), Comment: r.Comment, CreatedAt: r.CreatedAt.UTC()}
		switch {
		case r.FromUser == callerID:
			mine = &v
		case r.ToUser == callerID:
			theirs = &v
		}
	}
	open := now.Before(closes)
	d.MyRating = mine
	if theirs != nil && (mine != nil || !open) {
		d.TheirRating = theirs
	}
	ai := b.Mode == ModeAI && b.TakerID != nil && callerID == *b.TakerID
	return open && mine == nil && !ai, nil
}

// meanTenths is sum/n in tenths, rounded half up, in integers: 4.25 → 43, 13/3 = 4.33 → 43.
func meanTenths(sum, n int64) int64 {
	return (20*sum + n) / (2 * n)
}
