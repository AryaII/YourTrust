package arbitration

// recuse.go: FR-AR-6, A8, E10. recuseArbitrator: an active arbitrator leaves a case with a reason; the seat becomes
// recused for good (it never re-enters this case and is excluded from every later draw of it) and the system draws a
// replacement in the same transaction. docs/state-machines.md §2 A8; api/openapi.yaml recuseArbitrator, RecuseRequest;
// PRD 3.5 FR-AR-6, 11.1 E10.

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
)

// Lengths of RecuseRequest.reason.
const (
	minRecuseReason = 5
	maxRecuseReason = 500
)

var (
	errNotRecusable = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "案件当前阶段不能申请回避")
	// errVotedNoRecuse: a seat that voted keeps its vote (one vote per seat, never edited, A7); a recused seat holds no
	// vote (ck_arbitration_members_vote), so recusing would erase it. docs/contract-issues.md CI-A-026 (1).
	errVotedNoRecuse = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "你已经投过票，不能再申请回避").
				WithDetails(map[string]any{"reason": "already_voted"})
	// errNoReplacement: no eligible arbitrator can take the seat. A case must keep three active seats in every state
	// that can close (close.go, B14 pays exactly three), so nothing is written and an alert is logged; the arbitrator
	// may try again later. docs/contract-issues.md CI-A-026 (2).
	errNoReplacement = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "暂无可补派的仲裁员，请稍后再申请回避").
				WithDetails(map[string]any{"reason": "no_replacement"})
)

// recusable: the states of A8 (awaiting_statements, mediating, deciding).
func recusable(status string) bool {
	return status == StatusAwaitingStatements || status == StatusMediating || status == StatusDeciding
}

// ParseRecuse validates the body of recuseArbitrator: a JSON object whose reason is at most 500 characters as sent and
// at least 5 after trimming,
// CRLF turned into LF, no control characters except line break and tab. Anything else is 400 VALIDATION_FAILED.
func ParseRecuse(body []byte) (string, error) {
	obj, ok := jsonx.Object(body)
	if !ok {
		return "", yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	msg := fmt.Sprintf("回避理由须为 %d 到 %d 个字", minRecuseReason, maxRecuseReason)
	r, ok := jsonx.String(obj["reason"])
	if !ok {
		return "", yterr.Validation(msg, yterr.FieldError{Field: "reason", Rule: "length", Message: msg})
	}
	if utf8.RuneCountInString(r) > maxRecuseReason { // RecuseRequest.maxLength applies to the value as sent
		return "", yterr.Validation(msg, yterr.FieldError{Field: "reason", Rule: "length", Message: msg})
	}
	r = strings.ReplaceAll(strings.TrimSpace(r), "\r\n", "\n")
	if n := utf8.RuneCountInString(r); n < minRecuseReason || n > maxRecuseReason {
		return "", yterr.Validation(msg, yterr.FieldError{Field: "reason", Rule: "length", Message: msg})
	}
	if strings.ContainsFunc(r, func(c rune) bool { return unicode.IsControl(c) && c != '\n' && c != '\t' }) {
		const cm = "回避理由不能包含控制字符"
		return "", yterr.Validation(cm, yterr.FieldError{Field: "reason", Rule: "charset", Message: cm})
	}
	return r, nil
}

// ConfigError is a Config whose parameters could not be read; Recuse fails with it (500) only once it would draw.
func ConfigError(err error) Config { return Config{err: err} }

// Recuse is recuseArbitrator (A8) inside tx, the idempotency transaction. In order:
//
//  1. lock the case row FOR UPDATE (unknown or malformed id → 404), so a recusal, the votes and the scans of one case
//     are serialised;
//  2. the caller must hold an active seat of the case: a party, a stranger and a seat already recused get 403
//     FORBIDDEN (E10: a recused arbitrator never re-enters the case);
//  3. kind review → 409 until FR-RV-8; a case that is not awaiting_statements, mediating or deciding → 409
//     ILLEGAL_STATE_TRANSITION; a seat that has voted → 409 (details.reason already_voted);
//  4. draw the replacement as A2 does (cfg, read before tx opened): the parties and every member the case ever had are
//     excluded, the caller included; one seat, plus any seat the case is already short of three. Too few eligible →
//     409 (details.reason no_replacement), WARN alert arbitration_recusal_no_replacement, nothing written;
//  5. the seat becomes recused with the caller's reason, the replacements get active seats, the case row's version
//     goes up; state and round stay (A8: same state). In awaiting_statements and mediating due_at stays (it is the
//     parties' deadline); in deciding it is the arbitrators' voting deadline and restarts at now + deciding_hours
//     (med, read before tx opened), as for the deciding expiry's replacements, so a replacement always has the full
//     time to vote (review finding 1; CI-A-026 (2)).
//
// No event: the panel change is no state change, as the deciding expiry's replacement (CI-A-025 (4)). Lock order: the
// case row only (the bounty row is read without a lock).
func (s *Service) Recuse(ctx context.Context, tx pgx.Tx, callerID, id, reason string, cfg Config, med MediationConfig, now time.Time) (oapi.Ok, error) {
	if !ids.ValidULID(id) {
		return oapi.Ok{}, yterr.ErrNotFound
	}
	q := arbitrationdb.New(tx)
	a, err := q.LockArbitration(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return oapi.Ok{}, yterr.ErrNotFound
	}
	if err != nil {
		return oapi.Ok{}, fmt.Errorf("lock arbitration: %w", err)
	}
	members, err := q.ListArbitrationMembers(ctx, a.ID)
	if err != nil {
		return oapi.Ok{}, fmt.Errorf("arbitration members: %w", err)
	}
	seat, active := -1, 0
	for i, m := range members {
		if m.Status == MemberActive {
			active++
			if m.ArbitratorID == callerID {
				seat = i
			}
		}
	}
	if seat < 0 {
		return oapi.Ok{}, yterr.ErrForbidden
	}
	if a.Kind != KindBounty || a.BountyID == nil {
		return oapi.Ok{}, errReviewNotYet
	}
	if !recusable(a.Status) {
		return oapi.Ok{}, errNotRecusable
	}
	if members[seat].Vote != nil {
		return oapi.Ok{}, errVotedNoRecuse
	}
	if cfg.err != nil {
		return oapi.Ok{}, fmt.Errorf("arbitration %s: arbitration config: %w", a.ID, cfg.err)
	}
	if a.Status == StatusDeciding && med.err != nil {
		return oapi.Ok{}, fmt.Errorf("arbitration %s: mediation config: %w", a.ID, med.err)
	}

	p, err := s.Bounties.Parties(ctx, tx, *a.BountyID)
	if err != nil {
		return oapi.Ok{}, fmt.Errorf("arbitration %s: bounty parties: %w", a.ID, err)
	}
	fill := PanelSize - (active - 1) // the caller's seat, and any seat lost before and not yet replaced
	picked, n, err := s.drawSeats(ctx, tx, a, p, members, fill, cfg)
	if err != nil {
		return oapi.Ok{}, err
	}
	if picked == nil {
		s.log().WarnContext(ctx, "arbitration: recusal refused, no eligible replacement",
			"alert", "arbitration_recusal_no_replacement", "arbitration_id", a.ID, "candidates", n, "seats", fill)
		return oapi.Ok{}, errNoReplacement
	}
	retired, err := q.RetireSeat(ctx, arbitrationdb.RetireSeatParams{ID: members[seat].ID, Reason: reason, Now: now})
	if err != nil {
		return oapi.Ok{}, fmt.Errorf("arbitration %s: recuse seat: %w", a.ID, err)
	}
	if retired != 1 { // cannot happen while the case row is locked
		return oapi.Ok{}, fmt.Errorf("arbitration %s: recuse seat %s: %d rows", a.ID, members[seat].ID, retired)
	}
	for _, u := range picked {
		if err := q.InsertMember(ctx, arbitrationdb.InsertMemberParams{ID: ids.NewULID(), ArbitrationID: a.ID, ArbitratorID: u, Now: now}); err != nil {
			return oapi.Ok{}, fmt.Errorf("arbitration %s: insert member: %w", a.ID, err)
		}
	}
	if a.Status == StatusDeciding {
		// In deciding, due_at is the arbitrators' voting deadline: the replacement gets the full deciding time, as the
		// deciding expiry's replacements do (replaceNonVoters), so the expiry scan cannot retire it minutes after it
		// was seated. The other seats get the same new deadline (one due_at per case).
		if _, err := q.MoveArbitration(ctx, arbitrationdb.MoveArbitrationParams{
			ID: a.ID, FromStatus: StatusDeciding, Version: a.Version, Now: now,
			ToStatus: StatusDeciding, Round: a.Round, DueAt: now.Add(med.DecidingTime),
		}); errors.Is(err, pgx.ErrNoRows) {
			return oapi.Ok{}, errVersionConflict
		} else if err != nil {
			return oapi.Ok{}, fmt.Errorf("arbitration %s: restart deciding: %w", a.ID, err)
		}
	} else {
		touched, err := q.TouchArbitration(ctx, arbitrationdb.TouchArbitrationParams{ID: a.ID, Status: a.Status, Version: a.Version, Now: now})
		if err != nil {
			return oapi.Ok{}, fmt.Errorf("arbitration %s: touch: %w", a.ID, err)
		}
		if touched != 1 {
			return oapi.Ok{}, errVersionConflict
		}
	}
	s.log().InfoContext(ctx, "arbitration: arbitrator recused, replacement drawn", "arbitration_id", a.ID,
		"status", a.Status, "replacements", len(picked))
	return oapi.Ok{Ok: true}, nil
}
