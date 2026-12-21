//go:build integration

package bounty

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
)

// applyIn locks bounty id and applies trigger t in its own transaction.
func (h *harness) applyIn(svc *Service, id string, t Trigger, actor *string) error {
	return db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		b, err := lockForTransition(context.Background(), tx, id)
		if err != nil {
			return err
		}
		_, err = svc.ApplyWith(context.Background(), tx, b, t, actor, h.clk.Now(), testEffects)
		return err
	})
}

// pendingAcceptance publishes a human bounty of poster and moves it to pending_acceptance with taker (money stays
// frozen as published, which is what a live bounty holds).
func (h *harness) pendingAcceptance(poster, taker string, reward int64) string {
	h.t.Helper()
	id := h.published(poster, reward)
	_, err := h.pool.Exec(context.Background(),
		`UPDATE bounties SET status='pending_acceptance', taker_id=$2 WHERE id=$1`, id, taker)
	require.NoError(h.t, err)
	return id
}

// B10 touches three accounts in two postings (P-SETTLE: poster.frozen → taker.available; P-RELEASE: poster.frozen →
// poster.available). Two users who are each other's poster and taker accept at the same time: with locks taken
// posting by posting, one transaction would hold T.available and wait for P.available while the other does the
// reverse (40P01). PostAll locks the union in ascending id order first, so every round finishes.
func TestFR_BT_2_SettleRoleSwapNoDeadlock_Integration(t *testing.T) {
	h := newHarness(t)
	for round := 0; round < 20; round++ {
		a, b := h.user(), h.user()
		h.fund(a, 1000)
		h.fund(b, 1000)
		x := h.pendingAcceptance(a, b, 100) // a posts, b takes
		y := h.pendingAcceptance(b, a, 100) // b posts, a takes

		var wg sync.WaitGroup
		errs := make([]error, 2)
		start := make(chan struct{})
		for i, job := range []struct {
			id     string
			poster string
		}{{x, a}, {y, b}} {
			wg.Add(1)
			go func(i int, id, poster string) {
				defer wg.Done()
				<-start
				errs[i] = h.applyIn(h.svc, id, TrigAccept, &poster)
			}(i, job.id, job.poster)
		}
		close(start)
		wg.Wait()
		require.NoError(t, errs[0], "round %d", round)
		require.NoError(t, errs[1], "round %d", round)
		// each paid 1 fee and 100 reward, and received 100 reward: 999 each, nothing frozen.
		for _, u := range []string{a, b} {
			assert.Equal(t, int64(999), h.balance(u, ledger.KindAvailable))
			assert.Zero(t, h.balance(u, ledger.KindFrozen))
		}
	}
	requireLedgerInvariants(t, h.pool)
}

// failingPoster fails every multi-posting step after the bounty row was already updated in Apply.
type failingPoster struct{ ledger.Poster }

var errInjected = errors.New("injected posting failure")

func (failingPoster) PostAll(context.Context, pgx.Tx, []ledger.Posting) ([]ledger.Result, error) {
	return nil, errInjected
}

// Apply runs in a savepoint: when a posting fails after the UPDATE and the event row were written, and the caller
// ignores the error and commits (a batch scan that logs and moves on), nothing of the transition is left behind:
// no terminal row with frozen money, no event, no outbox row.
func TestFR_BT_2_ApplyFailureWritesNothing_Integration(t *testing.T) {
	h := newHarness(t)
	poster := h.user()
	h.fund(poster, 1000)
	id := h.published(poster, 100)
	before := h.snap(id, poster)

	broken := *h.svc
	broken.Poster = failingPoster{h.svc.Poster}
	err := db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		b, err := lockForTransition(context.Background(), tx, id)
		if err != nil {
			return err
		}
		_, aerr := broken.Apply(context.Background(), tx, b, TrigCancel, &poster, h.clk.Now())
		require.ErrorIs(t, aerr, errInjected)
		return nil // commit anyway
	})
	require.NoError(t, err)
	assert.Equal(t, before, h.snap(id, poster), "the savepoint rolled the transition back")

	// the bounty is still open and can be cancelled normally.
	require.NoError(t, h.applyIn(h.svc, id, TrigCancel, &poster))
	assert.Equal(t, int64(999), h.balance(poster, ledger.KindAvailable))
	requireLedgerInvariants(t, h.pool)
}
