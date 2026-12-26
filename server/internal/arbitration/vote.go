package arbitration

// vote.go: FR-AR-2, A7. voteArbitration: an active arbitrator of a deciding case casts one signed vote; 2 of 3
// identical votes close the case. Outcome poster closes here with B15 in the same transaction; outcome taker (B14,
// P-COMPENSATE) is FR-AR-5. docs/state-machines.md §2 A7, §1 B15; api/openapi.yaml voteArbitration, ArbVoteRequest;
// events arbitration.closed.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/arbitration/arbitrationdb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// Votes (arbitration_members.vote, ArbVoteRequest.vote) and outcomes (arbitrations.outcome).
const (
	VoteTaker   = "taker"   // kind bounty: for the taker (the poster loses)
	VotePoster  = "poster"  // kind bounty: for the poster (the taker loses)
	VoteUphold  = "uphold"  // kind review (FR-RV-8)
	VoteDismiss = "dismiss" // kind review (FR-RV-8)

	OutcomeTaker  = "taker"
	OutcomePoster = "poster"

	ClosedByVote = "vote"
)

// EventClosed is the domain event of a closed kind=bounty case.
const EventClosed = "arbitration.closed"

// closedPayload is the arbitration.closed payload (additionalProperties: false). ratio is null unless the case closed
// by mediation (FR-AR-3).
type closedPayload struct {
	ArbitrationID string `json:"arbitration_id"`
	BountyID      string `json:"bounty_id"`
	Outcome       string `json:"outcome"`
	Rounds        int16  `json:"rounds"`
	Ratio         *int16 `json:"ratio"`
	ClosedBy      string `json:"closed_by"`
	Compensation  int64  `json:"compensation"`
}

// Lengths of ArbVoteRequest.reason (signed and public).
const (
	minVoteReason = 10
	maxVoteReason = 1000
)

var (
	errVersionConflict = yterr.New(http.StatusConflict, oapi.VERSIONCONFLICT, "数据已被更新，请刷新后重试")
	errAlreadyVoted    = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "你已经投过票，投票不能修改")
	errNotDeciding     = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "案件当前不在裁决阶段，不能投票")
	// errTakerOutcomeNotYet: any taker vote, until FR-AR-5 builds outcome taker (B14, P-COMPENSATE). Nothing is
	// written; FR-AR-5 removes this refusal (docs/contract-issues.md CI-A-023 (5)).
	errTakerOutcomeNotYet = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "「支持接单人」的裁决结算尚未开放，请稍后再投")
	// errReviewNotYet: kind review (R3v) is built with FR-RV-8; no such case exists before it.
	errReviewNotYet = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "评审异议仲裁尚未开放")
)

// errWrongKindVote is ArbVoteRequest: "a value of the wrong kind -> 422 VALIDATION_FAILED".
func errWrongKindVote(kind string) error {
	msg := "悬赏仲裁只能投「支持接单人」或「支持发起人」"
	if kind == KindReview {
		msg = "评审异议仲裁只能投「支持异议」或「驳回异议」"
	}
	return yterr.New(http.StatusUnprocessableEntity, oapi.VALIDATIONFAILED, msg).WithDetails(map[string]any{
		"fields": []yterr.FieldError{{Field: "vote", Rule: "kind", Message: msg}},
	})
}

// VoteRequest is a parsed ArbVoteRequest.
type VoteRequest struct {
	Vote   string
	Reason string
}

// ParseVote validates the body of voteArbitration: a JSON object, vote one of taker|poster|uphold|dismiss, reason
// 10–1000 characters after trimming, CRLF turned into LF, no control characters except line break and tab. Anything else is 400 VALIDATION_FAILED. Whether the vote
// fits the kind of the case is checked by Vote (422).
func ParseVote(body []byte) (VoteRequest, error) {
	obj, ok := jsonx.Object(body)
	if !ok {
		return VoteRequest{}, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	v, _ := jsonx.String(obj["vote"])
	switch v {
	case VoteTaker, VotePoster, VoteUphold, VoteDismiss:
	default:
		const m = "请选择裁决结果"
		return VoteRequest{}, yterr.Validation(m, yterr.FieldError{Field: "vote", Rule: "enum", Message: m})
	}
	msg := fmt.Sprintf("裁决理由须为 %d 到 %d 个字", minVoteReason, maxVoteReason)
	r, ok := jsonx.String(obj["reason"])
	if !ok {
		return VoteRequest{}, yterr.Validation(msg, yterr.FieldError{Field: "reason", Rule: "length", Message: msg})
	}
	r = strings.TrimSpace(r)
	if n := utf8.RuneCountInString(r); n < minVoteReason || n > maxVoteReason {
		return VoteRequest{}, yterr.Validation(msg, yterr.FieldError{Field: "reason", Rule: "length", Message: msg})
	}
	r = strings.ReplaceAll(r, "\r\n", "\n") // browsers on Windows send CRLF line breaks
	if strings.ContainsFunc(r, func(c rune) bool { return unicode.IsControl(c) && c != '\n' && c != '\t' }) {
		const cm = "裁决理由不能包含控制字符"
		return VoteRequest{}, yterr.Validation(cm, yterr.FieldError{Field: "reason", Rule: "charset", Message: cm})
	}
	return VoteRequest{Vote: v, Reason: r}, nil
}

// voteFitsKind: kind bounty takes taker|poster, kind review uphold|dismiss.
func voteFitsKind(kind, vote string) bool {
	switch kind {
	case KindBounty:
		return vote == VoteTaker || vote == VotePoster
	case KindReview:
		return vote == VoteUphold || vote == VoteDismiss
	}
	return false
}

// Vote is voteArbitration (A7) inside tx, the idempotency transaction. In order:
//
//  1. lock the case row FOR UPDATE (unknown or malformed id → 404), so the votes of one case are serialised and it
//     closes once;
//  2. the caller must hold an active seat of the case: a party, a stranger and a recused arbitrator get 403 FORBIDDEN;
//  3. a vote of the wrong kind → 422 VALIDATION_FAILED (ArbVoteRequest);
//  4. the case must be deciding, else 409 ILLEGAL_STATE_TRANSITION; a seat that has voted → 409 (one vote per seat,
//     never edited; the same Idempotency-Key replays the first answer instead);
//  5. store the vote and its signed reason. When it makes 2 identical votes the case closes (closed_by vote):
//     outcome poster → the case is closed and B15 runs through Bounties.CloseArbitration (P-REFUND + P-RELEASE, no
//     compensation) and arbitration.closed is written, all in tx. Every taker vote is refused with 409 before step
//     5 and writes nothing until FR-AR-5 builds B14: refusing only the closing one would reveal another vote.
//
// Votes stay hidden: the answer, like getArbitration, shows each member's voted flag and never a vote or a reason
// (ArbMember; how they are published is CI-A-023 (2)). Lock order: the case row, then the bounty row.
func (s *Service) Vote(ctx context.Context, tx pgx.Tx, callerID, id string, req VoteRequest, now time.Time) (oapi.ArbitrationView, error) {
	if !ids.ValidULID(id) {
		return oapi.ArbitrationView{}, yterr.ErrNotFound
	}
	q := arbitrationdb.New(tx)
	a, err := q.LockArbitration(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return oapi.ArbitrationView{}, yterr.ErrNotFound
	}
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("lock arbitration: %w", err)
	}
	members, err := q.ListArbitrationMembers(ctx, a.ID)
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration members: %w", err)
	}
	seat := -1
	for i, m := range members {
		if m.ArbitratorID == callerID && m.Status == MemberActive {
			seat = i
		}
	}
	if seat < 0 {
		return oapi.ArbitrationView{}, yterr.ErrForbidden
	}
	if !voteFitsKind(a.Kind, req.Vote) {
		return oapi.ArbitrationView{}, errWrongKindVote(a.Kind)
	}
	if a.Status != StatusDeciding {
		return oapi.ArbitrationView{}, errNotDeciding
	}
	if members[seat].Vote != nil {
		return oapi.ArbitrationView{}, errAlreadyVoted
	}
	if a.Kind != KindBounty || a.BountyID == nil {
		return oapi.ArbitrationView{}, errReviewNotYet
	}

	// Every taker vote is refused until FR-AR-5, whatever the others voted: refusing only the closing one would tell
	// the caller that another arbitrator voted taker before their own vote is cast (A7; clean-context review 1).
	if req.Vote == VoteTaker {
		return oapi.ArbitrationView{}, errTakerOutcomeNotYet
	}
	same := 1 // this vote
	for i, m := range members {
		if i != seat && m.Status == MemberActive && m.Vote != nil && *m.Vote == req.Vote {
			same++
		}
	}
	closes := same >= 2

	n, err := q.CastArbitrationVote(ctx, arbitrationdb.CastArbitrationVoteParams{
		ID: members[seat].ID, Vote: req.Vote, Reason: req.Reason, Now: now,
	})
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("cast arbitration vote: %w", err)
	}
	if n == 0 { // cannot happen while the case row is locked
		return oapi.ArbitrationView{}, errAlreadyVoted
	}
	members[seat].Vote = &req.Vote
	members[seat].Reason = &req.Reason

	if closes { // outcome poster (taker votes are refused above)
		na, err := q.CloseArbitration(ctx, arbitrationdb.CloseArbitrationParams{
			ID: a.ID, FromStatus: StatusDeciding, Version: a.Version, Outcome: OutcomePoster, ClosedBy: ClosedByVote, Now: now,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return oapi.ArbitrationView{}, errVersionConflict
		}
		if err != nil {
			return oapi.ArbitrationView{}, fmt.Errorf("close arbitration: %w", err)
		}
		if err := s.Bounties.CloseArbitration(ctx, tx, *a.BountyID, OutcomePoster, now); err != nil {
			return oapi.ArbitrationView{}, fmt.Errorf("arbitration %s: bounty B15: %w", a.ID, err)
		}
		if _, err := s.Out.Write(ctx, tx, outbox.Event{
			Topic: outbox.TopicBounty, EventType: EventClosed, AggregateType: aggregateBounty, AggregateID: *a.BountyID,
			PartitionKey: *a.BountyID,
			Payload: closedPayload{
				ArbitrationID: na.ID, BountyID: *na.BountyID, Outcome: OutcomePoster, Rounds: na.Round, Ratio: nil,
				ClosedBy: ClosedByVote, Compensation: na.Compensation,
			},
		}); err != nil {
			return oapi.ArbitrationView{}, fmt.Errorf("outbox %s: %w", EventClosed, err)
		}
		a = na
	}
	p, err := s.Bounties.Parties(ctx, tx, *a.BountyID)
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration %s: bounty parties: %w", a.ID, err)
	}
	return s.view(ctx, tx, a, members, viewer{id: callerID, role: oapi.ArbitrationViewMyRoleArbitrator, posterID: p.PosterID})
}
