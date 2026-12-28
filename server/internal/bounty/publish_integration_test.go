//go:build integration

package bounty

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

func TestFR_BT_1_PublishHuman_Integration(t *testing.T) {
	h := newHarness(t)
	poster, claim := h.user(), h.newClaim(false)
	h.fund(poster, 1000)

	w := h.publish(poster, h.req(claim, 100))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	d := decode[oapi.BountyDetail](t, w)

	assert.Equal(t, oapi.BountySummaryStatusOpen, d.Bounty.Status)
	assert.Equal(t, oapi.Points(100), d.Bounty.Reward)
	assert.Equal(t, oapi.BountySummaryModeHuman, d.Bounty.Mode)
	assert.Equal(t, 20, d.Bounty.MinReputation, "tier: 100–999 → 20")
	assert.Equal(t, claim, d.Bounty.Claim.Id)
	assert.Equal(t, poster, d.Bounty.Poster.Id)
	assert.Equal(t, nickOf(poster), d.Bounty.Poster.Nickname)
	assert.Equal(t, h.clk.Now().Add(48*time.Hour), d.Bounty.Deadline)
	assert.Equal(t, h.clk.Now(), d.Bounty.CreatedAt)
	assert.Equal(t, oapi.Points(20), d.CompensationHold, "floor(100×20/100)")
	assert.Equal(t, oapi.BountyDetailHoldStateHeld, d.HoldState)
	assert.Equal(t, oapi.BountyDetailMyRolePoster, d.MyRole)
	assert.Equal(t, []oapi.BountyDetailAllowedActions{oapi.BountyDetailAllowedActionsCancel}, d.AllowedActions)
	assert.Nil(t, d.Taker)
	assert.Empty(t, d.Submissions)
	require.Len(t, d.Timeline, 1)
	assert.Nil(t, d.Timeline[0].FromStatus)
	assert.Equal(t, oapi.BountyTimelineItemToStatusOpen, d.Timeline[0].ToStatus)
	assert.Equal(t, "published", d.Timeline[0].Reason)
	assert.Equal(t, oapi.BountyTimelineItemActorTypeUser, d.Timeline[0].ActorType)

	// P-PUBLISH: 100 + 20 frozen, fee 1 charged.
	assert.Equal(t, int64(879), h.balance(poster, ledger.KindAvailable))
	assert.Equal(t, int64(120), h.balance(poster, ledger.KindFrozen))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key=$1`, "bounty:"+d.Bounty.Id+":publish"))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM ledger_entries e JOIN ledger_accounts a ON a.id=e.account_id
		JOIN ledger_txns x ON x.id=e.txn_id WHERE x.biz_key=$1 AND a.kind='platform_income' AND e.direction='credit' AND e.amount=1`,
		"bounty:"+d.Bounty.Id+":publish"))

	// row, event row and outbox row in the same transaction.
	var row struct {
		hold              int64
		holdState, status string
		fee               int64
		version, minRep   int
	}
	require.NoError(t, h.pool.QueryRow(context.Background(),
		`SELECT compensation_hold, hold_state, status, fee, version, min_reputation FROM bounties WHERE id=$1`, d.Bounty.Id).
		Scan(&row.hold, &row.holdState, &row.status, &row.fee, &row.version, &row.minRep))
	assert.Equal(t, int64(20), row.hold)
	assert.Equal(t, "held", row.holdState)
	assert.Equal(t, "open", row.status)
	assert.Equal(t, int64(1), row.fee)
	assert.Equal(t, 1, row.version)
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND from_status IS NULL
		AND to_status='open' AND actor_type='user' AND actor_id=$2 AND reason='published'`, d.Bounty.Id, poster))

	var raw []byte
	require.NoError(t, h.pool.QueryRow(context.Background(),
		`SELECT payload FROM outbox_events WHERE event_type=$1 AND aggregate_id=$2`, EventPublished, d.Bounty.Id).Scan(&raw))
	var env struct {
		outbox.Envelope
		Payload map[string]any `json:"payload"`
	}
	require.NoError(t, json.Unmarshal(raw, &env))
	assert.Equal(t, AggregateType, env.AggregateType)
	assert.Equal(t, int32(1), env.EventVersion)
	assert.Equal(t, map[string]any{
		"bounty_id": d.Bounty.Id, "claim_id": claim, "poster_id": poster, "reward": float64(100), "mode": "human",
		"deadline": h.clk.Now().Add(48 * time.Hour).Format(time.RFC3339), "compensation_hold": float64(20),
	}, env.Payload, "exactly the schema's properties (additionalProperties: false)")
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM outbox_events WHERE topic=$1 AND aggregate_id=$2`, outbox.TopicBounty, d.Bounty.Id))

	requireLedgerInvariants(t, h.pool)
}

func TestFR_BT_1_MinReputationTiers_Integration(t *testing.T) {
	h := newHarness(t)
	poster, claim := h.user(), h.newClaim(false)
	h.fund(poster, 100_000)
	for _, c := range []struct {
		reward   int64
		explicit any
		want     int
	}{
		{10, nil, 0}, {99, nil, 0}, {100, nil, 20}, {999, nil, 20}, {1000, nil, 40}, {10000, nil, 40},
		{1000, 0, 0}, {10, 100, 100}, {500, 7, 7},
	} {
		body := h.req(claim, c.reward)
		if c.explicit != nil {
			body["min_reputation"] = c.explicit
		}
		w := h.publish(poster, body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		assert.Equalf(t, c.want, decode[oapi.BountyDetail](t, w).Bounty.MinReputation, "reward %d explicit %v", c.reward, c.explicit)
	}
	for _, bad := range []any{-1, 101, 2.5, "20"} {
		body := h.req(claim, 100)
		body["min_reputation"] = bad
		w := h.publish(poster, body)
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		assert.Equal(t, []string{"min_reputation"}, errFields(t, w))
	}
	requireLedgerInvariants(t, h.pool)
}

// E1: available < reward + fee + hold → 409 INSUFFICIENT_BALANCE with the caller's own required/available.
func TestFR_BT_1_E1_InsufficientBalance_Integration(t *testing.T) {
	h := newHarness(t)
	claim := h.newClaim(false)

	poster := h.user()
	h.fund(poster, 120) // reward 100 human needs 100 + 1 + 20 = 121
	w := h.publish(poster, h.req(claim, 100))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, string(oapi.INSUFFICIENTBALANCE), errCode(t, w))
	body := decode[map[string]any](t, w)
	assert.Equal(t, map[string]any{"required": float64(121), "available": float64(120)}, body["details"])
	h.requireNothingWritten(poster, 120, 0)

	// a user without any ledger account yet
	empty := h.user()
	w = h.publish(empty, h.req(claim, 10))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, map[string]any{"required": float64(13), "available": float64(0)}, decode[map[string]any](t, w)["details"])
	h.requireNothingWritten(empty, 0, 0)

	// exactly enough succeeds and leaves 0
	h.fund(poster, 1)
	w = h.publish(poster, h.req(claim, 100))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Zero(t, h.balance(poster, ledger.KindAvailable))
	assert.Equal(t, int64(120), h.balance(poster, ledger.KindFrozen))
	requireLedgerInvariants(t, h.pool)
}

// E45: reward not an integer or outside [10, 10000] → 400, nothing written.
func TestFR_BT_1_E45_RewardInvalid_Integration(t *testing.T) {
	h := newHarness(t)
	poster, claim := h.user(), h.newClaim(false)
	h.fund(poster, 50_000)
	for _, bad := range []string{`9`, `10001`, `0`, `-10`, `10.5`, `100.0`, `1e2`, `"100"`, `null`, `true`} {
		body := `{"claim_id":"` + claim + `","reward":` + bad + `,"mode":"human","acceptance_criteria":"需要提供原始出处链接和截图","deadline":"` +
			h.clk.Now().Add(48*time.Hour).Format(time.RFC3339) + `"}`
		w := h.publish(poster, body)
		require.Equalf(t, http.StatusBadRequest, w.Code, "reward %s: %s", bad, w.Body.String())
		assert.Equal(t, string(oapi.VALIDATIONFAILED), errCode(t, w))
		assert.Equalf(t, []string{"reward"}, errFields(t, w), "reward %s", bad)
	}
	missing := h.req(claim, 100)
	delete(missing, "reward")
	w := h.publish(poster, missing)
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, []string{"reward"}, errFields(t, w))
	h.requireNothingWritten(poster, 50_000, 0)

	for _, ok := range []int64{10, 10000} {
		w := h.publish(poster, h.req(claim, ok))
		require.Equalf(t, http.StatusCreated, w.Code, "reward %d: %s", ok, w.Body.String())
	}
	// 10 → 10 + 1 + 2; 10000 → 10000 + 1 + 2000
	assert.Equal(t, int64(50_000-13-12001), h.balance(poster, ledger.KindAvailable))
	requireLedgerInvariants(t, h.pool)
}

// E46: deadline outside [now + 24 h, now + 30 d] → 400.
func TestFR_BT_1_E46_DeadlineRange_Integration(t *testing.T) {
	h := newHarness(t)
	poster, claim := h.user(), h.newClaim(false)
	h.fund(poster, 10_000)
	now := h.clk.Now()
	at := func(t time.Time) map[string]any {
		b := h.req(claim, 10)
		b["deadline"] = t.Format(time.RFC3339Nano)
		return b
	}
	for name, d := range map[string]any{
		"24h-1s":     now.Add(24*time.Hour - time.Second),
		"past":       now.Add(-time.Hour),
		"30d+1s":     now.Add(30*24*time.Hour + time.Second),
		"not a date": "next tuesday",
		"number":     1766000000,
	} {
		b := h.req(claim, 10)
		if tt, ok := d.(time.Time); ok {
			b = at(tt)
		} else {
			b["deadline"] = d
		}
		w := h.publish(poster, b)
		require.Equalf(t, http.StatusBadRequest, w.Code, "%s: %s", name, w.Body.String())
		assert.Equalf(t, []string{"deadline"}, errFields(t, w), name)
	}
	h.requireNothingWritten(poster, 10_000, 0)

	for _, ok := range []time.Time{now.Add(24 * time.Hour), now.Add(30 * 24 * time.Hour), now.Add(24 * time.Hour).In(DayZone)} {
		w := h.publish(poster, at(ok))
		require.Equalf(t, http.StatusCreated, w.Code, "%s: %s", ok, w.Body.String())
		assert.True(t, ok.Equal(decode[oapi.BountyDetail](t, w).Bounty.Deadline))
	}
}

// E47: the 21st publish of one poster within one Beijing calendar day → 429 DAILY_PUBLISH_LIMIT + Retry-After.
func TestFR_BT_1_E47_DailyLimit_Integration(t *testing.T) {
	h := newHarness(t)
	poster, claim := h.user(), h.newClaim(false)
	h.fund(poster, 10_000)
	// 2027-01-05 10:00 Beijing = 02:00 UTC; 14 h until the next Beijing midnight.
	h.clk.Set(time.Date(2027, 1, 5, 10, 0, 0, 0, DayZone))

	for i := 0; i < 20; i++ {
		w := h.publish(poster, h.req(claim, 10))
		require.Equalf(t, http.StatusCreated, w.Code, "publish %d: %s", i+1, w.Body.String())
	}
	key := newKey()
	w := h.do(poster, key, h.req(claim, 10))
	require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
	assert.Equal(t, string(oapi.DAILYPUBLISHLIMIT), errCode(t, w))
	assert.Equal(t, strconv.Itoa(14*3600), w.Header().Get("Retry-After"))
	assert.Equal(t, int64(20), h.bounties(poster))
	assert.Equal(t, int64(10_000-20*13), h.balance(poster, ledger.KindAvailable), "the 21st moved no money")

	// another poster is not affected
	other := h.user()
	h.fund(other, 13)
	require.Equal(t, http.StatusCreated, h.publish(other, h.req(claim, 10)).Code)

	// one second before midnight it is still the same day
	h.clk.Set(time.Date(2027, 1, 5, 23, 59, 59, 0, DayZone))
	w = h.publish(poster, h.req(claim, 10))
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.Equal(t, "1", w.Header().Get("Retry-After"))

	// the next Beijing day (16:00 UTC) resets the count; the refused key was not stored, so it can be retried
	h.clk.Set(time.Date(2027, 1, 6, 0, 0, 0, 0, DayZone))
	w = h.do(poster, key, h.req(claim, 10))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Empty(t, w.Header().Get(idempotency.HeaderReplayed))
	assert.Equal(t, int64(21), h.bounties(poster))
	requireLedgerInvariants(t, h.pool)
}

// E47 under concurrency: 30 parallel publishes with enough balance → exactly 20 succeed.
func TestFR_BT_1_E47_DailyLimitConcurrent_Integration(t *testing.T) {
	h := newHarness(t)
	poster, claim := h.user(), h.newClaim(false)
	h.fund(poster, 10_000)
	codes := h.parallel(30, func(int) (string, any) { return newKey(), h.req(claim, 10) }, poster)
	assert.Equal(t, map[string]int{"201": 20, "429 DAILY_PUBLISH_LIMIT": 10}, codes)
	assert.Equal(t, int64(20), h.bounties(poster))
	requireLedgerInvariants(t, h.pool)
}

// parallel fires n publishes of poster at once and counts the outcomes: "201", or "<status> <error code>".
func (h *harness) parallel(n int, mk func(i int) (key string, body any), poster string) map[string]int {
	type req struct {
		key  string
		body any
	}
	reqs := make([]req, n)
	for i := range reqs {
		reqs[i].key, reqs[i].body = mk(i)
	}
	var mu sync.Mutex
	codes := map[string]int{}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range reqs {
		wg.Add(1)
		go func(r req) {
			defer wg.Done()
			<-start
			w := h.do(poster, r.key, r.body)
			outcome := strconv.Itoa(w.Code)
			if w.Code >= 400 {
				var e struct {
					Code string `json:"code"`
				}
				_ = json.Unmarshal(w.Body.Bytes(), &e)
				outcome += " " + e.Code
			}
			mu.Lock()
			codes[outcome]++
			mu.Unlock()
		}(reqs[i])
	}
	close(start)
	wg.Wait()
	return codes
}

// E48: concurrent publishes race for a balance that covers one → exactly one wins, the others get
// 409 INSUFFICIENT_BALANCE; balances never go negative.
func TestFR_BT_1_E48_ConcurrentPublish_Integration(t *testing.T) {
	h := newHarness(t)
	claim := h.newClaim(false)
	for round := 0; round < 5; round++ {
		poster := h.user()
		h.fund(poster, 121)
		codes := h.parallel(8, func(int) (string, any) { return newKey(), h.req(claim, 100) }, poster)
		require.Equalf(t, map[string]int{"201": 1, "409 INSUFFICIENT_BALANCE": 7}, codes, "round %d", round)
		assert.Equal(t, int64(1), h.bounties(poster))
		assert.Zero(t, h.balance(poster, ledger.KindAvailable))
		assert.Equal(t, int64(120), h.balance(poster, ledger.KindFrozen))
	}
	requireLedgerInvariants(t, h.pool)
}

// E48 at the ledger: the publishes above are serialised by the per-poster lock first, so here a publish races a
// second debit of the same available balance that does not take that lock (a direct P-PUBLISH of another bounty
// id). The account row locks must let exactly one of them through.
func TestFR_BT_1_E48_PublishRacesOtherDebit_Integration(t *testing.T) {
	h := newHarness(t)
	claim := h.newClaim(false)
	p := ledger.NewPoster(h.clk, outbox.ProducerServer)
	for round := 0; round < 10; round++ {
		poster := h.user()
		h.fund(poster, 121)
		var w *httptest.ResponseRecorder
		var otherErr error
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			w = h.publish(poster, h.req(claim, 100))
		}()
		go func() {
			defer wg.Done()
			<-start
			otherErr = db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
				_, err := p.Post(context.Background(), tx, ledger.PublishPosting(ids.NewULID(), poster, 100, 1, 20))
				return err
			})
		}()
		close(start)
		wg.Wait()

		var nf *ledger.InsufficientFundsError
		if w.Code == http.StatusCreated {
			require.ErrorAsf(t, otherErr, &nf, "round %d: both debits succeeded", round)
			assert.Equal(t, int64(1), h.bounties(poster))
		} else {
			require.Equalf(t, http.StatusConflict, w.Code, "round %d: %s", round, w.Body.String())
			assert.Equal(t, string(oapi.INSUFFICIENTBALANCE), errCode(t, w))
			require.NoErrorf(t, otherErr, "round %d: neither debit succeeded", round)
			h.requireNothingWritten(poster, 0, 120)
		}
		assert.Zero(t, h.balance(poster, ledger.KindAvailable))
	}
	requireLedgerInvariants(t, h.pool)
}

// Idempotency (PRD 13.4): the same key creates one bounty; replays return the first response.
func TestFR_BT_1_IdempotentReplay_Integration(t *testing.T) {
	for _, withRedis := range []bool{true, false} {
		t.Run(map[bool]string{true: "redis", false: "postgres-only"}[withRedis], func(t *testing.T) {
			h := buildHarness(t, withRedis)
			poster, claim := h.user(), h.newClaim(false)
			h.fund(poster, 1000)
			body, key := h.req(claim, 100), newKey()

			first := h.do(poster, key, body)
			require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
			h.clk.Advance(time.Hour) // a replay does not re-validate against the new time
			second := h.do(poster, key, body)
			require.Equal(t, http.StatusCreated, second.Code, second.Body.String())
			assert.Equal(t, "true", second.Header().Get(idempotency.HeaderReplayed))
			assert.JSONEq(t, first.Body.String(), second.Body.String())
			assert.Equal(t, int64(1), h.bounties(poster))
			assert.Equal(t, int64(879), h.balance(poster, ledger.KindAvailable))

			changed := h.req(claim, 200)
			w := h.do(poster, key, changed)
			require.Equal(t, http.StatusUnprocessableEntity, w.Code)
			assert.Equal(t, string(oapi.IDEMPOTENCYKEYREUSED), errCode(t, w))

			// the same key fired 8 times at once still makes one bounty
			k2 := newKey()
			b2 := h.req(claim, 10)
			codes := h.parallel(8, func(int) (string, any) { return k2, b2 }, poster)
			assert.Equal(t, 8, codes["201"]+codes["409 REQUEST_IN_PROGRESS"], codes)
			assert.GreaterOrEqual(t, codes["201"], 1)
			assert.Equal(t, int64(2), h.bounties(poster))
			assert.Equal(t, int64(879-13), h.balance(poster, ledger.KindAvailable))
			requireLedgerInvariants(t, h.pool)
		})
	}
}

// E34 for bounties: a folded claim cannot get a new bounty; an unknown claim is a validation error.
func TestFR_BT_1_E34_ClaimFolded_Integration(t *testing.T) {
	h := newHarness(t)
	poster := h.user()
	h.fund(poster, 1000)
	w := h.publish(poster, h.req(h.newClaim(true), 100))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, string(oapi.CLAIMFOLDED), errCode(t, w))

	w = h.publish(poster, h.req("01ARZ3NDEKTSV4RRFFQ69G5FAV", 100))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Equal(t, []string{"claim_id"}, errFields(t, w))
	h.requireNothingWritten(poster, 1000, 0)
}

// FR-BT-11: mode=ai publishing is accepted (the AI_UNAVAILABLE refusal is gone). B1 for mode=ai: no hold
// (compensation_hold 0, hold_state none), reward frozen, fee charged; E1 needs reward + 1 only, not the 20 % hold.
func TestFR_BT_11_PublishModeAI_Integration(t *testing.T) {
	h := newHarness(t)
	poster, claim := h.user(), h.newClaim(false)
	h.fund(poster, 100) // reward 100 for the AI needs 100 + 1
	body := h.req(claim, 100)
	body["mode"] = "ai"
	w := h.publish(poster, body)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, string(oapi.INSUFFICIENTBALANCE), errCode(t, w))
	assert.Equal(t, map[string]any{"required": float64(101), "available": float64(100)}, decode[map[string]any](t, w)["details"])
	h.requireNothingWritten(poster, 100, 0)

	h.fund(poster, 1) // exactly enough
	w = h.publish(poster, body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	d := decode[oapi.BountyDetail](t, w)
	assert.Equal(t, oapi.BountySummaryModeAi, d.Bounty.Mode)
	assert.Equal(t, oapi.BountySummaryStatusOpen, d.Bounty.Status)
	assert.Equal(t, oapi.Points(0), d.CompensationHold)
	assert.Equal(t, oapi.BountyDetailHoldStateNone, d.HoldState)
	assert.Zero(t, h.balance(poster, ledger.KindAvailable))
	assert.Equal(t, int64(100), h.balance(poster, ledger.KindFrozen))

	var raw []byte
	require.NoError(t, h.pool.QueryRow(context.Background(),
		`SELECT payload FROM outbox_events WHERE event_type=$1 AND aggregate_id=$2`, EventPublished, d.Bounty.Id).Scan(&raw))
	var env struct {
		Payload map[string]any `json:"payload"`
	}
	require.NoError(t, json.Unmarshal(raw, &env))
	assert.Equal(t, "ai", env.Payload["mode"], "the dispatcher turns this into ai.verify_requested")
	assert.Equal(t, float64(0), env.Payload["compensation_hold"])
	requireLedgerInvariants(t, h.pool)
}

func TestFR_BT_1_RequestValidation_Integration(t *testing.T) {
	h := newHarness(t)
	poster, claim := h.user(), h.newClaim(false)
	h.fund(poster, 1000)

	w := h.do("", newKey(), h.req(claim, 100))
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, string(oapi.LOGINREQUIRED), errCode(t, w))

	w = h.do(poster, "", h.req(claim, 100))
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, string(oapi.IDEMPOTENCYKEYREQUIRED), errCode(t, w))

	for name, c := range map[string]struct {
		mut    func(map[string]any)
		fields []string
	}{
		"criteria too short": {func(b map[string]any) { b["acceptance_criteria"] = "太短了" }, []string{"acceptance_criteria"}},
		"criteria 501":       {func(b map[string]any) { b["acceptance_criteria"] = strings.Repeat("证", 501) }, []string{"acceptance_criteria"}},
		"criteria NUL":       {func(b map[string]any) { b["acceptance_criteria"] = strings.Repeat("\u0000", 10) }, []string{"acceptance_criteria"}},
		"criteria NUL mixed": {func(b map[string]any) { b["acceptance_criteria"] = "需要提供原始出处\u0000链接和截图" }, []string{"acceptance_criteria"}},
		"criteria blank":     {func(b map[string]any) { b["acceptance_criteria"] = strings.Repeat(" ", 20) }, []string{"acceptance_criteria"}},
		"criteria padded":    {func(b map[string]any) { b["acceptance_criteria"] = "   太短了太短了   " }, []string{"acceptance_criteria"}},
		"mode":               {func(b map[string]any) { b["mode"] = "robot" }, []string{"mode"}},
		"claim id":           {func(b map[string]any) { b["claim_id"] = "nope" }, []string{"claim_id"}},
		"several": {func(b map[string]any) {
			b["reward"] = 5
			b["mode"] = nil
		}, []string{"reward", "mode"}},
	} {
		b := h.req(claim, 100)
		c.mut(b)
		w := h.publish(poster, b)
		require.Equalf(t, http.StatusBadRequest, w.Code, "%s: %s", name, w.Body.String())
		assert.Equalf(t, c.fields, errFields(t, w), name)
	}
	w = h.publish(poster, `[1,2]`)
	require.Equal(t, http.StatusBadRequest, w.Code)
	h.requireNothingWritten(poster, 1000, 0)

	// 500 multi-byte characters are within the limit (characters, not bytes)
	b := h.req(claim, 100)
	b["acceptance_criteria"] = strings.Repeat("证", 500)
	require.Equal(t, http.StatusCreated, h.publish(poster, b).Code)

	// surrounding whitespace is trimmed before counting and storing; line breaks inside are kept
	b = h.req(claim, 10)
	b["acceptance_criteria"] = "  第一行：原始出处\n第二行：截图  "
	w = h.publish(poster, b)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, "第一行：原始出处\n第二行：截图", decode[oapi.BountyDetail](t, w).AcceptanceCriteria)
}
