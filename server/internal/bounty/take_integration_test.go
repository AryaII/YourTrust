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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

func takePath(id string) string { return "/api/v1/bounties/" + id + "/take" }

func (h *harness) take(user, key, id string) *httptest.ResponseRecorder {
	return h.call(context.Background(), http.MethodPost, takePath(id), user, key, nil)
}

// aiUser registers a kind=ai user (the UTrust AI agent) in the database and in the fake directory.
func (h *harness) aiUser() string {
	u := testenv.NewUser(h.t, h.pool, KindAI)
	h.dir.mu.Lock()
	h.dir.kinds[u] = KindAI
	h.dir.mu.Unlock()
	return u
}

// setRep sets user's reputation in domain as the directory reports it (testenv claims are in "health").
func (h *harness) setRep(user, domain string, score int64) {
	h.dir.mu.Lock()
	h.dir.reps[user+"/"+domain] = score
	h.dir.mu.Unlock()
}

// openBounty publishes a mode=human bounty of reward for a new funded poster.
func (h *harness) openBounty(reward int64) (poster, id string) {
	poster = h.user()
	h.fund(poster, 3*reward+10)
	return poster, h.published(poster, reward)
}

func (h *harness) takerOf(id string) *string {
	var t *string
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT taker_id FROM bounties WHERE id=$1`, id).Scan(&t))
	return t
}

// requireRefused checks a refused take: status code, error code, and nothing written (bounty, events, outbox,
// ledger and balances as before, no taker).
func (h *harness) requireRefused(w *httptest.ResponseRecorder, status int, code oapi.ErrorCode, id, poster string, before snapshot) {
	h.t.Helper()
	require.Equal(h.t, status, w.Code, w.Body.String())
	assert.Equal(h.t, string(code), errCode(h.t, w))
	assert.Equal(h.t, before, h.snap(id, poster), "a refused take writes nothing")
}

// B2: a user takes an open bounty. Status in_progress with taker_id, version+1, one event row, one
// bounty.status_changed outbox row with exactly the schema's properties, and no money moves.
func TestFR_BT_3_TakeOpen_Integration(t *testing.T) {
	h := newHarness(t)
	poster, id := h.openBounty(100)
	taker := h.user()
	h.setRep(taker, "health", 20) // reward 100 → default threshold 20
	h.fund(taker, 50)
	before := h.snap(id, poster)

	w := h.take(taker, newKey(), id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, oapi.BountyStatusResult{BountyId: id, Status: oapi.BountyStatusResultStatusInProgress, Version: 2},
		decode[oapi.BountyStatusResult](t, w))

	var status, hold string
	var version int32
	var tk *string
	require.NoError(t, h.pool.QueryRow(context.Background(),
		`SELECT status, hold_state, version, taker_id FROM bounties WHERE id=$1`, id).Scan(&status, &hold, &version, &tk))
	assert.Equal(t, "in_progress", status)
	assert.Equal(t, HoldHeld, hold, "the hold stays frozen while the bounty runs")
	assert.Equal(t, int32(2), version)
	require.NotNil(t, tk)
	assert.Equal(t, taker, *tk)
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND from_status='open'
		AND to_status='in_progress' AND actor_type='user' AND actor_id=$2 AND reason='taken' AND created_at=$3`,
		id, taker, h.clk.Now()))

	var raw []byte
	require.NoError(t, h.pool.QueryRow(context.Background(),
		`SELECT payload FROM outbox_events WHERE event_type=$1 AND aggregate_id=$2`, EventStatusChanged, id).Scan(&raw))
	var env struct {
		outbox.Envelope
		Payload map[string]any `json:"payload"`
	}
	require.NoError(t, json.Unmarshal(raw, &env))
	assert.Equal(t, map[string]any{
		"bounty_id": id, "from_status": "open", "to_status": "in_progress", "reason": "taken", "actor_type": "user",
		"taker_id": taker, // B2: the new taker (CI-B-028 (3))
	}, env.Payload)

	assert.Equal(t, before.txns, h.snap(id, poster).txns, "B2 posts nothing")
	assert.Equal(t, before.available, h.balance(poster, ledger.KindAvailable))
	assert.Equal(t, before.frozen, h.balance(poster, ledger.KindFrozen))
	assert.Equal(t, int64(50), h.balance(taker, ledger.KindAvailable))
	assert.Zero(t, h.balance(taker, ledger.KindFrozen))
	requireLedgerInvariants(t, h.pool)
}

// E49: 100 takers race for one bounty. The row lock serialises them: exactly one 200, 99 × 409 BOUNTY_ALREADY_TAKEN,
// one event row, and taker_id is the winner.
func TestFR_BT_3_E49_ConcurrentTake_Integration(t *testing.T) {
	h := newHarness(t)
	poster, id := h.openBounty(10)
	takers := make([]string, 100)
	for i := range takers {
		takers[i] = h.user()
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[string]int{}
	winner := ""
	start := make(chan struct{})
	for _, u := range takers {
		wg.Add(1)
		go func(u string) {
			defer wg.Done()
			<-start
			w := h.take(u, newKey(), id)
			mu.Lock()
			defer mu.Unlock()
			if w.Code == http.StatusOK {
				codes["ok"]++
				winner = u
				return
			}
			codes[errCode(t, w)]++
		}(u)
	}
	close(start)
	wg.Wait()

	assert.Equal(t, map[string]int{"ok": 1, string(oapi.BOUNTYALREADYTAKEN): 99}, codes)
	require.NotNil(t, h.takerOf(id))
	assert.Equal(t, winner, *h.takerOf(id))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND reason='taken'`, id))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM outbox_events WHERE event_type=$1 AND aggregate_id=$2`,
		EventStatusChanged, id))
	assert.Equal(t, int64(2), h.count(`SELECT version FROM bounties WHERE id=$1`, id))
	_ = poster
	requireLedgerInvariants(t, h.pool)
}

// E50: reputation in the claim's domain below min_reputation → 403 REPUTATION_TOO_LOW with {required, current,
// missing} and "还差 n 分"; reputation in another domain does not count; reaching the threshold exactly is enough.
// Both the default tier (reward 100 → 20) and a poster-set threshold are covered.
func TestFR_BT_3_E50_ReputationTooLow_Integration(t *testing.T) {
	h := newHarness(t)
	poster, id := h.openBounty(100)
	taker := h.user()
	h.setRep(taker, "health", 19)
	h.setRep(taker, "technology", 100)
	before := h.snap(id, poster)

	w := h.take(taker, newKey(), id)
	h.requireRefused(w, http.StatusForbidden, oapi.REPUTATIONTOOLOW, id, poster, before)
	var body struct {
		Message string         `json:"message"`
		Details map[string]int `json:"details"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, map[string]int{"required": 20, "current": 19, "missing": 1}, body.Details)
	assert.Equal(t, "信誉不足，还差 1 分", body.Message)
	assert.Nil(t, h.takerOf(id))

	newcomer := h.user() // no reputation row at all → 0
	w = h.take(newcomer, newKey(), id)
	h.requireRefused(w, http.StatusForbidden, oapi.REPUTATIONTOOLOW, id, poster, before)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, map[string]int{"required": 20, "current": 0, "missing": 20}, body.Details)

	h.setRep(taker, "health", 20)
	w = h.take(taker, newKey(), id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// A poster-set threshold (85) wins over the tier of a small reward (10 → 0).
	p2 := h.user()
	h.fund(p2, 100)
	body2 := h.req(h.newClaim(false), 10)
	body2["min_reputation"] = 85
	pw := h.publish(p2, body2)
	require.Equal(t, http.StatusCreated, pw.Code, pw.Body.String())
	id2 := decode[oapi.BountyDetail](t, pw).Bounty.Id
	t2 := h.user()
	h.setRep(t2, "health", 84)
	w = h.take(t2, newKey(), id2)
	h.requireRefused(w, http.StatusForbidden, oapi.REPUTATIONTOOLOW, id2, p2, h.snap(id2, p2))
	h.setRep(t2, "health", 85)
	require.Equal(t, http.StatusOK, h.take(t2, newKey(), id2).Code)
	requireLedgerInvariants(t, h.pool)
}

// E51: a taker with 3 unfinished bounties gets 409 TAKER_LIMIT_REACHED on the 4th and nothing is written. Every
// unfinished status counts (docs/state-machines.md B2, CI-A-001 decision): in_progress, ai_precheck,
// pending_acceptance, rejected, arbitrating. Only when one ends (here: completed) may the taker take another. Before
// CI-A-001 only in_progress counted, and B5 (→ ai_precheck) let a 4th take through.
func TestFR_BT_3_E51_TakerLimit_Integration(t *testing.T) {
	h := newHarness(t)
	taker := h.user()
	var taken []string
	for i := 0; i < 3; i++ {
		_, id := h.openBounty(10)
		require.Equal(t, http.StatusOK, h.take(taker, newKey(), id).Code)
		taken = append(taken, id)
	}
	poster, id := h.openBounty(10)
	before := h.snap(id, poster)
	w := h.take(taker, newKey(), id)
	h.requireRefused(w, http.StatusConflict, oapi.TAKERLIMITREACHED, id, poster, before)
	assert.Contains(t, w.Body.String(), "你已有 3 单进行中的悬赏")

	require.NoError(t, h.applyIn(h.svc, taken[0], TrigSubmit, &taker)) // B5: in_progress → ai_precheck
	h.requireRefused(h.take(taker, newKey(), id), http.StatusConflict, oapi.TAKERLIMITREACHED, id, poster, before)
	for _, st := range []string{"pending_acceptance", "rejected", "arbitrating"} {
		_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET status=$2 WHERE id=$1`, taken[0], st)
		require.NoError(t, err, st)
		h.requireRefused(h.take(taker, newKey(), id), http.StatusConflict, oapi.TAKERLIMITREACHED, id, poster, before)
	}

	_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET status='completed', hold_state='released' WHERE id=$1`, taken[0])
	require.NoError(t, err)
	w = h.take(taker, newKey(), id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, int64(3), h.count(`SELECT count(*) FROM bounties WHERE taker_id=$1
		AND status IN ('in_progress','ai_precheck','pending_acceptance','rejected','arbitrating')`, taker))
}

// E51 applies to the UTrust AI too (CI-A-001: kind=ai skips only E50).
func TestFR_BT_3_E51_AITakerLimit_Integration(t *testing.T) {
	h := newHarness(t)
	ai := h.aiUser()
	for i := 0; i < 3; i++ {
		poster := h.user()
		h.fund(poster, 500)
		require.Equal(t, http.StatusOK, h.take(ai, newKey(), h.publishedAI(poster, 10)).Code)
	}
	poster := h.user()
	h.fund(poster, 500)
	id := h.publishedAI(poster, 10)
	h.requireRefused(h.take(ai, newKey(), id), http.StatusConflict, oapi.TAKERLIMITREACHED, id, poster, h.snap(id, poster))
}

// E51 under concurrency: a taker with no bounty takes 20 different bounties at once. The per-taker lock makes the
// count and the update atomic: exactly 3 succeed, 17 get TAKER_LIMIT_REACHED, the taker ends with 3 in progress.
func TestFR_BT_3_E51_TakerLimitConcurrent_Integration(t *testing.T) {
	h := newHarness(t)
	taker := h.user()
	var targets []string
	for i := 0; i < 20; i++ {
		_, id := h.openBounty(10)
		targets = append(targets, id)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[string]int{}
	start := make(chan struct{})
	for _, id := range targets {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			<-start
			w := h.take(taker, newKey(), id)
			mu.Lock()
			defer mu.Unlock()
			if w.Code == http.StatusOK {
				codes["ok"]++
				return
			}
			codes[errCode(t, w)]++
		}(id)
	}
	close(start)
	wg.Wait()
	assert.Equal(t, map[string]int{"ok": 3, string(oapi.TAKERLIMITREACHED): 17}, codes)
	assert.Equal(t, int64(3), h.count(`SELECT count(*) FROM bounties WHERE taker_id=$1 AND status='in_progress'`, taker))
}

// E59: the poster cannot take their own bounty: 403 CANNOT_TAKE_OWN_BOUNTY, nothing written. The database check
// ck_bounties_parties is the backstop.
func TestFR_BT_3_E59_OwnBounty_Integration(t *testing.T) {
	h := newHarness(t)
	poster, id := h.openBounty(10)
	before := h.snap(id, poster)
	h.requireRefused(h.take(poster, newKey(), id), http.StatusForbidden, oapi.CANNOTTAKEOWNBOUNTY, id, poster, before)

	_, err := h.pool.Exec(context.Background(),
		`UPDATE bounties SET status='in_progress', taker_id=poster_id WHERE id=$1`, id)
	require.Error(t, err, "ck_bounties_parties")
	assert.Contains(t, err.Error(), "ck_bounties_parties")
}

// E60: a human cannot take a mode=ai bounty (403 AI_ONLY_BOUNTY); the UTrust AI user can, with no reputation at
// all: kind=ai skips E50 (CI-A-001), although reward 100 sets threshold 20. The other half of
// "mode=ai ⇔ taker.kind=ai": the AI user cannot take a mode=human bounty (403 FORBIDDEN, by decision).
func TestFR_BT_3_E60_AIOnly_Integration(t *testing.T) {
	h := newHarness(t)
	poster := h.user()
	h.fund(poster, 500)
	id := h.publishedAI(poster, 100)
	human := h.user()
	h.setRep(human, "health", 100)
	before := h.snap(id, poster)
	h.requireRefused(h.take(human, newKey(), id), http.StatusForbidden, oapi.AIONLYBOUNTY, id, poster, before)

	// The threshold a reward of 100 gets at publish (publishedAI inserts the row directly, with no threshold). The AI
	// has no reputation rows: current 0 < required 20, not checked.
	_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET min_reputation=20 WHERE id=$1`, id)
	require.NoError(t, err)
	ai := h.aiUser()
	w := h.take(ai, newKey(), id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, ai, *h.takerOf(id))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounties WHERE id=$1 AND hold_state='none'`, id))

	hp, hid := h.openBounty(10)
	before = h.snap(hid, hp)
	h.requireRefused(h.take(ai, newKey(), hid), http.StatusForbidden, oapi.FORBIDDEN, hid, hp, before)
}

// docs/state-machines.md B2: a taker in excluded_taker_ids (the bounty was reopened by B8 without them, E61) gets
// 403 TAKER_EXCLUDED "你已接过这一单，不能再接" (CI-A-001); anyone else may take it. The list is written directly: B8
// ships with FR-BT-5 (M3). The check comes before E50: an excluded taker with too little reputation still gets
// TAKER_EXCLUDED.
func TestFR_BT_3_ExcludedTaker_Integration(t *testing.T) {
	h := newHarness(t)
	poster, id := h.openBounty(100) // threshold 20
	old := h.user()
	_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET excluded_taker_ids=ARRAY[$2]::char(26)[] WHERE id=$1`, id, old)
	require.NoError(t, err)
	before := h.snap(id, poster)
	w := h.take(old, newKey(), id)
	h.requireRefused(w, http.StatusForbidden, oapi.TAKEREXCLUDED, id, poster, before)
	assert.Contains(t, w.Body.String(), "你已接过这一单，不能再接")
	other := h.user()
	h.setRep(other, "health", 20)
	require.Equal(t, http.StatusOK, h.take(other, newKey(), id).Code)
}

// B2 deadline guard (CI-A-001): an open bounty whose deadline has passed but which the B3 scan has not expired yet
// cannot be taken: 409 BOUNTY_DEADLINE_PASSED, nothing written. The deadline itself is already too late (now <
// deadline); one second before it the take succeeds.
func TestFR_BT_3_DeadlinePassed_Integration(t *testing.T) {
	h := newHarness(t)
	poster, id := h.openBounty(10)
	var deadline time.Time
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT deadline FROM bounties WHERE id=$1`, id).Scan(&deadline))
	start := h.clk.Now()
	t.Cleanup(func() { h.clk.Set(start) })

	h.clk.Set(deadline)
	before := h.snap(id, poster)
	w := h.take(h.user(), newKey(), id)
	h.requireRefused(w, http.StatusConflict, oapi.BOUNTYDEADLINEPASSED, id, poster, before)
	assert.Contains(t, w.Body.String(), "该悬赏已过截止时间")
	h.clk.Set(deadline.Add(time.Hour))
	h.requireRefused(h.take(h.user(), newKey(), id), http.StatusConflict, oapi.BOUNTYDEADLINEPASSED, id, poster, before)

	h.clk.Set(deadline.Add(-time.Second))
	require.Equal(t, http.StatusOK, h.take(h.user(), newKey(), id).Code)
}

// The check order of B2 (CI-A-001): status → deadline → E59 → E60 → excluded → E50 → E51. Each case fails two
// guards at once and must get the earlier one's code.
func TestFR_BT_3_TakeCheckOrder_Integration(t *testing.T) {
	h := newHarness(t)
	start := h.clk.Now()
	t.Cleanup(func() { h.clk.Set(start) })
	past := func(id string) {
		var d time.Time
		require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT deadline FROM bounties WHERE id=$1`, id).Scan(&d))
		h.clk.Set(d.Add(time.Minute))
	}

	// status before deadline: a taken bounty past its deadline is E49, not BOUNTY_DEADLINE_PASSED
	poster, id := h.openBounty(10)
	require.Equal(t, http.StatusOK, h.take(h.user(), newKey(), id).Code)
	past(id)
	h.requireRefused(h.take(h.user(), newKey(), id), http.StatusConflict, oapi.BOUNTYALREADYTAKEN, id, poster, h.snap(id, poster))
	h.clk.Set(start)

	// deadline before E59: the poster after the deadline
	poster, id = h.openBounty(10)
	past(id)
	h.requireRefused(h.take(poster, newKey(), id), http.StatusConflict, oapi.BOUNTYDEADLINEPASSED, id, poster, h.snap(id, poster))
	h.clk.Set(start)

	// E59 before E60: the human poster takes their own AI-only bounty
	p2 := h.user()
	h.fund(p2, 500)
	aid := h.publishedAI(p2, 100)
	h.requireRefused(h.take(p2, newKey(), aid), http.StatusForbidden, oapi.CANNOTTAKEOWNBOUNTY, aid, p2, h.snap(aid, p2))

	// E60 before excluded: an excluded human on an AI-only bounty (excluded before E50: TestFR_BT_3_ExcludedTaker)
	human := h.user()
	_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET excluded_taker_ids=ARRAY[$2]::char(26)[] WHERE id=$1`, aid, human)
	require.NoError(t, err)
	h.requireRefused(h.take(human, newKey(), aid), http.StatusForbidden, oapi.AIONLYBOUNTY, aid, p2, h.snap(aid, p2))

	// E60's reverse before excluded: the excluded AI on a human bounty gets FORBIDDEN, not TAKER_EXCLUDED
	ai := h.aiUser()
	hp, hid := h.openBounty(10)
	_, err = h.pool.Exec(context.Background(), `UPDATE bounties SET excluded_taker_ids=ARRAY[$2]::char(26)[] WHERE id=$1`, hid, ai)
	require.NoError(t, err)
	h.requireRefused(h.take(ai, newKey(), hid), http.StatusForbidden, oapi.FORBIDDEN, hid, hp, h.snap(hid, hp))

	// E50 before E51: a taker at the limit with too little reputation
	taker := h.user()
	for i := 0; i < 3; i++ {
		_, tid := h.openBounty(10)
		require.Equal(t, http.StatusOK, h.take(taker, newKey(), tid).Code)
	}
	poster, id = h.openBounty(100) // threshold 20, taker has 0
	h.requireRefused(h.take(taker, newKey(), id), http.StatusForbidden, oapi.REPUTATIONTOOLOW, id, poster, h.snap(id, poster))
	h.setRep(taker, "health", 20)
	h.requireRefused(h.take(taker, newKey(), id), http.StatusConflict, oapi.TAKERLIMITREACHED, id, poster, h.snap(id, poster))
}

// Replay of the same Idempotency-Key returns the stored 200 with Idempotent-Replayed and writes nothing more; the
// same taker with a new key gets BOUNTY_ALREADY_TAKEN. With and without Redis.
func TestFR_BT_3_TakeReplay_Integration(t *testing.T) {
	for _, withRedis := range []bool{true, false} {
		h := buildHarness(t, withRedis)
		poster, id := h.openBounty(10)
		taker := h.user()
		key := newKey()
		first := h.take(taker, key, id)
		require.Equal(t, http.StatusOK, first.Code, first.Body.String())
		after := h.snap(id, poster)
		for i := 0; i < 3; i++ {
			again := h.take(taker, key, id)
			require.Equal(t, http.StatusOK, again.Code, again.Body.String())
			assert.JSONEq(t, first.Body.String(), again.Body.String())
			assert.Equal(t, "true", again.Header().Get(idempotency.HeaderReplayed))
		}
		assert.Equal(t, after, h.snap(id, poster), "replay changes nothing (redis=%v)", withRedis)
		h.requireRefused(h.take(taker, newKey(), id), http.StatusConflict, oapi.BOUNTYALREADYTAKEN, id, poster, after)
	}
}

// Statuses other than open: a running bounty with a taker → 409 BOUNTY_ALREADY_TAKEN; a terminal one → 409
// ILLEGAL_STATE_TRANSITION. Nothing is written. A taken bounty can no longer be cancelled (E2).
func TestFR_BT_3_TakeIllegalStates_Integration(t *testing.T) {
	h := newHarness(t)
	for _, st := range []string{"in_progress", "ai_precheck", "pending_acceptance", "rejected", "arbitrating"} {
		poster, id := h.openBounty(10)
		first := h.user()
		_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET status=$2, taker_id=$3 WHERE id=$1`, id, st, first)
		require.NoError(t, err)
		before := h.snap(id, poster)
		h.requireRefused(h.take(h.user(), newKey(), id), http.StatusConflict, oapi.BOUNTYALREADYTAKEN, id, poster, before)
	}

	poster, id := h.openBounty(10)
	require.Equal(t, http.StatusOK, h.cancel(poster, newKey(), id).Code)
	before := h.snap(id, poster)
	h.requireRefused(h.take(h.user(), newKey(), id), http.StatusConflict, oapi.ILLEGALSTATETRANSITION, id, poster, before)

	poster, id = h.openBounty(10) // B3: expired without a taker → refunded
	require.NoError(t, h.applyIn(h.svc, id, TrigDeadlinePassed, nil))
	before = h.snap(id, poster)
	h.requireRefused(h.take(h.user(), newKey(), id), http.StatusConflict, oapi.ILLEGALSTATETRANSITION, id, poster, before)

	poster, id = h.openBounty(10)
	require.Equal(t, http.StatusOK, h.take(h.user(), newKey(), id).Code)
	before = h.snap(id, poster)
	w := h.cancel(poster, newKey(), id)
	require.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), errCode(t, w))
	assert.Equal(t, before, h.snap(id, poster))
	requireLedgerInvariants(t, h.pool)
}

// Take and cancel race on one open bounty: exactly one wins. If the take wins the cancel gets
// ILLEGAL_STATE_TRANSITION; if the cancel wins the take gets ILLEGAL_STATE_TRANSITION (cancelled is terminal).
func TestFR_BT_3_TakeCancelRace_Integration(t *testing.T) {
	h := newHarness(t)
	wins := map[string]int{}
	for round := 0; round < 20; round++ {
		poster, id := h.openBounty(10)
		taker := h.user()
		var wg sync.WaitGroup
		var tw, cw *httptest.ResponseRecorder
		start := make(chan struct{})
		wg.Add(2)
		go func() { defer wg.Done(); <-start; tw = h.take(taker, newKey(), id) }()
		go func() { defer wg.Done(); <-start; cw = h.cancel(poster, newKey(), id) }()
		close(start)
		wg.Wait()
		switch {
		case tw.Code == http.StatusOK:
			require.Equal(t, http.StatusConflict, cw.Code, cw.Body.String())
			assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), errCode(t, cw))
			assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounties WHERE id=$1 AND status='in_progress'`, id))
			wins["take"]++
		case cw.Code == http.StatusOK:
			require.Equal(t, http.StatusConflict, tw.Code, tw.Body.String())
			assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), errCode(t, tw))
			assert.Nil(t, h.takerOf(id))
			wins["cancel"]++
		default:
			t.Fatalf("round %d: no winner: take %d %s, cancel %d %s", round, tw.Code, tw.Body, cw.Code, cw.Body)
		}
	}
	t.Logf("winners over 20 rounds: %v", wins)
	requireLedgerInvariants(t, h.pool)
}

// Access: no token → 401, no Idempotency-Key → 400 IDEMPOTENCY_KEY_REQUIRED, unknown or malformed id → 404.
func TestFR_BT_3_TakeAccess_Integration(t *testing.T) {
	h := newHarness(t)
	poster, id := h.openBounty(10)
	before := h.snap(id, poster)
	taker := h.user()

	w := h.take("", newKey(), id)
	assert.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
	w = h.take(taker, "", id)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Equal(t, string(oapi.IDEMPOTENCYKEYREQUIRED), errCode(t, w))
	w = h.take(taker, newKey(), ids.NewULID())
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	assert.Equal(t, string(oapi.NOTFOUND), errCode(t, w))
	w = h.take(taker, newKey(), "not-a-ulid")
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	assert.Equal(t, before, h.snap(id, poster))
}

// AGENTS.md §8: 12 concurrent takes on a pool of 2 connections all finish. One taker tries 5 bounties (3 succeed,
// 2 hit E51 under the per-taker lock), 7 others take one each.
func TestFR_BT_3_TakePoolBound_Integration(t *testing.T) {
	h := buildHarnessPool(t, true, 2)
	type job struct{ taker, id string }
	var jobs []job
	busy := h.user()
	for i := 0; i < 5; i++ {
		_, id := h.openBounty(10)
		jobs = append(jobs, job{busy, id})
	}
	for i := 0; i < 7; i++ {
		_, id := h.openBounty(10)
		jobs = append(jobs, job{h.user(), id})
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
			w := h.call(ctx, http.MethodPost, takePath(j.id), j.taker, newKey(), nil)
			mu.Lock()
			codes[w.Code]++
			mu.Unlock()
		}(j)
	}
	wg.Wait()
	t.Logf("12 takes on a 2-connection pool took %s", time.Since(start).Round(10*time.Millisecond))
	require.Equal(t, map[int]int{http.StatusOK: 10, http.StatusConflict: 2}, codes, "pool exhausted: requests starved for 30 s")
	assert.Equal(t, int64(3), h.count(`SELECT count(*) FROM bounties WHERE taker_id=$1 AND status='in_progress'`, busy))
}
