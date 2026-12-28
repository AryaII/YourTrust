//go:build integration

package bounty

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// published publishes a mode=human bounty of reward for poster through the API and returns its id.
func (h *harness) published(poster string, reward int64) string {
	h.t.Helper()
	w := h.publish(poster, h.req(h.newClaim(false), reward))
	require.Equal(h.t, http.StatusCreated, w.Code, w.Body.String())
	return decode[oapi.BountyDetail](h.t, w).Bounty.Id
}

// publishedAI writes a mode=ai bounty the way B1 would (row, P-PUBLISH without hold), without going through the API
// (it was written while the API still refused mode=ai; publishedAIAPI in verify_integration_test.go publishes one).
func (h *harness) publishedAI(poster string, reward int64) string {
	h.t.Helper()
	claim := h.newClaim(false)
	var id string
	require.NoError(h.t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		b, err := bountydb.New(tx).InsertBounty(context.Background(), bountydb.InsertBountyParams{
			ID: ids.NewULID(), ClaimID: claim, PosterID: poster, Mode: ModeAI, Reward: reward, Fee: 1,
			CompensationHold: 0, HoldState: HoldNone, AcceptanceCriteria: "需要提供原始出处链接和截图",
			Deadline: h.clk.Now().Add(48 * time.Hour), Now: h.clk.Now(),
		})
		if err != nil {
			return err
		}
		id = b.ID
		_, err = h.svc.Poster.Post(context.Background(), tx, ledger.PublishPosting(b.ID, poster, reward, 1, 0))
		return err
	}))
	return id
}

func cancelPath(id string) string { return "/api/v1/bounties/" + id + "/cancel" }

func (h *harness) cancel(user, key, id string) *httptest.ResponseRecorder {
	return h.call(context.Background(), http.MethodPost, cancelPath(id), user, key, nil)
}

// snapshot is everything a refused transition must leave untouched.
type snapshot struct {
	status, holdState    string
	version              int32
	events, outbox, txns int64
	available, frozen    int64
}

func (h *harness) snap(bountyID, poster string) snapshot {
	h.t.Helper()
	var s snapshot
	require.NoError(h.t, h.pool.QueryRow(context.Background(),
		`SELECT status, hold_state, version FROM bounties WHERE id=$1`, bountyID).Scan(&s.status, &s.holdState, &s.version))
	s.events = h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1`, bountyID)
	s.outbox = h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id=$1 OR payload->'payload'->>'ref_id'=$1`, bountyID)
	s.txns = h.count(`SELECT count(*) FROM ledger_txns WHERE ref_id=$1`, bountyID)
	s.available = h.balance(poster, ledger.KindAvailable)
	s.frozen = h.balance(poster, ledger.KindFrozen)
	return s
}

// incomeOf is the net of platform_income for one bounty: credits − debits of its entries.
func (h *harness) incomeOf(bountyID string) int64 {
	return h.count(`SELECT COALESCE(SUM(CASE e.direction WHEN 'credit' THEN e.amount ELSE -e.amount END),0)
		FROM ledger_entries e JOIN ledger_accounts a ON a.id=e.account_id
		WHERE a.kind='platform_income' AND e.ref_id=$1`, bountyID)
}

func (h *harness) txnCount(key string) int64 {
	return h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key=$1`, key)
}

// E2 (cancel half): an open mode=human bounty is cancelled by its poster. Reward and hold go back, the fee stays.
func TestFR_BT_2_E2_CancelOpenHuman_Integration(t *testing.T) {
	h := newHarness(t)
	poster := h.user()
	h.fund(poster, 1000)
	id := h.published(poster, 100)
	require.Equal(t, int64(879), h.balance(poster, ledger.KindAvailable))
	require.Equal(t, int64(120), h.balance(poster, ledger.KindFrozen))

	w := h.cancel(poster, newKey(), id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	r := decode[oapi.BountyStatusResult](t, w)
	assert.Equal(t, oapi.BountyStatusResult{BountyId: id, Status: oapi.BountyStatusResultStatusCancelled, Version: 2}, r)

	// P-REFUND (100) + P-RELEASE (20); the fee is not returned.
	assert.Equal(t, int64(999), h.balance(poster, ledger.KindAvailable), "1000 − fee 1")
	assert.Zero(t, h.balance(poster, ledger.KindFrozen))
	assert.Equal(t, int64(1), h.incomeOf(id), "platform keeps the 1-point fee")
	assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":refund"))
	assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":hold_release"))
	assert.Equal(t, int64(3), h.count(`SELECT count(*) FROM ledger_txns WHERE ref_id=$1`, id), "publish, refund, hold_release")

	var status, hold string
	var version int32
	require.NoError(t, h.pool.QueryRow(context.Background(),
		`SELECT status, hold_state, version FROM bounties WHERE id=$1`, id).Scan(&status, &hold, &version))
	assert.Equal(t, "cancelled", status)
	assert.Equal(t, HoldReleased, hold)
	assert.Equal(t, int32(2), version)
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND from_status='open'
		AND to_status='cancelled' AND actor_type='user' AND actor_id=$2 AND reason='cancelled' AND created_at=$3`,
		id, poster, h.clk.Now()))

	var raw []byte
	require.NoError(t, h.pool.QueryRow(context.Background(),
		`SELECT payload FROM outbox_events WHERE event_type=$1 AND aggregate_id=$2`, EventStatusChanged, id).Scan(&raw))
	var env struct {
		outbox.Envelope
		Payload map[string]any `json:"payload"`
	}
	require.NoError(t, json.Unmarshal(raw, &env))
	assert.Equal(t, AggregateType, env.AggregateType)
	assert.Equal(t, map[string]any{
		"bounty_id": id, "from_status": "open", "to_status": "cancelled", "reason": "cancelled", "actor_type": "user",
	}, env.Payload, "exactly the schema's properties (additionalProperties: false); no taker, no taker_id")
	assert.Equal(t, int64(2), h.count(`SELECT count(*) FROM outbox_events WHERE event_type='ledger.posted'
		AND payload->'payload'->>'ref_id'=$1 AND payload->'payload'->>'biz_key' IN ($2, $3)`,
		id, "bounty:"+id+":refund", "bounty:"+id+":hold_release"))

	requireLedgerInvariants(t, h.pool)
}

// mode=ai has no hold: cancel posts P-REFUND only, hold_state stays 'none'.
func TestFR_BT_2_E2_CancelOpenAI_NoHold_Integration(t *testing.T) {
	h := newHarness(t)
	poster := h.user()
	h.fund(poster, 500)
	id := h.publishedAI(poster, 100)
	require.Equal(t, int64(399), h.balance(poster, ledger.KindAvailable))

	w := h.cancel(poster, newKey(), id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, int64(499), h.balance(poster, ledger.KindAvailable))
	assert.Zero(t, h.balance(poster, ledger.KindFrozen))
	assert.Equal(t, int64(1), h.incomeOf(id))
	assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":refund"))
	assert.Zero(t, h.txnCount("bounty:"+id+":hold_release"))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounties WHERE id=$1 AND status='cancelled' AND hold_state='none'`, id))
	requireLedgerInvariants(t, h.pool)
}

// Replay of the same Idempotency-Key returns the stored 200 and moves nothing; a new key on a cancelled bounty is
// an illegal transition (409) and writes nothing. Both with and without Redis.
func TestFR_BT_2_E2_CancelReplay_Integration(t *testing.T) {
	for _, withRedis := range []bool{true, false} {
		h := buildHarness(t, withRedis)
		poster := h.user()
		h.fund(poster, 1000)
		id := h.published(poster, 100)
		key := newKey()

		first := h.cancel(poster, key, id)
		require.Equal(t, http.StatusOK, first.Code, first.Body.String())
		after := h.snap(id, poster)
		for i := 0; i < 3; i++ {
			again := h.cancel(poster, key, id)
			require.Equal(t, http.StatusOK, again.Code, again.Body.String())
			assert.JSONEq(t, first.Body.String(), again.Body.String())
			assert.Equal(t, "true", again.Header().Get(idempotency.HeaderReplayed))
		}
		assert.Equal(t, after, h.snap(id, poster), "replay changes nothing (redis=%v)", withRedis)

		other := h.cancel(poster, newKey(), id)
		require.Equal(t, http.StatusConflict, other.Code, other.Body.String())
		assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), errCode(t, other))
		assert.Equal(t, after, h.snap(id, poster))
		assert.Equal(t, int64(999), h.balance(poster, ledger.KindAvailable))
		requireLedgerInvariants(t, h.pool)
	}
}

// Every status except open refuses cancel with 409 ILLEGAL_STATE_TRANSITION and writes nothing (E2: no cancel after
// a take). A live state is set directly (the money stays frozen as published, which is what a live bounty holds);
// a terminal state is reached through a real transition so that the ledger matches it (no frozen points left on a
// terminal bounty in the shared database).
func TestFR_BT_2_E2_CancelIllegalStates_Integration(t *testing.T) {
	h := newHarness(t)
	terminalVia := map[Status]Trigger{
		StatusCancelled: TrigCancel, StatusRefunded: TrigForceRefund, StatusCompleted: TrigForceComplete,
	}
	for _, s := range AllStatuses {
		if s == StatusOpen {
			continue
		}
		t.Run(string(s), func(t *testing.T) {
			poster, taker := h.user(), h.user()
			h.fund(poster, 1000)
			id := h.published(poster, 100)
			if s != StatusCancelled {
				live := s
				if s.Terminal() {
					live = StatusInProgress
				}
				_, err := h.pool.Exec(context.Background(),
					`UPDATE bounties SET status=$2, taker_id=$3 WHERE id=$1`, id, string(live), taker)
				require.NoError(t, err)
			}
			if trig, ok := terminalVia[s]; ok {
				require.NoError(t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
					b, err := lockForTransition(context.Background(), tx, id)
					if err != nil {
						return err
					}
					_, err = h.svc.ApplyWith(context.Background(), tx, b, trig, &poster, h.clk.Now(), testEffects)
					return err
				}))
			}
			before := h.snap(id, poster)
			require.Equal(t, string(s), before.status)

			w := h.cancel(poster, newKey(), id)
			require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
			assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), errCode(t, w))
			assert.Equal(t, before, h.snap(id, poster), "nothing written")
		})
	}
}

// Only the poster may cancel (403 for anyone else, including the taker role and a stranger); unknown or malformed
// ids are 404; no token is 401; no Idempotency-Key is 400. None of them writes anything.
func TestFR_BT_2_CancelAccess_Integration(t *testing.T) {
	h := newHarness(t)
	poster, stranger := h.user(), h.user()
	h.fund(poster, 1000)
	id := h.published(poster, 100)
	before := h.snap(id, poster)

	w := h.cancel(stranger, newKey(), id)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Equal(t, string(oapi.FORBIDDEN), errCode(t, w))

	w = h.cancel(poster, newKey(), ids.NewULID())
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	assert.Equal(t, string(oapi.NOTFOUND), errCode(t, w))

	w = h.cancel(poster, newKey(), "not-a-ulid")
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	w = h.cancel("", newKey(), id)
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())

	w = h.cancel(poster, "", id)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Equal(t, string(oapi.IDEMPOTENCYKEYREQUIRED), errCode(t, w))

	assert.Equal(t, before, h.snap(id, poster))

	// a taker is a party, but cancel is the poster's action: 403 as well.
	taker := h.user()
	_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET status='in_progress', taker_id=$2 WHERE id=$1`, id, taker)
	require.NoError(t, err)
	w = h.cancel(taker, newKey(), id)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
}

// N concurrent cancels with different keys: exactly one 200, the others 409 ILLEGAL_STATE_TRANSITION; one refund,
// one release. Same key from N goroutines: at most one execution, one refund.
func TestFR_BT_2_E2_CancelConcurrent_Integration(t *testing.T) {
	h := newHarness(t)
	for _, sameKey := range []bool{false, true} {
		poster := h.user()
		h.fund(poster, 1000)
		id := h.published(poster, 100)
		shared := newKey()

		const n = 12
		var wg sync.WaitGroup
		var mu sync.Mutex
		codes := map[string]int{}
		start := make(chan struct{})
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				key := newKey()
				if sameKey {
					key = shared
				}
				<-start
				w := h.cancel(poster, key, id)
				c := http.StatusText(w.Code)
				if w.Code != http.StatusOK {
					c += " " + errCode(t, w)
				}
				mu.Lock()
				codes[c]++
				mu.Unlock()
			}()
		}
		close(start)
		wg.Wait()

		if sameKey {
			// winner + replays are 200, racers that saw the in-flight mark are 409 REQUEST_IN_PROGRESS.
			assert.Equal(t, n, codes["OK"]+codes["Conflict REQUEST_IN_PROGRESS"], codes)
			assert.GreaterOrEqual(t, codes["OK"], 1, codes)
		} else {
			assert.Equal(t, map[string]int{"OK": 1, "Conflict ILLEGAL_STATE_TRANSITION": n - 1}, codes)
		}
		assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":refund"))
		assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":hold_release"))
		assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND reason='cancelled'`, id))
		assert.Equal(t, int64(999), h.balance(poster, ledger.KindAvailable))
		assert.Zero(t, h.balance(poster, ledger.KindFrozen))
	}
	requireLedgerInvariants(t, h.pool)
}

// Cancel takes no second pool connection inside its transaction (AGENTS.md §8): with a pool of 2 connections, 12
// concurrent cancels (8 posters, one of them with 5 bounties) all finish.
func TestFR_BT_2_CancelPoolBound_Integration(t *testing.T) {
	h := buildHarnessPool(t, true, 2)
	type job struct{ poster, id string }
	var jobs []job
	busy := h.user()
	h.fund(busy, 1000)
	for i := 0; i < 5; i++ {
		jobs = append(jobs, job{busy, h.published(busy, 10)})
	}
	for i := 0; i < 7; i++ {
		p := h.user()
		h.fund(p, 100)
		jobs = append(jobs, job{p, h.published(p, 10)})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for _, j := range jobs {
		wg.Add(1)
		go func(j job) {
			defer wg.Done()
			w := h.call(ctx, http.MethodPost, cancelPath(j.id), j.poster, newKey(), nil)
			mu.Lock()
			codes[w.Code]++
			mu.Unlock()
		}(j)
	}
	wg.Wait()
	t.Logf("12 cancels on a 2-connection pool took %s", time.Since(start).Round(10*time.Millisecond))
	require.Equal(t, map[int]int{http.StatusOK: 12}, codes, "pool exhausted: requests starved for 30 s")
	assert.Equal(t, int64(1000-5), h.balance(busy, ledger.KindAvailable), "5 fees kept")
	requireLedgerInvariants(t, h.pool)
}

// FR-BT-2 over every terminal state reachable before M7: each rule that ends a bounty is applied through the same
// transition function the API and the scans use. In every case the platform keeps exactly the 1-point fee, the
// poster's frozen balance returns to 0 and the hold is released; replaying the postings changes nothing.
// B14 (P-COMPENSATE) and B16 (P-MEDIATE) ship with arbitration (M7). B17 force_complete from open has no taker to
// settle to (docs/contract-issues.md CI-045); Apply refuses it and the test checks that nothing is written.
func TestFR_BT_2_FeeNeverRefundedAnyTerminal_Integration(t *testing.T) {
	h := newHarness(t)
	for _, r := range Rules {
		if !r.To.Terminal() || contains(r.Postings, PMediate) || contains(r.Postings, PCompensate) {
			continue
		}
		if r.From == StatusOpen && contains(r.Postings, PSettle) {
			t.Run(r.ID+"_open_settle_refused", func(t *testing.T) {
				poster := h.user()
				h.fund(poster, 1000)
				id := h.published(poster, 200)
				before := h.snap(id, poster)
				err := db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
					b, err := lockForTransition(context.Background(), tx, id)
					if err != nil {
						return err
					}
					_, err = h.svc.ApplyWith(context.Background(), tx, b, r.Trigger, &poster, h.clk.Now(), testEffects)
					return err
				})
				require.ErrorContains(t, err, "settle without a taker")
				assert.Equal(t, before, h.snap(id, poster))
			})
			continue
		}
		t.Run(r.ID+"_"+string(r.From)+"_"+string(r.Trigger), func(t *testing.T) {
			poster, taker := h.user(), h.user()
			h.fund(poster, 1000)
			// B3b and B8b (trigger ai_failed) exist only on a mode=ai bounty, which holds nothing (FR-BT-11); B8b
			// only on the third failure (pre_check_count 2).
			aiRule := r.Trigger == TrigAIFailed
			wantHold := HoldReleased
			var id string
			if aiRule {
				taker, wantHold = h.aiUser(), HoldNone
				id = h.publishedAIAPI(poster, 200) // no hold, needs 201
			} else {
				id = h.published(poster, 200) // hold 40, needs 241
			}
			if r.From != StatusOpen {
				_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET status=$2, taker_id=$3, pre_check_count=2 WHERE id=$1`,
					id, string(r.From), taker)
				require.NoError(t, err)
			}
			var actor *string
			if r.Actor == ActorUser { // system and admin (B17, no admin module yet) carry no user id
				actor = &poster
			}
			var got bountydb.Bounty
			require.NoError(t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
				b, err := lockForTransition(context.Background(), tx, id)
				if err != nil {
					return err
				}
				got, err = h.svc.ApplyWith(context.Background(), tx, b, r.Trigger, actor, h.clk.Now(), testEffects)
				return err
			}))
			assert.Equal(t, string(r.To), got.Status)
			assert.Equal(t, wantHold, got.HoldState)

			assert.Equal(t, int64(1), h.incomeOf(id), "fee kept, never refunded")
			assert.Zero(t, h.balance(poster, ledger.KindFrozen))
			wantPoster, wantTaker := int64(1000-1), int64(0)
			if contains(r.Postings, PSettle) {
				wantPoster, wantTaker = 1000-1-200, 200
			}
			assert.Equal(t, wantPoster, h.balance(poster, ledger.KindAvailable))
			assert.Equal(t, wantTaker, h.balance(taker, ledger.KindAvailable))

			// the postings are keyed: posting them again moves nothing.
			b := got
			b.Status, b.HoldState = string(r.From), HoldHeld
			if aiRule {
				b.HoldState = HoldNone
			}
			ps, _, err := rulePostings(b, r)
			require.NoError(t, err)
			require.NoError(t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
				for _, p := range ps {
					res, err := h.svc.Poster.Post(context.Background(), tx, p)
					if err != nil {
						return err
					}
					assert.True(t, res.Replayed, p.Key)
				}
				return nil
			}))
			assert.Equal(t, wantPoster, h.balance(poster, ledger.KindAvailable))
			assert.Equal(t, int64(1), h.incomeOf(id))

			// terminal: no trigger leaves it, and nothing is written by trying.
			before := h.snap(id, poster)
			for _, trig := range AllTriggers {
				err := db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
					b, err := lockForTransition(context.Background(), tx, id)
					if err != nil {
						return err
					}
					_, err = h.svc.ApplyWith(context.Background(), tx, b, trig, actor, h.clk.Now(), testEffects)
					return err
				})
				require.ErrorIs(t, err, yterr.ErrIllegalState, trig)
			}
			assert.Equal(t, before, h.snap(id, poster))
		})
	}
	requireLedgerInvariants(t, h.pool)
}
