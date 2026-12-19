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

// Property-style concurrency test (docs/conventions.md §11): many goroutines post random publish / refund / settle /
// release postings over a small set of users, including replays of the same keys. Afterwards the global ledger
// invariants hold, no user account is negative, and each bounty key was posted at most once.
func TestFR_AC_3_ConcurrentPostingsKeepInvariants(t *testing.T) {
	h := newHarness(t)
	users := make([]string, 6)
	for i := range users {
		users[i] = h.user()
		h.fund(users[i], 30) // 300 points each
	}
	type bounty struct{ id, poster, taker string }
	bounties := make([]bounty, 40)
	for i := range bounties {
		p := users[i%len(users)]
		bounties[i] = bounty{id: ids.NewULID(), poster: p, taker: users[(i+1)%len(users)]}
	}
	rng := rand.New(rand.NewSource(42))
	var jobs []Posting
	for _, b := range bounties {
		reward := int64(10 + rng.Intn(90))
		hold := CompensationHold(reward, 20)
		jobs = append(jobs, PublishPosting(b.id, b.poster, reward, 1, hold), PublishPosting(b.id, b.poster, reward, 1, hold))
		if rng.Intn(2) == 0 {
			jobs = append(jobs, SettlePosting(b.id, b.poster, b.taker, reward))
		} else {
			jobs = append(jobs, RefundPosting(b.id, b.poster, reward))
		}
		rel, _ := ReleasePosting(b.id, b.poster, hold)
		jobs = append(jobs, rel)
	}
	rng.Shuffle(len(jobs), func(i, j int) { jobs[i], jobs[j] = jobs[j], jobs[i] })

	var wg sync.WaitGroup
	ch := make(chan Posting)
	var mu sync.Mutex
	unexpected := []error{}
	for w := 0; w < 16; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range ch {
				_, err := h.post(p)
				var ins *InsufficientFundsError
				// a settle/refund/release that runs before its publish lacks frozen funds: expected, nothing written
				if err != nil && !errors.As(err, &ins) {
					mu.Lock()
					unexpected = append(unexpected, err)
					mu.Unlock()
				}
			}
		}()
	}
	for _, p := range jobs {
		ch <- p
	}
	close(ch)
	wg.Wait()
	require.Empty(t, unexpected)
	requireLedgerInvariants(t, h.pool)
	for _, b := range bounties {
		require.LessOrEqual(t, h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key=$1`, "bounty:"+b.id+":publish"), int64(1))
	}
	var users0 int64
	for _, u := range users {
		users0 += h.balance(u, KindAvailable) + h.balance(u, KindFrozen)
	}
	keys := make([]string, 0, len(bounties))
	for _, b := range bounties {
		keys = append(keys, "bounty:"+b.id+":publish")
	}
	fees := h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key = ANY($1)`, keys)
	require.EqualValues(t, int64(len(users))*300-fees, users0, "user points = top-ups − fees consumed")
}

func firstTxn(t *testing.T, h *harness, key string) string {
	t.Helper()
	var id string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT id FROM ledger_txns WHERE biz_key=$1`, key).Scan(&id))
	return id
}
