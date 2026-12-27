package arbitration

// mediate.go: FR-AR-3. respondMediation: a party of a kind=bounty case answers the ratio of the current mediation
// round. Any one acceptance ends the case (A4, B16: P-MEDIATE + P-RELEASE); both parties rejecting opens the next round
// (A5, ratios 70/60/50 from config_params) or, after round 3, moves the case to deciding (A6). docs/state-machines.md
// §2 A4–A6, §1 B16, §7 P-MEDIATE; docs/conventions.md §3 (mediation split); api/openapi.yaml respondMediation,
// MediationRequest; events arbitration.status_changed, arbitration.closed.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/arbitration/arbitrationdb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// Answers to a mediation round (MediationRequest.response, arbitration_rounds.poster_resp / taker_resp).
const (
	RespAccept = "accept"
	RespReject = "reject"
)

// MaxRounds is the number of mediation rounds before the case goes to the arbitrators' vote (A6).
const MaxRounds = 3

// contractRatios is the ratio of each round (A4; ArbRound.ratio): arbitration.mediation_ratios must say exactly this.
var contractRatios = [MaxRounds]int16{70, 60, 50}

// Config keys of the mediation (config_params, migration 0002).
const (
	KeyMediationRatios     = "arbitration.mediation_ratios"      // [70, 60, 50]: % of the reward to the taker, per round
	KeyMediationRoundHours = "arbitration.mediation_round_hours" // 48: a round's deadline; no answer = deemed acceptance
	KeyDecidingHours       = "arbitration.deciding_hours"        // 48: the arbitrators' voting period (CI-007)
)

// MediationConfig is the mediation configuration, read from config_params before the transaction opens (AGENTS.md
// §8).
type MediationConfig struct {
	Ratios       [MaxRounds]int16 // ratio of round n is Ratios[n-1]; each one of the contract's 70, 60, 50
	RoundTime    time.Duration    // arbitration.mediation_round_hours
	DecidingTime time.Duration    // arbitration.deciding_hours
	// err: the configuration could not be read. It surfaces only where a round is opened or the case moves to
	// deciding, so a broken parameter never turns a replay, a 403 or an acceptance into a 500 (as CompensationConfig).
	err error
}

// LoadMediation reads the mediation parameters. A ratio list other than exactly [70, 60, 50] (round n's ratio is
// fixed by A4), or hours outside 1..8760, is an error, so a broken parameter refuses to open a round rather than
// writing one the contract does not allow.
func (s *Service) LoadMediation(ctx context.Context) (MediationConfig, error) {
	var ratios []int64
	if err := s.Params.JSON(ctx, KeyMediationRatios, &ratios); err != nil {
		return MediationConfig{}, fmt.Errorf("config %s: %w", KeyMediationRatios, err)
	}
	if len(ratios) != MaxRounds {
		return MediationConfig{}, fmt.Errorf("config %s: %d ratios, want %d", KeyMediationRatios, len(ratios), MaxRounds)
	}
	// Round n has a fixed ratio (docs/state-machines.md A4, conventions §3: 70, 60, 50 in that order); the CHECK on
	// arbitration_rounds.ratio cannot see the order, so anything else is refused here (review finding 1).
	var out MediationConfig
	for i, r := range ratios {
		if r != int64(contractRatios[i]) {
			return MediationConfig{}, fmt.Errorf("config %s: %v is not [70, 60, 50]", KeyMediationRatios, ratios)
		}
		out.Ratios[i] = contractRatios[i] // equal to r, checked above
	}
	hours := func(key string) (time.Duration, error) {
		v, err := s.Params.Int(ctx, key)
		if err != nil {
			return 0, fmt.Errorf("config %s: %w", key, err)
		}
		if v < 1 || v > 24*365 {
			return 0, fmt.Errorf("config %s: %d is outside 1..8760", key, v)
		}
		return time.Duration(v) * time.Hour, nil
	}
	var err error
	if out.RoundTime, err = hours(KeyMediationRoundHours); err != nil {
		return MediationConfig{}, err
	}
	if out.DecidingTime, err = hours(KeyDecidingHours); err != nil {
		return MediationConfig{}, err
	}
	return out, nil
}

// MediationConfigError is the MediationConfig of a configuration that could not be read: the error surfaces only
// where it is needed (a new round, deciding).
func MediationConfigError(err error) MediationConfig { return MediationConfig{err: err} }

var (
	errNotMediating = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "案件当前不在调解阶段，不能回应调解")
	errAnswered     = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "你已经回应过本轮调解，回应不能修改")
	// errRoundOver: a rejection at or after the round's deadline. The silent party is deemed to have accepted (A4,
	// E8) and the scan closes the case; a late rejection must not reopen what the deadline settled (the rule of
	// CI-A-022 (3) for the rejection window; docs/contract-issues.md CI-A-025 (2)).
	errRoundOver = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "本轮调解回应期已过，系统已视为接受调解")
)

// ParseMediation validates the body of respondMediation: a JSON object whose response is accept or reject, else 400
// VALIDATION_FAILED.
func ParseMediation(body []byte) (string, error) {
	obj, ok := jsonx.Object(body)
	if !ok {
		return "", yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	r, _ := jsonx.String(obj["response"])
	if r != RespAccept && r != RespReject {
		const m = "请选择接受或拒绝调解方案"
		return "", yterr.Validation(m, yterr.FieldError{Field: "response", Rule: "enum", Message: m})
	}
	return r, nil
}

// Mediate is respondMediation (FR-AR-3) inside tx, the idempotency transaction. In order:
//
//  1. lock the case row FOR UPDATE (unknown or malformed id → 404), so the answers of one case are serialised;
//  2. the caller must be a party: the poster or the taker of a kind=bounty case (403 FORBIDDEN for anyone else, the
//     arbitrators included); the dissenter of a kind=review case gets 409, as that kind never mediates;
//  3. the case must be mediating (409 ILLEGAL_STATE_TRANSITION); the caller must not have answered this round (409);
//     a rejection at or after the round's deadline is 409 (the deemed acceptance of A4 holds; CI-A-025 (2)), an
//     acceptance then is still taken: it ends the case exactly as the scan would;
//  4. store the answer, then:
//     - accept → A4: the case closes, outcome mediated, closed_by mediation, through closeBounty (B16: P-MEDIATE of
//     the reward by the round's ratio, P-RELEASE of the hold, arbitration.closed with the ratio);
//     - reject while the other party has rejected too → A5 (round < 3): round n+1 with the next ratio of cfg and a
//     deadline of cfg.RoundTime, the case's due_at follows it; A6 (round 3): deciding with due_at = now +
//     cfg.DecidingTime; both write arbitration.status_changed;
//     - reject while the other party has not answered: nothing more (the round's deadline decides, A4).
//
// cfg is read before tx opened; its error surfaces only in A5 and A6. Lock order: the case row, then the bounty row,
// then the ledger accounts (as Vote).
func (s *Service) Mediate(ctx context.Context, tx pgx.Tx, callerID, id, resp string, cfg MediationConfig, now time.Time) (oapi.ArbitrationView, error) {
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
	now = s.afterLock(now)
	if a.Kind != KindBounty || a.BountyID == nil {
		if a.RequestedBy != nil && *a.RequestedBy == callerID {
			return oapi.ArbitrationView{}, errNotMediating
		}
		return oapi.ArbitrationView{}, yterr.ErrForbidden
	}
	p, err := s.Bounties.Parties(ctx, tx, *a.BountyID)
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration %s: bounty parties: %w", a.ID, err)
	}
	var side string
	var role oapi.ArbitrationViewMyRole
	switch callerID {
	case p.PosterID:
		side, role = VotePoster, oapi.ArbitrationViewMyRolePoster
	case p.TakerID:
		side, role = VoteTaker, oapi.ArbitrationViewMyRoleTaker
	default:
		return oapi.ArbitrationView{}, yterr.ErrForbidden
	}
	if a.Status != StatusMediating {
		return oapi.ArbitrationView{}, errNotMediating
	}
	round, err := q.GetRound(ctx, arbitrationdb.GetRoundParams{ArbitrationID: a.ID, N: a.Round})
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration %s: round %d: %w", a.ID, a.Round, err)
	}
	mine, other := round.PosterResp, round.TakerResp
	if side == VoteTaker {
		mine, other = other, mine
	}
	if mine != nil {
		return oapi.ArbitrationView{}, errAnswered
	}
	if resp == RespReject && !now.Before(round.Deadline) {
		return oapi.ArbitrationView{}, errRoundOver
	}

	if _, err := q.RespondRound(ctx, arbitrationdb.RespondRoundParams{ID: round.ID, Side: side, Response: resp, Now: now}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) { // cannot happen while the case row is locked
			return oapi.ArbitrationView{}, errAnswered
		}
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration %s: answer round %d: %w", a.ID, a.Round, err)
	}

	switch {
	case resp == RespAccept: // A4
		a, err = s.closeBounty(ctx, tx, a, nil, caseClose{Outcome: OutcomeMediated, ClosedBy: ClosedByMediation, Ratio: round.Ratio}, now)
	case other != nil && *other == RespReject: // both rejected: A5 or A6
		a, err = s.nextRound(ctx, tx, a, cfg, now)
	}
	if err != nil {
		return oapi.ArbitrationView{}, err
	}
	members, err := q.ListArbitrationMembers(ctx, a.ID)
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration members: %w", err)
	}
	return s.view(ctx, tx, a, members, viewer{id: callerID, role: role, posterID: p.PosterID})
}

// afterLock is the later of now and the clock read once the case row is locked, so the deadline checks of Mediate and
// State see the time after any wait for the lock: a request that waited past the deadline is refused (review finding
// 6). Time never goes back.
func (s *Service) afterLock(now time.Time) time.Time {
	if s.Clock == nil {
		return now
	}
	if t := s.now(); t.After(now) {
		return t
	}
	return now
}

// nextRound applies A5 (round n < 3: round n+1 with the next ratio, a new deadline, due_at following it) or A6 (round
// 3: deciding, due_at = now + the deciding time) to the mediating case a, locked by the caller, with
// arbitration.status_changed. State and version in WHERE.
func (s *Service) nextRound(ctx context.Context, tx pgx.Tx, a arbitrationdb.Arbitration, cfg MediationConfig, now time.Time) (arbitrationdb.Arbitration, error) {
	if cfg.err != nil {
		return arbitrationdb.Arbitration{}, fmt.Errorf("arbitration %s: mediation config: %w", a.ID, cfg.err)
	}
	q := arbitrationdb.New(tx)
	move := arbitrationdb.MoveArbitrationParams{
		ID: a.ID, FromStatus: StatusMediating, Version: a.Version, Now: now,
		ToStatus: StatusDeciding, Round: a.Round, DueAt: now.Add(cfg.DecidingTime),
	}
	if a.Round < MaxRounds {
		n := a.Round + 1
		deadline := now.Add(cfg.RoundTime)
		if _, err := q.InsertRound(ctx, arbitrationdb.InsertRoundParams{
			ID: ids.NewULID(), ArbitrationID: a.ID, N: n, Ratio: cfg.Ratios[n-1], Deadline: deadline, Now: now,
		}); err != nil {
			return arbitrationdb.Arbitration{}, fmt.Errorf("arbitration %s: insert round %d: %w", a.ID, n, err)
		}
		move.ToStatus, move.Round, move.DueAt = StatusMediating, n, deadline
	}
	return s.move(ctx, tx, a, move)
}

// move runs MoveArbitration and writes arbitration.status_changed (kind bounty) in tx.
func (s *Service) move(ctx context.Context, tx pgx.Tx, a arbitrationdb.Arbitration, m arbitrationdb.MoveArbitrationParams) (arbitrationdb.Arbitration, error) {
	na, err := arbitrationdb.New(tx).MoveArbitration(ctx, m)
	if errors.Is(err, pgx.ErrNoRows) { // cannot happen while the row lock is held
		return arbitrationdb.Arbitration{}, errVersionConflict
	}
	if err != nil {
		return arbitrationdb.Arbitration{}, fmt.Errorf("arbitration %s: %s → %s: %w", a.ID, m.FromStatus, m.ToStatus, err)
	}
	if _, err := s.Out.Write(ctx, tx, outbox.Event{
		Topic: outbox.TopicBounty, EventType: EventStatusChanged, AggregateType: aggregateBounty,
		AggregateID: *na.BountyID, PartitionKey: *na.BountyID,
		Payload: statusChangedPayload{
			ArbitrationID: na.ID, BountyID: *na.BountyID, FromStatus: m.FromStatus, ToStatus: na.Status, Round: na.Round,
		},
	}); err != nil {
		return arbitrationdb.Arbitration{}, fmt.Errorf("outbox %s: %w", EventStatusChanged, err)
	}
	return na, nil
}
