//go:build integration

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// FR-AR-6, E10 (PRD 3.5, 11.1 E10; docs/state-machines.md §2 A8): an active arbitrator who has not voted may recuse
// with a reason while the case is awaiting_statements, mediating or deciding; the seat is recused for good (the
// arbitrator never re-enters the case: no read, no vote, no second recusal, never drawn again for it) and a
// replacement is drawn in the same transaction under A2's exclusions (the parties and every member the case ever had).
// The case keeps its state, round and deadline. Without an eligible replacement nothing is written (CI-A-026 (2)); a
// seat that voted keeps its vote and may not recuse (CI-A-026 (1)), so a case never has two votes from one seat.

const reasonRecuse = "我与接单人曾在同一项目合作，需要回避"

// scopedEngine mounts module arbitration with candidates scoped to allow (as assigner does), so the replacement drawn
// over HTTP is one of the test's own users and the shared database's other arbitrators are never drawn.
func (h *arbHarness) scopedEngine(claim string, allow ...string) *gin.Engine {
	ad := h.ad
	set := map[string]bool{}
	for _, u := range allow {
		set[u] = true
	}
	ad.Arbitrators = scopedArbitrators{allow: set, claim: claim}
	e := httpx.NewEngine(logging.NewTo(io.Discard, "api-server", "error"))
	httpx.Mount(e, []httpx.Module{arbitration.Module(ad)})
	return e
}

func (h *arbHarness) recuse(e *gin.Engine, user, key, arb, reason string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/arbitrations/"+arb+"/recuse",
		strings.NewReader(mustJSON(map[string]any{"reason": reason})))
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("Authorization", "Bearer "+user)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	return w
}

// panel is "<status>|<round>|<due_at>|<version>" of the case and its seats (members).
func (h *arbHarness) panel(arb string) (string, []string) {
	return h.str(`SELECT status || '|' || round || '|' || COALESCE(due_at::text, '-') || '|' || version FROM arbitrations
		WHERE id = $1`, arb), h.members(arb)
}

func errReason(t *testing.T, w *httptest.ResponseRecorder) (string, string) {
	t.Helper()
	var body struct {
		Code    string         `json:"code"`
		Details map[string]any `json:"details"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	r, _ := body.Details["reason"].(string)
	return body.Code, r
}

// TestFR_AR_6_E10_RecuseAndReplace_Integration: in awaiting_statements, arbitrator A recuses: 200 {"ok": true}; A's
// seat is recused with A's reason, the one other allowed user is drawn into an active seat; state, round and due_at
// stay, version + 1; nothing is posted and no event written. The same key replays the answer. A can no longer read the
// case, recuse again or vote (403), and is offered nothing; the replacement is offered recuse.
func TestFR_AR_6_E10_RecuseAndReplace_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c, arbs, _ := h.awaiting(100)
	extra := h.arbitrators(1)[0]
	e := h.scopedEngine(c.claim, append(slices.Clone(arbs), extra)...)
	before, _ := h.panel(c.arb)
	written := h.caseWritten(c)

	v := arbView(t, h.getArb(arbs[0], c.arb))
	assert.Contains(t, v.AllowedActions, oapi.ArbitrationViewAllowedActionsRecuse)
	key := ids.NewULID()
	w := h.recuse(e, arbs[0], key, c.arb, "  "+reasonRecuse+"\r\n")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.JSONEq(t, `{"ok":true}`, w.Body.String())

	after, seats := h.panel(c.arb)
	parts := strings.Split(before, "|")
	assert.Equal(t, strings.Join(parts[:3], "|")+"|"+incr(t, parts[3]), after, "same state, round and deadline; version + 1")
	want := []string{arbs[0] + "|recused|-", arbs[1] + "|active|-", arbs[2] + "|active|-", extra + "|active|-"}
	slices.Sort(want)
	assert.Equal(t, want, seats)
	assert.Equal(t, reasonRecuse, h.str(`SELECT recuse_reason FROM arbitration_members WHERE arbitration_id = $1
		AND arbitrator_id = $2`, c.arb, arbs[0]), "trimmed, as given")
	assert.Equal(t, written, h.caseWritten(c), "no posting, no event")

	again := h.recuse(e, arbs[0], key, c.arb, "  "+reasonRecuse+"\r\n")
	assert.Equal(t, http.StatusOK, again.Code)
	assert.Equal(t, "true", again.Header().Get("Idempotent-Replayed"))
	_, seatsAgain := h.panel(c.arb)
	assert.Equal(t, seats, seatsAgain, "the replay draws nobody")

	assert.Equal(t, http.StatusForbidden, h.recuse(e, arbs[0], ids.NewULID(), c.arb, reasonRecuse).Code, "E10: recused for good")
	assert.Equal(t, http.StatusForbidden, h.getArb(arbs[0], c.arb).Code, "a recused arbitrator cannot read the case")
	h.exec(`UPDATE arbitrations SET status = 'deciding', round = 3 WHERE id = $1`, c.arb)
	assert.Equal(t, http.StatusForbidden, h.vote(arbs[0], ids.NewULID(), c.arb, "poster", reasonPoster).Code, "nor vote")
	rv := arbView(t, h.getArb(extra, c.arb))
	assert.Equal(t, []oapi.ArbitrationViewAllowedActions{oapi.ArbitrationViewAllowedActionsVote, oapi.ArbitrationViewAllowedActionsRecuse},
		rv.AllowedActions, "the replacement holds a full seat")
}

func incr(t *testing.T, s string) string {
	t.Helper()
	n, err := strconv.Atoi(s)
	require.NoError(t, err)
	return strconv.Itoa(n + 1)
}

// TestFR_AR_6_E10_RecusedNeverDrawnAgain_Integration: five allowed users A–E, A, B, C seated. A recuses → D; D recuses
// → E (A is allowed but excluded: a recused member never re-enters the case); E recuses → nobody is left: 409
// ILLEGAL_STATE_TRANSITION with details.reason no_replacement and nothing written, E stays seated.
func TestFR_AR_6_E10_RecusedNeverDrawnAgain_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(100)
	all := h.arbitrators(5) // ascending
	seated, spare := all[:3], all[3:]
	res, err := h.assigner(c.claim, seated...).Assign(context.Background(), h.pool, c.arb)
	require.NoError(t, err)
	require.Equal(t, seated, res.ArbitratorIDs)
	e := h.scopedEngine(c.claim, all...)

	require.Equal(t, http.StatusOK, h.recuse(e, seated[0], ids.NewULID(), c.arb, reasonRecuse).Code)
	first, second := spare[0], spare[1] // D or E is drawn (weighted random); the other one is the only one left
	if h.count(`SELECT count(*) FROM arbitration_members WHERE arbitration_id = $1 AND arbitrator_id = $2`, c.arb, first) == 0 {
		first, second = second, first
	}
	require.Equal(t, http.StatusOK, h.recuse(e, first, ids.NewULID(), c.arb, reasonRecuse).Code, "the first replacement may recuse too")
	_, seats := h.panel(c.arb)
	want := []string{seated[0] + "|recused|-", seated[1] + "|active|-", seated[2] + "|active|-", first + "|recused|-", second + "|active|-"}
	slices.Sort(want)
	assert.Equal(t, want, seats, "A is allowed but never drawn again")

	before, _ := h.panel(c.arb)
	w := h.recuse(e, second, ids.NewULID(), c.arb, reasonRecuse)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	code, reason := errReason(t, w)
	assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), code)
	assert.Equal(t, "no_replacement", reason)
	after, seatsAfter := h.panel(c.arb)
	assert.Equal(t, before, after, "nothing written")
	assert.Equal(t, seats, seatsAfter, "E keeps the seat")
}

// TestFR_AR_6_E10_RecuseRules_Integration: who may recuse and when. A guest 401; malformed or unknown id 404; the poster,
// the taker and a stranger 403; a reason shorter than 5 characters 400; an arbitrator who voted 409 (already_voted)
// while one who has not may still recuse in deciding; a closed case 409; a banned arbitrator ACCOUNT_BANNED. Every
// refusal writes nothing.
func TestFR_AR_6_E10_RecuseRules_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(100)
	arbs := h.arbitrators(3)
	spare := h.arbitrators(2)
	e := h.scopedEngine(c.claim, append(slices.Clone(arbs), spare...)...)
	assert.Equal(t, http.StatusForbidden, h.recuse(e, arbs[0], ids.NewULID(), c.arb, reasonRecuse).Code, "accepted: no seat yet")
	got := h.deciding(c, arbs)
	before, seats := h.panel(c.arb)

	for _, tc := range []struct {
		name, user, arb, reason string
		want                    int
	}{
		{"guest", "", c.arb, reasonRecuse, http.StatusUnauthorized},
		{"malformed id", got[0], "not-a-ulid", reasonRecuse, http.StatusNotFound},
		{"unknown id", got[0], ids.NewULID(), reasonRecuse, http.StatusNotFound},
		{"poster", c.poster, c.arb, reasonRecuse, http.StatusForbidden},
		{"taker", c.taker, c.arb, reasonRecuse, http.StatusForbidden},
		{"stranger", h.user(), c.arb, reasonRecuse, http.StatusForbidden},
		{"reason too short", got[0], c.arb, " 四个字啊 ", http.StatusBadRequest},
		{"reason too long", got[0], c.arb, strings.Repeat("长", 501), http.StatusBadRequest},
		{"reason too long as sent, short enough trimmed", got[0], c.arb, strings.Repeat("长", 499) + "   ", http.StatusBadRequest},
	} {
		w := h.recuse(e, tc.user, ids.NewULID(), tc.arb, tc.reason)
		assert.Equal(t, tc.want, w.Code, "%s: %s", tc.name, w.Body.String())
	}
	w := h.recuse(e, got[0], "", c.arb, reasonRecuse) // conventions §6: a POST that changes state needs the key
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	code, _ := errReason(t, w)
	assert.Equal(t, string(oapi.IDEMPOTENCYKEYREQUIRED), code)
	after, seatsAfter := h.panel(c.arb)
	assert.Equal(t, before, after)
	assert.Equal(t, seats, seatsAfter)

	require.Equal(t, http.StatusOK, h.vote(got[0], ids.NewULID(), c.arb, "poster", reasonPoster).Code)
	w = h.recuse(e, got[0], ids.NewULID(), c.arb, reasonRecuse)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	_, reason := errReason(t, w)
	assert.Equal(t, "already_voted", reason)
	assert.NotContains(t, arbView(t, h.getArb(got[0], c.arb)).AllowedActions, oapi.ArbitrationViewAllowedActionsRecuse)

	// In deciding due_at is the arbitrators' voting deadline: one hour before it a recusal restarts it at now +
	// deciding_hours, so the replacement has the full time to vote (review finding 1).
	med, err := h.asvc.LoadMediation(context.Background())
	require.NoError(t, err)
	h.clk.Advance(47 * time.Hour)
	require.Equal(t, http.StatusOK, h.recuse(e, got[1], ids.NewULID(), c.arb, reasonRecuse).Code, "deciding, not voted")
	assert.Equal(t, "deciding|3", h.str(`SELECT status || '|' || round FROM arbitrations WHERE id = $1`, c.arb))
	var dueAt time.Time
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT due_at FROM arbitrations WHERE id = $1`, c.arb).Scan(&dueAt))
	assert.True(t, h.clk.Now().Add(med.DecidingTime).Equal(dueAt), "due_at %v, want now + %v", dueAt, med.DecidingTime)
	assert.Equal(t, int64(3), h.count(`SELECT count(*) FROM arbitration_members WHERE arbitration_id = $1 AND status = 'active'`, c.arb))

	h.exec(`UPDATE arbitrations SET status = 'closed', outcome = 'poster', closed_by = 'vote', due_at = NULL WHERE id = $1`, c.arb)
	w = h.recuse(e, got[2], ids.NewULID(), c.arb, reasonRecuse)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	code, _ = errReason(t, w)
	assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), code)

	h.accts.Ban(got[2])
	w = h.recuse(e, got[2], ids.NewULID(), c.arb, reasonRecuse)
	assert.Equal(t, http.StatusForbidden, w.Code, "banned")
	code, _ = errReason(t, w)
	assert.Equal(t, string(oapi.ACCOUNTBANNED), code)
}

// TestFR_AR_6_OneVotePerSeat_Integration: after a recusal in deciding the replacement votes; the case closes for the
// taker (B14) with 2 of the 3 active seats; the recused seat holds no vote and is paid nothing (CI-A-024: a recused
// member's compensation stays 0), the three active seats are paid, every member has at most one vote, and the
// reconciliation of the parties and all four members is clean.
func TestFR_AR_6_OneVotePerSeat_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	c := h.accepted(200) // hold 40 = 20 + 3×6 + 2
	arbs := h.arbitrators(3)
	extra := h.arbitrators(1)[0]
	e := h.scopedEngine(c.claim, append(slices.Clone(arbs), extra)...)
	got := h.deciding(c, arbs)
	require.Equal(t, http.StatusOK, h.vote(got[0], ids.NewULID(), c.arb, "taker", reasonTaker).Code)
	require.Equal(t, http.StatusOK, h.recuse(e, got[1], ids.NewULID(), c.arb, reasonRecuse).Code)
	w := h.vote(extra, ids.NewULID(), c.arb, "taker", reasonTaker)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, oapi.ArbitrationViewStatusClosed, arbView(t, w).Status)

	assert.Equal(t, int64(0), h.count(`SELECT count(*) FROM (SELECT arbitrator_id FROM arbitration_members WHERE arbitration_id = $1
		AND vote IS NOT NULL GROUP BY arbitrator_id HAVING count(*) > 1) x`, c.arb), "one vote per seat")
	assert.Equal(t, "recused|-|0", h.str(`SELECT status || '|' || COALESCE(vote, '-') || '|' || compensation FROM arbitration_members
		WHERE arbitration_id = $1 AND arbitrator_id = $2`, c.arb, got[1]))
	for _, a := range []string{got[0], got[2], extra} {
		assert.Equal(t, "6", h.str(`SELECT compensation::text FROM arbitration_members WHERE arbitration_id = $1 AND arbitrator_id = $2`, c.arb, a))
		assert.Equal(t, int64(6), h.balance(a, "available"))
	}
	assert.Zero(t, h.balance(got[1], "available"), "the recused seat is not paid")
	assert.Empty(t, h.reconciledWith(c, got[0], got[1], got[2], extra))
	requireGlobalLedgerInvariants(t, h.pool)
}

// TestFR_AR_6_E10_ConcurrentRecusals_Integration: 12 recusals (4 per arbitrator, 12 keys) on a pool of 2 connections
// (AGENTS.md §8), three spare arbitrators: each arbitrator recuses once (3 × 200, 9 × 403); the three spares take the
// three seats; the case ends with exactly three active seats and three recused ones, nobody seated twice.
func TestFR_AR_6_E10_ConcurrentRecusals_Integration(t *testing.T) {
	h := newArbHarness(t, 2)
	c, arbs, _ := h.awaiting(100)
	spare := h.arbitrators(3)
	e := h.scopedEngine(c.claim, append(slices.Clone(arbs), spare...)...)

	var wg sync.WaitGroup
	codes := make([]int, 12)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = h.recuse(e, arbs[i%3], ids.NewULID(), c.arb, reasonRecuse).Code
		}(i)
	}
	wg.Wait()
	n := map[int]int{}
	for _, code := range codes {
		n[code]++
	}
	assert.Equal(t, map[int]int{http.StatusOK: 3, http.StatusForbidden: 9}, n)
	_, seats := h.panel(c.arb)
	want := []string{}
	for _, a := range arbs {
		want = append(want, a+"|recused|-")
	}
	for _, s := range spare {
		want = append(want, s+"|active|-")
	}
	slices.Sort(want)
	assert.Equal(t, want, seats)
	assert.Equal(t, "awaiting_statements", h.str(`SELECT status FROM arbitrations WHERE id = $1`, c.arb))
}

// TestFR_AR_6_OneConnection_Integration: the recusal transaction takes no second pool connection (AGENTS.md §8): with
// a pool of 1 the call still completes (a second checkout would wait until the 10 s deadline and fail).
func TestFR_AR_6_OneConnection_Integration(t *testing.T) {
	h := newArbHarness(t, 1)
	c, arbs, _ := h.awaiting(100)
	extra := h.arbitrators(1)[0]
	ad := h.ad
	ad.Arbitrators = scopedArbitrators{allow: map[string]bool{arbs[0]: true, arbs[1]: true, arbs[2]: true, extra: true}, claim: c.claim}
	svc := arbitration.NewService(ad)
	cfg, err := svc.LoadConfig(context.Background()) // before the transaction, as the handler does
	require.NoError(t, err)
	med, err := svc.LoadMediation(context.Background())
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	require.NoError(t, db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		_, err := svc.Recuse(ctx, tx, arbs[0], c.arb, reasonRecuse, cfg, med, h.clk.Now())
		return err
	}))
	assert.Equal(t, "active", h.str(`SELECT status FROM arbitration_members WHERE arbitration_id = $1 AND arbitrator_id = $2`, c.arb, extra))
}
