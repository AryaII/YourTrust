package bounty

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// ParamMaxInProgress is the E51 limit (db/migrations/0002_seed_config.up.sql).
const ParamMaxInProgress = "bounty.max_in_progress_per_taker"

// User kinds (users.kind).
const (
	KindHuman = "human"
	KindAI    = "ai"
)

// B2 errors. E49 wording is in docs/conventions.md §4; E50, E51, E59 and E60 follow the PRD 13.4 hints (drafts
// accepted in CI-A-001, reviewed in the UI phase); TAKER_EXCLUDED is the CI-A-001 decision. BOUNTY_DEADLINE_PASSED
// has no wording in the spec: draft, docs/contract-issues.md CI-A-003.
var (
	errAlreadyTaken   = yterr.New(http.StatusConflict, oapi.BOUNTYALREADYTAKEN, "已被接走")
	errDeadlinePassed = yterr.New(http.StatusConflict, oapi.BOUNTYDEADLINEPASSED, "该悬赏已过截止时间")
	errOwnBounty      = yterr.New(http.StatusForbidden, oapi.CANNOTTAKEOWNBOUNTY, "不能接自己发起的悬赏")
	errAIOnly         = yterr.New(http.StatusForbidden, oapi.AIONLYBOUNTY, "该悬赏只有 UTrust AI 能接")
	errTakerExcluded  = yterr.New(http.StatusForbidden, oapi.TAKEREXCLUDED, "你已接过这一单，不能再接")
)

const (
	msgTakerLimit = "你已有 %d 单进行中的悬赏，请先完成已接的悬赏"
	msgRepTooLow  = "信誉不足，还差 %d 分"
)

// TakeConfig is the snapshot of config_params that one take uses.
type TakeConfig struct {
	maxInProgress int64
}

// TakeConfig reads the parameters of B2. Call it BEFORE opening the transaction (AGENTS.md §8: params.Reader may
// query the pool on a cache miss).
func (s *Service) TakeConfig(ctx context.Context) (TakeConfig, error) {
	n, err := s.Params.Int(ctx, ParamMaxInProgress)
	if err != nil {
		return TakeConfig{}, err
	}
	return TakeConfig{maxInProgress: n}, nil
}

// reputationDetails is the details object of REPUTATION_TOO_LOW (ErrorBody.details).
type reputationDetails struct {
	Required int64 `json:"required"`
	Current  int64 `json:"current"`
	Missing  int64 `json:"missing"`
}

// Take is B2 (FR-BT-3): callerID takes bounty bountyID. One transaction (the idempotency one), in this order:
//
//  1. lock the bounty row (unknown or malformed id → 404). A concurrent take waits here and then sees the new
//     status, so exactly one of N racers wins;
//  2. not open: a bounty that already has a taker and is still running → 409 BOUNTY_ALREADY_TAKEN (E49), any other
//     status → 409 ILLEGAL_STATE_TRANSITION;
//  3. guards of docs/state-machines.md B2, in the order the contract fixes: now < deadline (409
//     BOUNTY_DEADLINE_PASSED; the B3 scan has not expired it yet), taker ≠ poster (E59), mode=ai ⇔ taker.kind=ai
//     (E60, or 403 FORBIDDEN for the AI on a human bounty), taker not in excluded_taker_ids (403 TAKER_EXCLUDED),
//     domain reputation ≥ min_reputation for a human taker (E50, details {required, current, missing}; kind=ai
//     skips it);
//  4. under a per-taker lock, the taker's unfinished bounties (in_progress, ai_precheck, pending_acceptance,
//     rejected, arbitrating) < bounty.max_in_progress_per_taker (E51, the AI included);
//  5. Apply: open → in_progress with taker_id, bounty_events row, bounty.status_changed outbox row (no posting).
//
// Every refusal returns before anything is written.
func (s *Service) Take(ctx context.Context, tx pgx.Tx, cfg TakeConfig, callerID, bountyID string, now time.Time) (oapi.BountyStatusResult, error) {
	b, err := lockForTransition(ctx, tx, bountyID)
	if err != nil {
		return oapi.BountyStatusResult{}, err
	}
	if Status(b.Status) != StatusOpen {
		if b.TakerID != nil && !Status(b.Status).Terminal() {
			return oapi.BountyStatusResult{}, errAlreadyTaken
		}
		return oapi.BountyStatusResult{}, illegal(Status(b.Status), TrigTake)
	}
	if !now.Before(b.Deadline) {
		return oapi.BountyStatusResult{}, errDeadlinePassed
	}
	if b.PosterID == callerID {
		return oapi.BountyStatusResult{}, errOwnBounty
	}
	claim, err := s.Dir.Claim(ctx, tx, b.ClaimID)
	if err != nil {
		return oapi.BountyStatusResult{}, fmt.Errorf("claim of bounty %s: %w", b.ID, err)
	}
	taker, err := s.Dir.Taker(ctx, tx, callerID, claim.Domain)
	if err != nil {
		return oapi.BountyStatusResult{}, fmt.Errorf("taker lookup: %w", err)
	}
	switch {
	case b.Mode == ModeAI && taker.Kind != KindAI:
		return oapi.BountyStatusResult{}, errAIOnly
	case b.Mode != ModeAI && taker.Kind == KindAI: // B2: mode=ai ⇔ taker.kind=ai; FORBIDDEN by decision (CI-A-001)
		return oapi.BountyStatusResult{}, yterr.ErrForbidden
	}
	if slices.Contains(b.ExcludedTakerIds, callerID) { // B8 reopened it without this taker (E61)
		return oapi.BountyStatusResult{}, errTakerExcluded
	}
	if required := int64(b.MinReputation); taker.Kind != KindAI && taker.Reputation < required {
		missing := required - taker.Reputation
		return oapi.BountyStatusResult{}, yterr.New(http.StatusForbidden, oapi.REPUTATIONTOOLOW, fmt.Sprintf(msgRepTooLow, missing)).
			WithDetails(reputationDetails{Required: required, Current: taker.Reputation, Missing: missing})
	}

	q := bountydb.New(tx)
	if err := q.LockTakerTake(ctx, callerID); err != nil {
		return oapi.BountyStatusResult{}, fmt.Errorf("take lock: %w", err)
	}
	n, err := q.CountTakerUnfinished(ctx, callerID)
	if err != nil {
		return oapi.BountyStatusResult{}, fmt.Errorf("unfinished count: %w", err)
	}
	if n >= cfg.maxInProgress {
		return oapi.BountyStatusResult{}, yterr.New(http.StatusConflict, oapi.TAKERLIMITREACHED, fmt.Sprintf(msgTakerLimit, cfg.maxInProgress))
	}

	nb, err := s.Apply(ctx, tx, b, TrigTake, &callerID, now)
	if err != nil {
		return oapi.BountyStatusResult{}, err
	}
	return oapi.BountyStatusResult{BountyId: nb.ID, Status: oapi.BountyStatusResultStatus(nb.Status), Version: int(nb.Version)}, nil
}
