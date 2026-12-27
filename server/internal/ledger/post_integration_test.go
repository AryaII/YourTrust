//go:build integration

package ledger

import (
	"context"
	"errors"
	"math/rand"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

func (h *harness) post(p Posting) (Result, error) {
	var res Result
	err := db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		var err error
		res, err = h.svc.Poster.Post(context.Background(), tx, p)
		return err
	})
	return res, err
}

type snapshot struct{ avail, frozen, entries int64 }

// snap records the balances of users and the number of entries written to any of their accounts.
func (h *harness) snap(users ...string) []snapshot {
	out := make([]snapshot, 0, len(users))
	for _, u := range users {
		out = append(out, snapshot{
			avail: h.balance(u, KindAvailable), frozen: h.balance(u, KindFrozen),
			entries: h.count(`SELECT count(*) FROM ledger_entries e JOIN ledger_accounts a ON a.id = e.account_id
				WHERE a.owner_type = 'user' AND a.owner_id = $1`, u),
		})
	}
	return out
}

// replayChangesNothing posts p twice: the second call reports Replayed, returns the first txn id and changes no
// balance, entry or outbox row.
func replayChangesNothing(t *testing.T, h *harness, p Posting, users ...string) {
	t.Helper()
	first, err := h.post(p)
	require.NoError(t, err)
	require.False(t, first.Replayed)
	before := h.snap(users...)
	outboxBefore := h.count(`SELECT count(*) FROM outbox_events WHERE event_type='ledger.posted' AND partition_key=$1`, p.RefID)
	for i := 0; i < 3; i++ {
		again, err := h.post(p)
		require.NoError(t, err)
		require.True(t, again.Replayed)
		require.Equal(t, first.TxnID, again.TxnID)
	}
	require.Equal(t, before, h.snap(users...), "replay of %s changed a balance", p.Key)
	require.Equal(t, outboxBefore, h.count(`SELECT count(*) FROM outbox_events WHERE event_type='ledger.posted' AND partition_key=$1`, p.RefID))
	require.EqualValues(t, 1, h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key=$1`, p.Key))
}

func TestFR_AC_3_PostingReplay_PTopup(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	replayChangesNothing(t, h, TopupPosting(ids.NewULID(), u, 700), u)
	require.EqualValues(t, 700, h.balance(u, KindAvailable))
	requireLedgerInvariants(t, h.pool)
}

func TestFR_AC_3_PostingReplay_PPublish(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	h.fund(u, 13) // 130 points ≥ 121 (fixture: reward 100 human needs 121)
	b := ids.NewULID()
	replayChangesNothing(t, h, PublishPosting(b, u, 100, 1, CompensationHold(100, 20)), u)
	require.EqualValues(t, 9, h.balance(u, KindAvailable))
	require.EqualValues(t, 120, h.balance(u, KindFrozen))
	env := h.outboxEnvelope("ledger.posted", firstTxn(t, h, "bounty:"+b+":publish"))
	require.Equal(t, "ledger_txn", env.AggregateType)
	require.Len(t, env.Payload.(map[string]any)["entries"], 6, "3 legs × (debit + credit)")
	requireLedgerInvariants(t, h.pool)
}

func TestFR_AC_3_PostingReplay_PSettle(t *testing.T) {
	h := newHarness(t)
	poster, taker := h.user(), h.user()
	h.fund(poster, 13)
	b := ids.NewULID()
	_, err := h.post(PublishPosting(b, poster, 100, 1, 20))
	require.NoError(t, err)
	replayChangesNothing(t, h, SettlePosting(b, poster, taker, 100), poster, taker)
	require.EqualValues(t, 100, h.balance(taker, KindAvailable))
	require.EqualValues(t, 20, h.balance(poster, KindFrozen), "hold stays until P-RELEASE")
	requireLedgerInvariants(t, h.pool)
}

func TestFR_AC_3_PostingReplay_PRefund(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	h.fund(u, 13)
	b := ids.NewULID()
	_, err := h.post(PublishPosting(b, u, 100, 1, 20))
	require.NoError(t, err)
	replayChangesNothing(t, h, RefundPosting(b, u, 100), u)
	require.EqualValues(t, 109, h.balance(u, KindAvailable), "130 − 1 fee − 20 hold still frozen")
	requireLedgerInvariants(t, h.pool)
}

func TestFR_AC_3_PostingReplay_PRelease(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	h.fund(u, 13)
	b := ids.NewULID()
	_, err := h.post(PublishPosting(b, u, 100, 1, 20))
	require.NoError(t, err)
	_, err = h.post(RefundPosting(b, u, 100))
	require.NoError(t, err)
	rel, ok := ReleasePosting(b, u, 20)
	require.True(t, ok)
	replayChangesNothing(t, h, rel, u)
	require.EqualValues(t, 129, h.balance(u, KindAvailable), "only the 1-point fee is gone")
	require.Zero(t, h.balance(u, KindFrozen))
	requireLedgerInvariants(t, h.pool)
}

// FR-AR-5: B14's postings, P-SETTLE then P-COMPENSATE, replayed with the same key change no balance. Reward 200, hold
// 40 = taker 20 + 3 arbitrators × 6 + platform 2 (conventions §3); the poster ends with nothing frozen.
func TestFR_AR_5_PostingReplay_PCompensate(t *testing.T) {
	h := newHarness(t)
	poster, taker := h.user(), h.user()
	arbs := [3]string{h.user(), h.user(), h.user()}
	h.fund(poster, 25) // 250 ≥ 200 + 1 + 40
	b := ids.NewULID()
	_, err := h.post(PublishPosting(b, poster, 200, 1, 40))
	require.NoError(t, err)
	_, err = h.post(SettlePosting(b, poster, taker, 200))
	require.NoError(t, err)
	split, err := CompensationShares(200, 40, 10, 9)
	require.NoError(t, err)
	replayChangesNothing(t, h, CompensatePosting(b, poster, taker, arbs, split), poster, taker, arbs[0], arbs[1], arbs[2])
	require.Zero(t, h.balance(poster, KindFrozen))
	require.EqualValues(t, 250-201-40, h.balance(poster, KindAvailable))
	require.EqualValues(t, 220, h.balance(taker, KindAvailable))
	for _, a := range arbs {
		require.EqualValues(t, 6, h.balance(a, KindAvailable))
	}
	requireLedgerInvariants(t, h.pool)
}

// A posting that would overdraw a user writes nothing (the transaction rolls back, key included), and the
// same key can be posted once funds exist.
func TestFR_AC_3_InsufficientFundsWritesNothing(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	h.fund(u, 12) // 120 < 121
	b := ids.NewULID()
	before := h.snap(u)
	_, err := h.post(PublishPosting(b, u, 100, 1, 20))
	var ins *InsufficientFundsError
	require.True(t, errors.As(err, &ins), "got %v", err)
	require.EqualValues(t, 120, ins.Balance)
	require.EqualValues(t, 121, ins.Required)
	require.Equal(t, before, h.snap(u))
	require.Zero(t, h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key=$1`, "bounty:"+b+":publish"))

	h.fund(u, 10)
	res, err := h.post(PublishPosting(b, u, 100, 1, 20))
	require.NoError(t, err)
	require.False(t, res.Replayed)
	requireLedgerInvariants(t, h.pool)
}

// The same key with a different business reference is a programming error, never a silent replay.
func TestFR_AC_3_PostingKeyReusedForOtherRefFails(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	order := ids.NewULID()
	_, err := h.post(TopupPosting(order, u, 10))
	require.NoError(t, err)
	p := TopupPosting(order, u, 10)
	p.RefID = ids.NewULID()
	_, err = h.post(p)
	require.Error(t, err)
}

// Property-style concurrency test (docs/conventions.md §11). 40 bounty lifecycles over 6 users run concurrently
// (16 workers); inside a lifecycle the steps keep their real order (publish → settle or refund → hold release), and
// every step is sent twice at the same moment to race the replay path. Only a publish may fail, and only with
// InsufficientFunds (then that bounty stops). Afterwards: at least one lifecycle ran, every started key was posted
// exactly once, nothing stays frozen, user points = top-ups − fees, and the global invariants hold.
func TestFR_AC_3_ConcurrentPostingsKeepInvariants(t *testing.T) {
	h := newHarness(t)
	users := make([]string, 6)
	for i := range users {
		users[i] = h.user()
		h.fund(users[i], 30) // 300 points each
	}
	type lifecycle struct {
		id    string
		steps []Posting
	}
	rng := rand.New(rand.NewSource(42))
	lcs := make([]lifecycle, 40)
	for i := range lcs {
		id, poster, taker := ids.NewULID(), users[i%len(users)], users[(i+1)%len(users)]
		reward := int64(10 + rng.Intn(90))
		hold := CompensationHold(reward, 20)
		end := RefundPosting(id, poster, reward)
		if rng.Intn(2) == 0 {
			end = SettlePosting(id, poster, taker, reward)
		}
		rel, _ := ReleasePosting(id, poster, hold)
		lcs[i] = lifecycle{id: id, steps: []Posting{PublishPosting(id, poster, reward, 1, hold), end, rel}}
	}

	var mu sync.Mutex
	var unexpected []error
	published := map[string]bool{}
	var wg sync.WaitGroup
	ch := make(chan lifecycle)
	for w := 0; w < 16; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for lc := range ch {
				for n, step := range lc.steps {
					errs := make([]error, 2)
					var pair sync.WaitGroup
					for k := range errs {
						pair.Add(1)
						go func(k int) { defer pair.Done(); _, errs[k] = h.post(step) }(k)
					}
					pair.Wait()
					// On publish, either copy may be refused for lack of funds; the two copies can see different
					// balances (the refused one rolls back, other lifecycles of the same poster release funds, then
					// the waiting copy succeeds). The bounty started if any copy succeeded.
					started := n != 0
					mu.Lock()
					for _, err := range errs {
						var ins *InsufficientFundsError
						switch {
						case err == nil:
							started = true
						case n == 0 && errors.As(err, &ins):
						default:
							unexpected = append(unexpected, err)
						}
					}
					if n == 0 && started {
						published[lc.id] = true
					}
					mu.Unlock()
					if !started {
						break // publish refused: nothing written, the bounty never started
					}
				}
			}
		}()
	}
	for _, lc := range lcs {
		ch <- lc
	}
	close(ch)
	wg.Wait()

	require.Empty(t, unexpected)
	require.NotEmpty(t, published, "at least one lifecycle must have run")
	var fees int64
	for _, lc := range lcs {
		want := int64(0)
		if published[lc.id] {
			want, fees = 1, fees+1
		}
		for _, step := range lc.steps {
			require.Equal(t, want, h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key=$1`, step.Key), step.Key)
		}
	}
	var total int64
	for _, u := range users {
		require.Zero(t, h.balance(u, KindFrozen), "every lifecycle ended, nothing may stay frozen")
		total += h.balance(u, KindAvailable)
	}
	require.Equal(t, int64(len(users))*300-fees, total, "user points = top-ups − fees consumed")
	requireLedgerInvariants(t, h.pool)
}

// Review finding 1: a caller that ignores Post's error and commits must not leave a ledger_txns row behind (the
// savepoint inside Post is rolled back), so the same key still posts once funds exist.
func TestFR_AC_3_FailedPostingLeavesNoTxnEvenIfCallerCommits(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	p := PublishPosting(ids.NewULID(), u, 100, 1, 20)
	err := db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		_, perr := h.svc.Poster.Post(context.Background(), tx, p)
		var ins *InsufficientFundsError
		require.True(t, errors.As(perr, &ins), "got %v", perr)
		return nil // swallow the error and commit
	})
	require.NoError(t, err)
	require.Zero(t, h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key=$1`, p.Key))

	h.fund(u, 13)
	res, err := h.post(p)
	require.NoError(t, err)
	require.False(t, res.Replayed, "the key was never used")
	require.EqualValues(t, 120, h.balance(u, KindFrozen))
}

// Review finding 2: the same key with other amounts or another counterparty is a programming error, not a replay.
func TestFR_AC_3_PostingKeyReusedWithOtherAmountFails(t *testing.T) {
	h := newHarness(t)
	poster, taker, other := h.user(), h.user(), h.user()
	h.fund(poster, 30)
	b := ids.NewULID()
	_, err := h.post(PublishPosting(b, poster, 200, 1, 40))
	require.NoError(t, err)
	_, err = h.post(SettlePosting(b, poster, taker, 150))
	require.NoError(t, err)
	_, err = h.post(SettlePosting(b, poster, taker, 200))
	require.ErrorContains(t, err, "stored entries differ")
	_, err = h.post(SettlePosting(b, poster, other, 150))
	require.ErrorContains(t, err, "stored entries differ")
	require.EqualValues(t, 150, h.balance(taker, KindAvailable))
	require.Zero(t, h.balance(other, KindAvailable))
}

func firstTxn(t *testing.T, h *harness, key string) string {
	t.Helper()
	var id string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT id FROM ledger_txns WHERE biz_key=$1`, key).Scan(&id))
	return id
}
