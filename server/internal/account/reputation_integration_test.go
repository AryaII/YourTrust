//go:build integration

package account

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account/accountdb"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

func applyTx(t *testing.T, pool db.Beginner, steps Steps, changes ...ReputationChange) []AppliedReputation {
	t.Helper()
	var out []AppliedReputation
	require.NoError(t, db.InTx(context.Background(), pool, func(tx pgx.Tx) error {
		var err error
		out, err = ApplyReputation(context.Background(), tx, steps, time.Now(), changes)
		return err
	}))
	return out
}

// repState returns the stored score (-1 without a row), the event count and Σ delta of (user, domain).
func repState(t *testing.T, pool *pgxpool.Pool, user, domain string) (score, events, sum int64) {
	t.Helper()
	ctx := context.Background()
	err := pool.QueryRow(ctx, `SELECT score FROM user_domain_reputation WHERE user_id=$1 AND domain=$2::text`, user, domain).Scan(&score)
	if errors.Is(err, pgx.ErrNoRows) {
		score = -1
	} else {
		require.NoError(t, err)
	}
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*), COALESCE(sum(delta),0) FROM reputation_events WHERE user_id=$1 AND domain=$2::text`,
		user, domain).Scan(&events, &sum))
	return score, events, sum
}

func TestFR_RV_7_StepsAreTheSeededConfig_Integration(t *testing.T) {
	pool := testenv.PG(t)
	steps, err := LoadSteps(context.Background(), params.New(pool, clock.Real{}))
	require.NoError(t, err)
	assert.Equal(t, Steps(seededSteps), steps, "config_params reputation.delta.* = docs/state-machines.md §8")
}

func TestFR_RV_7_FixedStepPerDomainFloorZero_Integration(t *testing.T) {
	pool := testenv.PG(t)
	steps, err := LoadSteps(context.Background(), params.New(pool, clock.Real{}))
	require.NoError(t, err)
	u := testenv.NewUser(t, pool, "human")
	ch := func(reason, domain string) ReputationChange {
		return ReputationChange{UserID: u, Domain: domain, Reason: reason, RefType: "ticket", RefID: ids.NewULID(), VerdictSeq: seqFor(reason)}
	}
	out := applyTx(t, pool, steps, ch(ReasonBountyAccepted, "health"), ch(ReasonReviewAgreed, "health"), ch(ReasonReviewAgreed, "finance"))
	assert.Equal(t, []int64{5, 7, 2}, []int64{out[0].Score, out[1].Score, out[2].Score})

	score, n, sum := repState(t, pool, u, "health")
	assert.Equal(t, []int64{7, 2, 7}, []int64{score, n, sum}, "health: 5 + 2")
	score, _, _ = repState(t, pool, u, "finance")
	assert.Equal(t, int64(2), score, "each domain on its own")
	score, _, _ = repState(t, pool, u, "technology")
	assert.Equal(t, int64(-1), score, "an untouched domain has no row (= 0)")

	// −10 at 7 stops at 0 and records −7; −10 at 0 records 0; the score is still the sum of the events.
	out = applyTx(t, pool, steps, ch(ReasonPenaltyFakeEvidence, "health"), ch(ReasonPenaltyPrivacyLeak, "health"))
	assert.Equal(t, []int64{-7, 0}, []int64{out[0].Delta, out[1].Delta})
	score, n, sum = repState(t, pool, u, "health")
	assert.Equal(t, []int64{0, 4, 0}, []int64{score, n, sum})
	out = applyTx(t, pool, steps, ch(ReasonReviewDisagreed, "health"), ch(ReasonOverturnEvidenceAuthor, "health"))
	assert.Equal(t, int64(3), out[1].Score)
	score, _, sum = repState(t, pool, u, "health")
	assert.Equal(t, []int64{3, 3}, []int64{score, sum})

	// getMe shows it (the read side of the same row).
	reps, err := accountdb.New(pool).ListReputation(context.Background(), u)
	require.NoError(t, err)
	got := map[string]int32{}
	for _, r := range reps {
		got[r.Domain] = r.Score
	}
	assert.Equal(t, map[string]int32{"health": 3, "finance": 2}, got)
}

func TestFR_RV_7_Replay_SameChangeCountsOnce_Integration(t *testing.T) {
	pool := testenv.PG(t)
	u := testenv.NewUser(t, pool, "human")
	claim := ids.NewULID()
	seq1, seq2 := int32(1), int32(2)
	c := ReputationChange{UserID: u, Domain: "politics", Reason: ReasonEvidenceSupportedVerdict, RefType: "claim", RefID: claim, VerdictSeq: &seq1}
	first := applyTx(t, pool, seededSteps, c)
	again := applyTx(t, pool, seededSteps, c)
	require.True(t, first[0].Applied)
	assert.False(t, again[0].Applied, "replay: nothing written")
	assert.Equal(t, first[0].Score, again[0].Score, "replay: same result")
	score, n, _ := repState(t, pool, u, "politics")
	assert.Equal(t, []int64{3, 1}, []int64{score, n})

	c.VerdictSeq = &seq2 // a new verdict round (§3 C6) is a new event; the old one stays
	next := applyTx(t, pool, seededSteps, c)
	assert.True(t, next[0].Applied)
	score, n, _ = repState(t, pool, u, "politics")
	assert.Equal(t, []int64{6, 2}, []int64{score, n})
}

func TestFR_RV_6_EventsAreAppendOnly_Integration(t *testing.T) {
	pool := testenv.PG(t)
	u := testenv.NewUser(t, pool, "human")
	applyTx(t, pool, seededSteps, ReputationChange{UserID: u, Domain: "other", Reason: ReasonReviewAgreed, RefType: "review_vote", RefID: ids.NewULID(), VerdictSeq: seqFor(ReasonReviewAgreed)})
	ctx := context.Background()
	_, err := pool.Exec(ctx, `UPDATE reputation_events SET delta = 100 WHERE user_id = $1`, u)
	assert.True(t, db.HasCode(err, db.CodeRestrict), "UPDATE refused: %v", err)
	_, err = pool.Exec(ctx, `DELETE FROM reputation_events WHERE user_id = $1`, u)
	assert.True(t, db.HasCode(err, db.CodeRestrict), "DELETE refused: %v", err)
}

// TestFR_RV_7_Concurrent_ExactlyOnce_Integration: 12 requests on a pool of 2 connections (AGENTS.md §8). The same
// change 12 times counts once; 12 different changes for two users given in opposite orders all count, no deadlock.
func TestFR_RV_7_Concurrent_ExactlyOnce_Integration(t *testing.T) {
	base := testenv.PG(t)
	cfg := base.Config().Copy()
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	u1, u2 := testenv.NewUser(t, base, "human"), testenv.NewUser(t, base, "human")
	same := ReputationChange{UserID: u1, Domain: "education", Reason: ReasonBountyAccepted, RefType: "bounty", RefID: ids.NewULID()}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 24)
	applied := make(chan bool, 12)
	for i := 0; i < 12; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			errs <- db.InTx(ctx, pool, func(tx pgx.Tx) error {
				out, err := ApplyReputation(ctx, tx, seededSteps, time.Now(), []ReputationChange{same})
				if err == nil {
					applied <- out[0].Applied
				}
				return err
			})
		}()
		go func(i int) {
			defer wg.Done()
			a := ReputationChange{UserID: u1, Domain: "culture_sports", Reason: ReasonReviewAgreed, RefType: "review_vote", RefID: ids.NewULID(), VerdictSeq: seqFor(ReasonReviewAgreed)}
			b := ReputationChange{UserID: u2, Domain: "culture_sports", Reason: ReasonReviewAgreed, RefType: "review_vote", RefID: ids.NewULID(), VerdictSeq: seqFor(ReasonReviewAgreed)}
			changes := []ReputationChange{a, b}
			if i%2 == 1 {
				changes = []ReputationChange{b, a}
			}
			errs <- db.InTx(ctx, pool, func(tx pgx.Tx) error {
				_, err := ApplyReputation(ctx, tx, seededSteps, time.Now(), changes)
				return err
			})
		}(i)
	}
	wg.Wait()
	close(errs)
	close(applied)
	for err := range errs {
		require.NoError(t, err)
	}
	winners := 0
	for a := range applied {
		if a {
			winners++
		}
	}
	assert.Equal(t, 1, winners, "exactly one request applies the same change")
	score, n, _ := repState(t, base, u1, "education")
	assert.Equal(t, []int64{5, 1}, []int64{score, n})
	for _, u := range []string{u1, u2} {
		score, n, sum := repState(t, base, u, "culture_sports")
		assert.Equal(t, []int64{24, 12, 24}, []int64{score, n, sum}, "12 × +2 for %s", u)
	}
}

// fakeTakers answers AcceptedTaker from a map and counts the calls.
type fakeTakers struct {
	mu    sync.Mutex
	m     map[string][2]string
	calls int
}

func (f *fakeTakers) AcceptedTaker(_ context.Context, _ pgx.Tx, bountyID string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	v, ok := f.m[bountyID]
	if !ok {
		return "", "", ErrBountyNotFound
	}
	return v[0], v[1], nil
}

func statusEvent(eventID, bountyID, to, reason string) kafka.Record {
	return kafka.Record{Value: []byte(fmt.Sprintf(`{"event_id":%q,"event_type":"bounty.status_changed","event_version":1,`+
		`"aggregate_type":"bounty","aggregate_id":%q,"payload":{"bounty_id":%q,"from_status":"pending_acceptance",`+
		`"to_status":%q,"reason":%q,"actor_type":"system"}}`, eventID, bountyID, bountyID, to, reason))}
}

func TestFR_RV_7_BountyAccepted_PlusFiveOnce_Integration(t *testing.T) {
	pool := testenv.PG(t)
	taker := testenv.NewUser(t, pool, "human")
	b1, b2, b3 := ids.NewULID(), ids.NewULID(), ids.NewULID()
	tk := &fakeTakers{m: map[string][2]string{b1: {taker, "health"}, b2: {taker, "health"}, b3: {taker, "finance"}}}
	group := "reputation-bounty-test-" + ids.NewULID() // own group: the shared namespace DB has other runs' rows
	h := &BountyAcceptedHandler{DB: pool, Params: params.New(pool, clock.Real{}), Takers: tk, Clock: clock.Real{}, Group: group}
	ctx := context.Background()

	e1 := uuid.NewString()
	require.NoError(t, h.Handle(ctx, statusEvent(e1, b1, "completed", "accepted")))
	require.NoError(t, h.Handle(ctx, statusEvent(e1, b1, "completed", "accepted")))               // redelivered
	require.NoError(t, h.Handle(ctx, statusEvent(uuid.NewString(), b1, "completed", "accepted"))) // same bounty, new event id
	require.NoError(t, h.Handle(ctx, statusEvent(uuid.NewString(), b2, "completed", "auto_accepted")))
	require.NoError(t, h.Handle(ctx, statusEvent(uuid.NewString(), b3, "completed", "arbitrated")))
	require.NoError(t, h.Handle(ctx, statusEvent(uuid.NewString(), b3, "completed", "mediated"))) // not an acceptance
	assert.Equal(t, 4, tk.calls, "the redelivered event id was not looked at again")

	score, n, _ := repState(t, pool, taker, "health")
	assert.Equal(t, []int64{10, 2}, []int64{score, n}, "b1 once, b2 once")
	score, n, _ = repState(t, pool, taker, "finance")
	assert.Equal(t, []int64{5, 1}, []int64{score, n})

	err := h.Handle(ctx, statusEvent(uuid.NewString(), ids.NewULID(), "completed", "accepted"))
	assert.True(t, kafka.IsPermanent(err), "an unknown bounty is dead-lettered, not retried")
}
