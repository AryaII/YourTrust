package account

// reputation.go: the implementation of ApplyReputation (api.go), FR-RV-6 and FR-RV-7.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/account/accountdb"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// validDomain reports whether d is a yt_domain code (db/migrations/0001_init.up.sql; the same set as domains).
func validDomain(d string) bool {
	for _, x := range domains {
		if string(x) == d {
			return true
		}
	}
	return false
}

type repKey struct{ user, domain string }

// reputationQueries is the part of accountdb.Queries that applyReputation uses.
type reputationQueries interface {
	EnsureReputationRow(ctx context.Context, arg accountdb.EnsureReputationRowParams) error
	LockReputation(ctx context.Context, arg accountdb.LockReputationParams) (int32, error)
	InsertReputationEvent(ctx context.Context, arg accountdb.InsertReputationEventParams) (int64, error)
	SetReputationScore(ctx context.Context, arg accountdb.SetReputationScoreParams) error
}

// DevSeedReason is the reason of ApplyDevSeedReputation (make seed-reviewers, CI-B-016 (6)). It is no rule of §8 and
// ApplyReputation refuses it.
const DevSeedReason = "dev_seed"

// ErrDevSeedInProduction is returned by ApplyDevSeedReputation when the process runs in production.
var ErrDevSeedInProduction = errors.New("dev_seed reputation refused in production")

// stepReasonSet is StepReasons as a set: the only reasons ApplyReputation accepts, whatever the caller's Steps hold.
var stepReasonSet = func() map[string]bool {
	m := map[string]bool{}
	for _, r := range StepReasons() {
		m[r] = true
	}
	return m
}()

// ApplyDevSeedReputation raises userID's score in domain to target with one dev_seed event (nothing when it is
// already there), on tx. Development only: production is config.Config.Production of the caller, and true refuses.
// It is not in api.go, so no module can call it; only cmd/worker's seed-reviewers does.
func ApplyDevSeedReputation(ctx context.Context, tx pgx.Tx, production bool, now time.Time, userID, domain string, target int64) (AppliedReputation, error) {
	if production {
		return AppliedReputation{}, ErrDevSeedInProduction
	}
	q := accountdb.New(tx)
	if err := q.EnsureReputationRow(ctx, accountdb.EnsureReputationRowParams{ID: ids.NewULID(), UserID: userID, Domain: domain, Now: now}); err != nil {
		return AppliedReputation{}, fmt.Errorf("reputation row of %s: %w", userID, err)
	}
	s, err := q.LockReputation(ctx, accountdb.LockReputationParams{UserID: userID, Domain: domain})
	if err != nil {
		return AppliedReputation{}, fmt.Errorf("reputation of %s: %w", userID, err)
	}
	cur := int64(s)
	if cur >= target {
		return AppliedReputation{ReputationChange: ReputationChange{UserID: userID, Domain: domain, Reason: DevSeedReason}, Score: cur}, nil
	}
	out, err := applyReputationAllowing(ctx, q, Steps{DevSeedReason: target - cur}, now, []ReputationChange{{
		UserID: userID, Domain: domain, Reason: DevSeedReason, RefType: "seed", RefID: ids.NewULID(),
	}}, map[string]bool{DevSeedReason: true})
	if err != nil {
		return AppliedReputation{}, err
	}
	return out[0], nil
}

// verdictReasons are the §8 rules that settle a verdict round (§3 C4–C6): they are keyed by claims.verdict_seq.
var verdictReasons = map[string]bool{
	ReasonEvidenceSupportedVerdict: true, ReasonReviewAgreed: true, ReasonReviewDisagreed: true,
	ReasonVerdictOverturnedAuthor: true, ReasonVerdictOverturnedReviewer: true, ReasonOverturnEvidenceAuthor: true,
}

func checkChange(steps Steps, allowed map[string]bool, c ReputationChange) error {
	switch {
	case !ids.ValidULID(c.UserID):
		return fmt.Errorf("reputation change: user id %q is not a ULID", c.UserID)
	case !validDomain(c.Domain):
		return fmt.Errorf("reputation change: %q is not a domain", c.Domain)
	case c.RefType == "":
		return fmt.Errorf("reputation change: empty ref_type")
	case !ids.ValidULID(c.RefID):
		return fmt.Errorf("reputation change: ref id %q is not a ULID", c.RefID)
	case c.VerdictSeq != nil && *c.VerdictSeq < 0:
		return fmt.Errorf("reputation change: verdict_seq %d < 0", *c.VerdictSeq)
	case verdictReasons[c.Reason] != (c.VerdictSeq != nil):
		// uq_reputation_events_dedupe reads a NULL verdict_seq as 0, and claims.verdict_seq starts at 0: a verdict rule
		// always names its round and no other rule does, so the two can never meet in the index (FR-RV-4).
		return fmt.Errorf("reputation change: %s with verdict_seq %v", c.Reason, c.VerdictSeq)
	}
	step, ok := steps[c.Reason]
	if !ok || !allowed[c.Reason] {
		return fmt.Errorf("%w: %q", ErrUnknownReputationReason, c.Reason)
	}
	if step < -MaxReputationStep || step > MaxReputationStep {
		return fmt.Errorf("reputation change: step %d of %s is outside ±%d", step, c.Reason, MaxReputationStep)
	}
	return nil
}

// applyReputation accepts only the reasons of §8 (stepReasonSet), whatever else the caller's steps contain.
func applyReputation(ctx context.Context, q reputationQueries, steps Steps, now time.Time, changes []ReputationChange) ([]AppliedReputation, error) {
	return applyReputationAllowing(ctx, q, steps, now, changes, stepReasonSet)
}

func applyReputationAllowing(ctx context.Context, q reputationQueries, steps Steps, now time.Time, changes []ReputationChange, allowed map[string]bool) ([]AppliedReputation, error) {
	if len(changes) == 0 {
		return nil, nil
	}
	keys := make([]repKey, 0, len(changes))
	seen := make(map[repKey]bool, len(changes))
	for _, c := range changes {
		if err := checkChange(steps, allowed, c); err != nil {
			return nil, err
		}
		k := repKey{c.UserID, c.Domain}
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	// Lock order: ascending (user_id, domain), so two transactions that touch the same users never wait on each other
	// in a cycle (AGENTS.md §8).
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].user != keys[j].user {
			return keys[i].user < keys[j].user
		}
		return keys[i].domain < keys[j].domain
	})
	score := make(map[repKey]int64, len(keys))
	for _, k := range keys {
		if err := q.EnsureReputationRow(ctx, accountdb.EnsureReputationRowParams{ID: ids.NewULID(), UserID: k.user, Domain: k.domain, Now: now}); err != nil {
			return nil, fmt.Errorf("reputation row %s/%s: %w", k.user, k.domain, err)
		}
		s, err := q.LockReputation(ctx, accountdb.LockReputationParams{UserID: k.user, Domain: k.domain})
		if err != nil {
			return nil, fmt.Errorf("lock reputation %s/%s: %w", k.user, k.domain, err)
		}
		score[k] = int64(s)
	}
	out := make([]AppliedReputation, len(changes))
	changed := make(map[repKey]bool, len(keys))
	for i, c := range changes {
		k := repKey{c.UserID, c.Domain}
		cur := score[k]
		delta := steps[c.Reason]
		if cur+delta < 0 { // floor 0: record the part that is applied, so score = Σ delta
			delta = -cur
		}
		if cur+delta > math.MaxInt32 {
			return nil, fmt.Errorf("reputation %s/%s: score %d + %d overflows", k.user, k.domain, cur, delta)
		}
		n, err := q.InsertReputationEvent(ctx, accountdb.InsertReputationEventParams{
			ID: ids.NewULID(), UserID: c.UserID, Domain: c.Domain, Delta: int32(delta), //nolint:gosec // |delta| ≤ MaxReputationStep or ≤ cur ≤ MaxInt32
			Reason: c.Reason, RefType: c.RefType, RefID: c.RefID, VerdictSeq: c.VerdictSeq, Now: now,
		})
		if err != nil {
			return nil, fmt.Errorf("reputation event %s %s/%s: %w", c.Reason, k.user, k.domain, err)
		}
		out[i] = AppliedReputation{ReputationChange: c, Score: cur}
		if n == 0 {
			continue // applied before (uq_reputation_events_dedupe)
		}
		cur += delta
		score[k] = cur
		changed[k] = true
		out[i].Applied, out[i].Delta, out[i].Score = true, delta, cur
	}
	for _, k := range keys {
		if !changed[k] {
			continue
		}
		if err := q.SetReputationScore(ctx, accountdb.SetReputationScoreParams{Score: int32(score[k]), Now: now, UserID: k.user, Domain: k.domain}); err != nil { //nolint:gosec // checked against MaxInt32 above
			return nil, fmt.Errorf("set reputation %s/%s: %w", k.user, k.domain, err)
		}
	}
	return out, nil
}
