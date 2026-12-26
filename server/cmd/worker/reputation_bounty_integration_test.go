//go:build integration

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// bountyStatusRecord is a bounty.status_changed envelope as module bounty writes it.
func bountyStatusRecord(eventID, bountyID, to, reason string) kafka.Record {
	return kafka.Record{Topic: "bounty.events", Value: []byte(fmt.Sprintf(`{"event_id":%q,"event_type":"bounty.status_changed",`+
		`"event_version":1,"aggregate_type":"bounty","aggregate_id":%q,"payload":{"bounty_id":%q,`+
		`"from_status":"pending_acceptance","to_status":%q,"reason":%q,"actor_type":"system"}}`,
		eventID, bountyID, bountyID, to, reason))}
}

// takerReputation is (score, number of bounty_accepted events) of user in domain; score -1 when there is no row.
func takerReputation(t *testing.T, pool *pgxpool.Pool, user, domain string) (score, events int64) {
	t.Helper()
	ctx := context.Background()
	err := pool.QueryRow(ctx, `SELECT score FROM user_domain_reputation WHERE user_id=$1 AND domain=$2::text`, user, domain).Scan(&score)
	if errors.Is(err, pgx.ErrNoRows) {
		score = -1
	} else {
		require.NoError(t, err)
	}
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM reputation_events WHERE user_id=$1 AND domain=$2::text
		AND reason='bounty_accepted'`, user, domain).Scan(&events))
	return score, events
}

// bountyTaker reads the taker of a bounty written by awaitingPrecheck.
func bountyTaker(t *testing.T, pool *pgxpool.Pool, bountyID string) string {
	t.Helper()
	var taker string
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT taker_id FROM bounties WHERE id=$1`, bountyID).Scan(&taker))
	return taker
}

// openBounty writes a mode=human bounty in `open` without a taker, money included (P-PUBLISH), like awaitingPrecheck.
func openBounty(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	const reward, fee, hold = 100, 1, 20
	ctx := context.Background()
	poster := testenv.NewUser(t, pool, "human")
	claimID := testenv.NewClaim(t, pool, poster, false).ID
	bountyID := ids.NewULID()
	p := ledger.NewPoster(clock.Real{}, outbox.ProducerServer)
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO bounties (id, claim_id, poster_id, mode, reward, fee,
			compensation_hold, hold_state, acceptance_criteria, status, deadline)
			VALUES ($1, $2, $3, 'human', $4, $5, $6, 'held', '请提供原始报道的链接和发布时间', 'open', now() + interval '2 days')`,
			bountyID, claimID, poster, reward, fee, hold); err != nil {
			return err
		}
		if _, err := p.Post(ctx, tx, ledger.TopupPosting(ids.NewULID(), poster, reward+fee+hold)); err != nil {
			return err
		}
		_, err := p.Post(ctx, tx, ledger.PublishPosting(bountyID, poster, reward, fee, hold))
		return err
	}))
	return bountyID
}

// TestFR_RV_7_BountyAcceptedProductionWiring_Integration: the handler the worker registers, with the real
// adapters.BountyTakers on module bounty's and module claim's tables (CI-B-016 (2)): an acceptance gives the taker +5
// in the claim's domain once, also when redelivered or reported again under another event id; mediated gives nothing;
// an unknown bounty and a bounty without a taker are dead-lettered (Permanent), not retried.
func TestFR_RV_7_BountyAcceptedProductionWiring_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	h := newReputationBountyHandler(Deps{Pool: pool, Log: quietLog}, clock.Real{})
	require.Equal(t, account.GroupReputationBounty, "reputation-bounty")

	b, _ := awaitingPrecheck(t, pool) // testenv.NewClaim's domain is health
	taker := bountyTaker(t, pool, b)
	score, n := takerReputation(t, pool, taker, "health")
	require.Equal(t, []int64{-1, 0}, []int64{score, n})

	e1 := uuid.NewString()
	require.NoError(t, h.Handle(ctx, bountyStatusRecord(e1, b, "completed", "accepted")))
	require.NoError(t, h.Handle(ctx, bountyStatusRecord(e1, b, "completed", "accepted")))                 // redelivered
	require.NoError(t, h.Handle(ctx, bountyStatusRecord(uuid.NewString(), b, "completed", "arbitrated"))) // same bounty again
	require.NoError(t, h.Handle(ctx, bountyStatusRecord(uuid.NewString(), b, "completed", "mediated")))
	score, n = takerReputation(t, pool, taker, "health")
	assert.Equal(t, []int64{5, 1}, []int64{score, n}, "+5 once in the claim's domain")

	b2, _ := awaitingPrecheck(t, pool)
	require.NoError(t, h.Handle(ctx, bountyStatusRecord(uuid.NewString(), b2, "completed", "mediated")))
	require.NoError(t, h.Handle(ctx, bountyStatusRecord(uuid.NewString(), b2, "completed", "forced")))
	score, _ = takerReputation(t, pool, bountyTaker(t, pool, b2), "health")
	assert.EqualValues(t, -1, score, "mediated and forced are not an acceptance")

	// CI-B-016 (4): an AI taker gets the reputation too, once. The bounty is a consistent one by a human taker; only
	// the taker read by the adapter is moved to an AI account (the submission keeps its own taker_id column).
	b3, _ := awaitingPrecheck(t, pool)
	aiTaker := testenv.NewUser(t, pool, "ai")
	_, err := pool.Exec(ctx, `UPDATE bounties SET taker_id = $2 WHERE id = $1`, b3, aiTaker)
	require.NoError(t, err)
	e3 := uuid.NewString()
	require.NoError(t, h.Handle(ctx, bountyStatusRecord(e3, b3, "completed", "auto_accepted")))
	require.NoError(t, h.Handle(ctx, bountyStatusRecord(e3, b3, "completed", "auto_accepted")))
	score, n = takerReputation(t, pool, aiTaker, "health")
	assert.Equal(t, []int64{5, 1}, []int64{score, n}, "the AI taker gets +5 once")

	err = h.Handle(ctx, bountyStatusRecord(uuid.NewString(), ids.NewULID(), "completed", "accepted"))
	assert.True(t, kafka.IsPermanent(err), "unknown bounty: %v", err)
	err = h.Handle(ctx, bountyStatusRecord(uuid.NewString(), openBounty(t, pool), "completed", "accepted"))
	assert.True(t, kafka.IsPermanent(err), "a bounty without a taker: %v", err)
	_, infra := kafka.Infrastructure(err)
	assert.False(t, infra)
}

// TestFR_RV_7_BountyTakersAdapter_Integration: AcceptedTaker returns the taker and the claim's domain on the
// caller's transaction; an unknown or malformed id is account.ErrBountyNotFound; no taker is "".
func TestFR_RV_7_BountyTakersAdapter_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	b, _ := awaitingPrecheck(t, pool)
	open := openBounty(t, pool)
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		taker, domain, err := adapters.BountyTakers{}.AcceptedTaker(ctx, tx, b)
		require.NoError(t, err)
		assert.Equal(t, bountyTaker(t, pool, b), taker)
		assert.Equal(t, "health", domain)

		taker, domain, err = adapters.BountyTakers{}.AcceptedTaker(ctx, tx, open)
		require.NoError(t, err)
		assert.Empty(t, taker)
		assert.Empty(t, domain)

		for _, id := range []string{ids.NewULID(), "not-a-ulid"} {
			_, _, err = adapters.BountyTakers{}.AcceptedTaker(ctx, tx, id)
			assert.ErrorIs(t, err, account.ErrBountyNotFound, id)
		}
		return nil
	}))
}

// AGENTS.md §8: on a pool of 2 connections, the same acceptance handled 12 times at once and 12 different events of
// one accepted bounty at once: no deadlock, the taker gets +5 exactly once.
func TestFR_RV_7_BountyAcceptedPoolOfTwoTwelveConcurrent_Integration(t *testing.T) {
	testenv.PG(t)
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = 2
	small, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(small.Close)
	h := newReputationBountyHandler(Deps{Pool: small, Log: quietLog}, clock.Real{})
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	run := func(recs []kafka.Record) {
		var wg sync.WaitGroup
		for _, rec := range recs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				assert.NoError(t, h.Handle(ctx, rec))
			}()
		}
		wg.Wait()
		require.NoError(t, ctx.Err())
	}

	b, _ := awaitingPrecheck(t, small)
	same := make([]kafka.Record, 12)
	e := uuid.NewString()
	for i := range same {
		same[i] = bountyStatusRecord(e, b, "completed", "accepted")
	}
	run(same)
	score, n := takerReputation(t, small, bountyTaker(t, small, b), "health")
	assert.Equal(t, []int64{5, 1}, []int64{score, n})

	b2, _ := awaitingPrecheck(t, small)
	distinct := make([]kafka.Record, 12)
	for i := range distinct {
		distinct[i] = bountyStatusRecord(uuid.NewString(), b2, "completed", "auto_accepted")
	}
	run(distinct)
	score, n = takerReputation(t, small, bountyTaker(t, small, b2), "health")
	assert.Equal(t, []int64{5, 1}, []int64{score, n})
}
