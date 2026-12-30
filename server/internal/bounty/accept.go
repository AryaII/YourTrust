package bounty

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Config keys of Timing (db/migrations/0002_seed_config.up.sql).
const (
	ParamAcceptanceTimeoutHours = "bounty.acceptance_timeout_hours"
	ParamTakerResponseHours     = "bounty.taker_response_hours"
	ParamResultPublicDays       = "bounty.result_public_days"
)

// Limits of RejectRequest.reason (api/openapi.yaml, bounties.reject_reason CHECK, PRD FR-BT-6 "至少 10 字").
const (
	minRejectReason = 10
	maxRejectReason = 500
)

// errAcceptanceWindowClosed: a reject that arrives once due_at has passed. The poster has not acted within 48 h, so
// the bounty is deemed accepted (FR-BT-6) and the auto-accept scan settles it; the reject is refused and writes
// nothing (docs/contract-issues.md CI-A-005).
var errAcceptanceWindowClosed = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "验收期已过，系统已视为验收通过")

// Timing is the snapshot of the bounty timers in config_params. Read it with Service.TimingConfig BEFORE the
// transaction opens (AGENTS.md §8).
type Timing struct {
	AcceptanceTimeout time.Duration // bounty.acceptance_timeout_hours: pending_acceptance → auto-accept (B9, B9b, B10)
	ResponseTimeout   time.Duration // bounty.taker_response_hours: rejected → auto result-accepted (B11, B12)
	ResultPublicAfter time.Duration // bounty.result_public_days: result public after completion (B10, B14, B16)
}

func (tm Timing) valid() bool {
	return tm.AcceptanceTimeout > 0 && tm.ResponseTimeout > 0 && tm.ResultPublicAfter > 0
}

// Effects carries what ApplyWith writes besides status, hold and taker.
type Effects struct {
	Timing       Timing
	RejectReason string        // B11: validated by ParseReject
	Compensation *Compensation // B14: who shares the hold and by which percentages (P-COMPENSATE)
	Mediation    *Mediation    // B16: the ratio of the accepted mediation round (P-MEDIATE)
	// EventNote is stored in bounty_events.note (internal, never shown). The AI verifier path (FR-BT-11) writes the
	// verify task there, so a result of the same task is recognised and changes nothing (verify.go).
	EventNote *string
}

// Mediation is the input of P-MEDIATE (B16, outcome mediated; docs/conventions.md §3): the ratio of the round that
// was accepted, % of the reward to the taker.
type Mediation struct {
	Ratio int64 // 70, 60 or 50 (arbitration_rounds.ratio)
}

// ValidMediationRatio: the ratios a mediation round can have (arbitration_rounds.ratio, ArbRound.ratio).
func ValidMediationRatio(r int64) bool { return r == 70 || r == 60 || r == 50 }

// Compensation is the input of P-COMPENSATE (B14, outcome taker; docs/conventions.md §3). The percentages are those in
// force at payout, read from config_params before the transaction opens (AGENTS.md §8).
type Compensation struct {
	Arbitrators    [3]string // the three active arbitrators of the case; they share it even when the case closed by default (CI-019)
	PctTaker       int64     // arbitration.compensation_pct_taker (10)
	PctArbitrators int64     // arbitration.compensation_pct_arbitrators (9, shared by the three)
}

// TimingConfig reads Timing. Call it BEFORE opening the transaction: params.Reader may query the pool.
func (s *Service) TimingConfig(ctx context.Context) (Timing, error) {
	a, err := s.Params.Int(ctx, ParamAcceptanceTimeoutHours)
	if err != nil {
		return Timing{}, err
	}
	r, err := s.Params.Int(ctx, ParamTakerResponseHours)
	if err != nil {
		return Timing{}, err
	}
	d, err := s.Params.Int(ctx, ParamResultPublicDays)
	if err != nil {
		return Timing{}, err
	}
	tm := Timing{
		AcceptanceTimeout: time.Duration(a) * time.Hour, ResponseTimeout: time.Duration(r) * time.Hour,
		ResultPublicAfter: time.Duration(d) * 24 * time.Hour,
	}
	if !tm.valid() {
		return Timing{}, fmt.Errorf("bounty timing params must be positive: %d h, %d h, %d d", a, r, d)
	}
	return tm, nil
}

// columns are the values of the columns a rule may set; everything a rule does not name passes through.
type columns struct {
	dueAt, resultPublicAt *time.Time
	rejectReason          *string
	precheckSkipped       bool
}

// ruleColumns: due_at is the 48 h timer of pending_acceptance and rejected (docs/state-machines.md B9, B9b, B11) and
// NULL in every other state, so leaving those states (B10, B12, B13, B17) clears the timer and no scan can act on a
// stale one. B9b sets ai_precheck_skipped, B10 (accept or auto-accept), B14 and B16 set result_public_at (every way
// into completed, CI-A-031 (2)), B11 sets reject_reason.
func ruleColumns(b bountydb.Bounty, rule Rule, now time.Time, eff Effects) (columns, error) {
	c := columns{rejectReason: b.RejectReason, resultPublicAt: b.ResultPublicAt, precheckSkipped: b.AiPrecheckSkipped}
	needTiming := true
	switch rule.Trigger {
	case TrigPrecheckPassed, TrigPrecheckSkipped:
		due := now.Add(eff.Timing.AcceptanceTimeout)
		c.dueAt = &due
		c.precheckSkipped = rule.Trigger == TrigPrecheckSkipped
	case TrigReject:
		if eff.RejectReason == "" {
			return columns{}, fmt.Errorf("transition %s %s: reject without a reason", rule.ID, b.ID)
		}
		due := now.Add(eff.Timing.ResponseTimeout)
		r := eff.RejectReason
		c.dueAt, c.rejectReason = &due, &r
	case TrigAccept, TrigAutoAccept:
		pub := now.Add(eff.Timing.ResultPublicAfter)
		c.resultPublicAt = &pub
	case TrigArbitratedTaker, TrigMediated:
		// B14 and B16 reach completed too, so they set result_public_at as B10 does (CI-A-031 (2)). They need only
		// this one timer, which CloseArbitration reads on the caller's transaction.
		needTiming = false
		if eff.Timing.ResultPublicAfter <= 0 {
			return columns{}, fmt.Errorf("transition %s %s: result_public_days not given", rule.ID, b.ID)
		}
		pub := now.Add(eff.Timing.ResultPublicAfter)
		c.resultPublicAt = &pub
	default:
		needTiming = false
	}
	if needTiming && !eff.Timing.valid() {
		return columns{}, fmt.Errorf("transition %s %s: timing not given", rule.ID, b.ID)
	}
	return c, nil
}

// ParseReject validates the raw rejectBountyResult body: reason 10–500 characters after trimming (as PostgreSQL
// char_length counts them), no control characters except line breaks and tabs. Returns the trimmed reason.
func ParseReject(body []byte) (string, error) {
	msg := fmt.Sprintf("不通过原因须为 %d 到 %d 个字", minRejectReason, maxRejectReason)
	obj, ok := jsonx.Object(body)
	if !ok {
		return "", yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	v, ok := jsonx.String(obj["reason"])
	if !ok {
		return "", yterr.Validation(msg, yterr.FieldError{Field: "reason", Rule: "length", Message: msg})
	}
	v = strings.TrimSpace(v)
	if n := utf8.RuneCountInString(v); n < minRejectReason || n > maxRejectReason {
		return "", yterr.Validation(msg, yterr.FieldError{Field: "reason", Rule: "length", Message: msg})
	}
	if hasControl(v) {
		const cm = "不通过原因不能包含控制字符"
		return "", yterr.Validation(cm, yterr.FieldError{Field: "reason", Rule: "charset", Message: cm})
	}
	return v, nil
}

// Accept is B10 by the poster (FR-BT-6, E55). One transaction (the idempotency one): lock the bounty row (unknown or
// malformed id → 404) → caller is not the poster → 403 FORBIDDEN → ApplyWith(TrigAccept): only from
// pending_acceptance, else 409 ILLEGAL_STATE_TRANSITION; completed, P-SETTLE (reward to the taker) + P-RELEASE (hold
// back to the poster), result_public_at set, due_at cleared, reason accepted.
//
// E55: the auto-accept scan locks the same row with SKIP LOCKED. If the scan holds it, this call waits and then sees
// completed (409); if this call holds it, the scan skips the row and next time no longer matches it. An accept after
// due_at that the scan has not reached yet is still allowed: the money result is the same as the auto-accept.
func (s *Service) Accept(ctx context.Context, tx pgx.Tx, tm Timing, callerID, bountyID string, now time.Time) (oapi.BountyStatusResult, error) {
	b, err := lockForTransition(ctx, tx, bountyID)
	if err != nil {
		return oapi.BountyStatusResult{}, err
	}
	if b.PosterID != callerID {
		return oapi.BountyStatusResult{}, yterr.ErrForbidden
	}
	nb, err := s.ApplyWith(ctx, tx, b, TrigAccept, &callerID, now, Effects{Timing: tm})
	if err != nil {
		return oapi.BountyStatusResult{}, err
	}
	return statusResult(nb), nil
}

// Reject is B11 by the poster (FR-BT-6). One transaction: lock the row (404) → caller is not the poster → 403 →
// status is not pending_acceptance → 409 ILLEGAL_STATE_TRANSITION → now ≥ due_at (48 h without an action: deemed
// accepted, the scan settles it) → 409 ILLEGAL_STATE_TRANSITION → ApplyWith(TrigReject): rejected, reject_reason
// stored, due_at = now + bounty.taker_response_hours (the B12 timer of FR-BT-7), no posting, reason rejected.
// reason has been validated by ParseReject.
func (s *Service) Reject(ctx context.Context, tx pgx.Tx, tm Timing, callerID, bountyID, reason string, now time.Time) (oapi.BountyStatusResult, error) {
	b, err := lockForTransition(ctx, tx, bountyID)
	if err != nil {
		return oapi.BountyStatusResult{}, err
	}
	if b.PosterID != callerID {
		return oapi.BountyStatusResult{}, yterr.ErrForbidden
	}
	if Status(b.Status) != StatusPendingAcceptance {
		return oapi.BountyStatusResult{}, illegal(Status(b.Status), TrigReject)
	}
	if b.DueAt == nil { // B9 and B9b always set it; without it the scan could never accept this bounty
		return oapi.BountyStatusResult{}, fmt.Errorf("reject %s: pending_acceptance without due_at", b.ID)
	}
	if !now.Before(*b.DueAt) { // due_at <= now is what the scan matches
		return oapi.BountyStatusResult{}, refuse(Status(b.Status), TrigReject, errAcceptanceWindowClosed)
	}
	nb, err := s.ApplyWith(ctx, tx, b, TrigReject, &callerID, now, Effects{Timing: tm, RejectReason: reason})
	if err != nil {
		return oapi.BountyStatusResult{}, err
	}
	return statusResult(nb), nil
}

func statusResult(b bountydb.Bounty) oapi.BountyStatusResult {
	return oapi.BountyStatusResult{BountyId: b.ID, Status: oapi.BountyStatusResultStatus(b.Status), Version: int(b.Version)}
}

// AutoAccept is the 48 h acceptance scan of FR-BT-6 (B10, reason auto_accepted, actor system): every
// pending_acceptance bounty whose due_at has passed is completed with P-SETTLE + P-RELEASE. Timing is read once per
// run, before any transaction. Like ExpireDeadlines: candidates are listed without a lock and paged on (due_at, id),
// then each gets its own transaction that locks it with FOR UPDATE SKIP LOCKED while re-checking status and due_at.
// A row a poster's accept or reject holds is skipped (E55: that request wins, the scan writes nothing); a row that
// is no longer pending is not matched, so a second run or a second worker changes nothing. One failing bounty is
// reported in the returned error and the others go on. It returns how many bounties it completed.
func (s *Service) AutoAccept(ctx context.Context, pool *pgxpool.Pool, limit int32) (int, error) {
	tm, err := s.TimingConfig(ctx)
	if err != nil {
		return 0, fmt.Errorf("auto-accept scan: %w", err)
	}
	cur := bountydb.ListAcceptanceDueParams{Now: s.Clock.Now(), AfterDue: scanStart, AfterID: "", Lim: limit}
	return scanEach(ctx, limit,
		func(ctx context.Context) ([]string, error) {
			rows, err := bountydb.New(pool).ListAcceptanceDue(ctx, cur)
			if err != nil {
				return nil, fmt.Errorf("auto-accept scan: %w", err)
			}
			out := make([]string, len(rows))
			for i, r := range rows {
				out[i] = r.ID
			}
			if len(rows) > 0 {
				last := rows[len(rows)-1]
				cur.AfterDue, cur.AfterID = last.DueAt, last.ID
			}
			return out, nil
		},
		func(ctx context.Context, id string) (bool, error) { return s.autoAcceptOne(ctx, pool, tm, id) },
		"auto-accept bounty")
}

// autoAcceptOne applies B10 (auto_accept) to bounty id in its own transaction; false when the row is busy or no
// longer due.
func (s *Service) autoAcceptOne(ctx context.Context, pool *pgxpool.Pool, tm Timing, id string) (bool, error) {
	moved := false
	err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
		now := s.Clock.Now()
		rows, err := bountydb.New(tx).LockAcceptanceDue(ctx, bountydb.LockAcceptanceDueParams{ID: id, Now: now})
		if err != nil || len(rows) == 0 {
			return err
		}
		if _, err := s.ApplyWith(ctx, tx, rows[0], TrigAutoAccept, nil, now, Effects{Timing: tm}); err != nil {
			return err
		}
		moved = true
		return nil
	})
	return moved, err
}
