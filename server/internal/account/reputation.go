package account

// reputation.go: the implementation of ApplyReputation (api.go), FR-RV-6 and FR-RV-7.

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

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

func checkChange(steps Steps, c ReputationChange) error {
	switch {
	case !ids.ValidULID(c.UserID):
		return fmt.Errorf("reputation change: user id %q is not a ULID", c.UserID)
	case !validDomain(c.Domain):
		return fmt.Errorf("reputation change: %q is not a domain", c.Domain)
	case c.RefType == "":
		return fmt.Errorf("reputation change: empty ref_type")
	case !ids.ValidULID(c.RefID):
		return fmt.Errorf("reputation change: ref id %q is not a ULID", c.RefID)
	case c.VerdictSeq != nil && *c.VerdictSeq < 1:
		return fmt.Errorf("reputation change: verdict_seq %d < 1", *c.VerdictSeq)
	}
	if _, ok := steps[c.Reason]; !ok {
		return fmt.Errorf("%w: %q", ErrUnknownReputationReason, c.Reason)
	}
	return nil
}

func applyReputation(ctx context.Context, q reputationQueries, steps Steps, now time.Time, changes []ReputationChange) ([]AppliedReputation, error) {
	if len(changes) == 0 {
		return nil, nil
	}
	keys := make([]repKey, 0, len(changes))
	seen := make(map[repKey]bool, len(changes))
	for _, c := range changes {
		if err := checkChange(steps, c); err != nil {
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
