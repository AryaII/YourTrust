//go:build integration

package ledger

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// testEvidences is the test Evidences: the same facts and locks as cmd/internal/adapters.Evidences in one statement
// (a fixture read of B's tables; the module cannot import cmd/). The production adapter, with its claim → evidence →
// user lock order, has its own tests in cmd/api (TestFR_CL_6_AdapterEvidences*).
type testEvidences struct{}

func (testEvidences) ForTip(ctx context.Context, tx pgx.Tx, id string) (EvidenceFacts, error) {
	var f EvidenceFacts
	err := tx.QueryRow(ctx, `SELECT e.author_id, e.status = 'folded', c.status = 'folded', u.status = 'banned', u.kind = 'ai'
		FROM evidences e JOIN claims c ON c.id = e.claim_id JOIN users u ON u.id = e.author_id
		WHERE e.id = $1 FOR SHARE OF e, c, u`, id).Scan(&f.AuthorID, &f.EvidenceFolded, &f.ClaimFolded, &f.AuthorBanned, &f.AuthorAI)
	if errors.Is(err, pgx.ErrNoRows) {
		return EvidenceFacts{}, ErrEvidenceNotFound
	}
	return f, err
}

func (testEvidences) Authors(ctx context.Context, tx pgx.Tx, ids []string) (map[string]string, error) {
	out := map[string]string{}
	rows, err := tx.Query(ctx, `SELECT id, author_id FROM evidences WHERE id = ANY($1::bpchar[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, a string
		if err := rows.Scan(&id, &a); err != nil {
			return nil, err
		}
		out[id] = a
	}
	return out, rows.Err()
}

// lyingEvidences names someone else as the author, so only the trigger trg_tips_not_self can stop a self-tip.
type lyingEvidences struct{ testEvidences }

func (lyingEvidences) ForTip(context.Context, pgx.Tx, string) (EvidenceFacts, error) {
	return EvidenceFacts{AuthorID: "01JZZZZZZZZZZZZZZZZZZZZZZZ"}, nil
}

func (h *harness) tip(user, key, evidence string, body any) *httptest.ResponseRecorder {
	return h.do(http.MethodPost, "/api/v1/evidences/"+evidence+"/tips", user, key, body)
}

// tipWorld is a funded tipper (100 points) and an evidence by another user.
func (h *harness) tipWorld() (tipper, author, evidence string) {
	tipper, author = h.user(), h.user()
	h.fund(tipper, 10)
	return tipper, author, testenv.NewEvidence(h.t, h.pool, author)
}

func (h *harness) tipRows(evidence string) int64 {
	return h.count(`SELECT count(*) FROM tips WHERE evidence_id = $1`, evidence)
}

func (h *harness) tipTxns(tipper string) int64 {
	return h.count(`SELECT count(*) FROM ledger_txns WHERE biz_type = 'tip' AND biz_key LIKE $1`, "tip:"+tipper+".%")
}

// reputation counts the reputation rows of users (events and scores).
func (h *harness) reputation(users ...string) int64 {
	return h.count(`SELECT (SELECT count(*) FROM reputation_events WHERE user_id = ANY($1::bpchar[]))
		+ (SELECT count(*) FROM user_domain_reputation WHERE user_id = ANY($1::bpchar[]))`, users)
}

// TestFR_CL_6_TipMovesPoints: P-TIP moves amount from the tipper's available to the author's available, in one
// balanced txn with a ledger.posted outbox row; the tips row is written; reputation is not touched; the response
// carries tip_id, amount and the tipper's available after the tip.
func TestFR_CL_6_TipMovesPoints_Integration(t *testing.T) {
	h := newHarness(t)
	tipper, author, ev := h.tipWorld()
	repBefore := h.reputation(tipper, author)

	w := h.tip(tipper, newKey(), ev, map[string]any{"amount": 30})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	r := decode[map[string]any](t, w)
	require.EqualValues(t, 30, r["amount"])
	require.EqualValues(t, 70, r["available_after"])
	tipID := r["tip_id"].(string)

	require.EqualValues(t, 70, h.balance(tipper, KindAvailable))
	require.EqualValues(t, 30, h.balance(author, KindAvailable))
	require.EqualValues(t, 0, h.balance(tipper, KindFrozen))
	require.EqualValues(t, 0, h.balance(author, KindFrozen))
	require.EqualValues(t, 1, h.count(`SELECT count(*) FROM tips WHERE id = $1 AND evidence_id = $2 AND from_user = $3 AND amount = 30`,
		tipID, ev, tipper))
	require.EqualValues(t, 1, h.count(`SELECT count(*) FROM ledger_txns WHERE biz_type = 'tip' AND ref_type = 'tip' AND ref_id = $1`, tipID))
	require.EqualValues(t, 2, h.count(`SELECT count(*) FROM ledger_entries WHERE ref_type = 'tip' AND ref_id = $1`, tipID))
	require.EqualValues(t, 1, h.count(`SELECT count(*) FROM outbox_events WHERE event_type = 'ledger.posted' AND payload->'payload'->>'ref_id' = $1`, tipID))
	require.Equal(t, repBefore, h.reputation(tipper, author), "a tip has no reputation effect")
	requireLedgerInvariants(t, h.pool)

	// both wallets show the line
	for _, u := range []string{tipper, author} {
		w = h.do(http.MethodGet, "/api/v1/wallet/ledger", u, "", nil)
		require.Equal(t, http.StatusOK, w.Code)
		items := decode[map[string]any](t, w)["items"].([]any)
		require.Equal(t, "证据打赏", items[0].(map[string]any)["description"], u)
	}
}

// TestFR_CL_6_ReplaySameKey: the same request with the same Idempotency-Key answers the first response with
// Idempotent-Replayed and posts once; with Redis and without it (Redis is only an accelerator).
func TestFR_CL_6_ReplaySameKey_Integration(t *testing.T) {
	for name, mk := range map[string]func(*testing.T) *harness{"redis": newHarness, "no-redis": newHarnessWithoutRedis} {
		t.Run(name, func(t *testing.T) {
			h := mk(t)
			tipper, author, ev := h.tipWorld()
			key := newKey()
			first := h.tip(tipper, key, ev, map[string]any{"amount": 25})
			require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
			again := h.tip(tipper, key, ev, map[string]any{"amount": 25})
			require.Equal(t, http.StatusCreated, again.Code, again.Body.String())
			require.Equal(t, "true", again.Header().Get("Idempotent-Replayed"))
			require.JSONEq(t, first.Body.String(), again.Body.String())
			require.EqualValues(t, 75, h.balance(tipper, KindAvailable))
			require.EqualValues(t, 25, h.balance(author, KindAvailable))
			require.EqualValues(t, 1, h.tipRows(ev))
			require.EqualValues(t, 1, h.tipTxns(tipper))
		})
	}
}

// TestFR_CL_6_ConcurrentSameKey: 12 copies of one request with one key on a pool of 2 connections: exactly one
// tip and one posting; every 2xx answer is the same tip; the others are 409 REQUEST_IN_PROGRESS.
func TestFR_CL_6_ConcurrentSameKey_Integration(t *testing.T) {
	for name, red := range map[string]bool{"redis": true, "no-redis": false} {
		t.Run(name, func(t *testing.T) {
			h := buildHarness(t, red, 2)
			tipper, author, ev := h.tipWorld()
			key := newKey()
			res := h.burst(12, func(int) *httptest.ResponseRecorder {
				return h.tip(tipper, key, ev, map[string]any{"amount": 10})
			})
			tipIDs := map[string]bool{}
			for _, w := range res {
				switch w.Code {
				case http.StatusCreated:
					tipIDs[decode[map[string]any](t, w)["tip_id"].(string)] = true
				case http.StatusConflict:
					require.Equal(t, "REQUEST_IN_PROGRESS", errCode(t, w), w.Body.String())
				default:
					t.Fatalf("unexpected %d %s", w.Code, w.Body.String())
				}
			}
			require.Len(t, tipIDs, 1, "every success is the same tip")
			require.EqualValues(t, 90, h.balance(tipper, KindAvailable))
			require.EqualValues(t, 10, h.balance(author, KindAvailable))
			require.EqualValues(t, 1, h.tipRows(ev))
			require.EqualValues(t, 1, h.tipTxns(tipper))
			requireLedgerInvariants(t, h.pool)
		})
	}
}

// TestFR_CL_6_ReplayAfterStoredResponseExpired: when the stored response of the key is gone (idempotency_keys keeps
// it 7 days), the unique tips.idem_key and the posting key still make a retry pay nothing: same tip, same balances.
// The same key with another amount is then 422 IDEMPOTENCY_KEY_REUSED and changes nothing.
func TestFR_CL_6_ReplayAfterStoredResponseExpired_Integration(t *testing.T) {
	h := newHarness(t)
	tipper, author, ev := h.tipWorld()
	key := newKey()
	first := h.tip(tipper, key, ev, map[string]any{"amount": 40})
	require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
	tipID := decode[map[string]any](t, first)["tip_id"].(string)

	forget := func() {
		_, err := h.pool.Exec(context.Background(), `DELETE FROM idempotency_keys WHERE user_id = $1 AND key = $2`, tipper, key)
		require.NoError(t, err)
	}
	forget()
	again := h.tip(tipper, key, ev, map[string]any{"amount": 40})
	require.Equal(t, http.StatusCreated, again.Code, again.Body.String())
	r := decode[map[string]any](t, again)
	require.Equal(t, tipID, r["tip_id"])
	require.EqualValues(t, 60, r["available_after"])
	require.EqualValues(t, 60, h.balance(tipper, KindAvailable))
	require.EqualValues(t, 40, h.balance(author, KindAvailable))

	forget()
	other := h.tip(tipper, key, ev, map[string]any{"amount": 41})
	require.Equal(t, http.StatusUnprocessableEntity, other.Code, other.Body.String())
	require.Equal(t, "IDEMPOTENCY_KEY_REUSED", errCode(t, other))
	require.EqualValues(t, 60, h.balance(tipper, KindAvailable))
	require.EqualValues(t, 1, h.tipRows(ev))
	require.EqualValues(t, 1, h.tipTxns(tipper))
	requireLedgerInvariants(t, h.pool)
}

// TestFR_CL_6_SameKeyOtherBody: one key, another amount → 422 IDEMPOTENCY_KEY_REUSED, nothing posted again.
func TestFR_CL_6_SameKeyOtherBody_Integration(t *testing.T) {
	h := newHarness(t)
	tipper, _, ev := h.tipWorld()
	key := newKey()
	require.Equal(t, http.StatusCreated, h.tip(tipper, key, ev, map[string]any{"amount": 5}).Code)
	w := h.tip(tipper, key, ev, map[string]any{"amount": 6})
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	require.Equal(t, "IDEMPOTENCY_KEY_REUSED", errCode(t, w))
	require.EqualValues(t, 95, h.balance(tipper, KindAvailable))
}

// TestFR_CL_6_TwoUsersSameKey: an Idempotency-Key is scoped to its user, so two tippers who send the same key both
// pay (tips.idem_key and the posting key carry the tipper id, CI-A-016).
func TestFR_CL_6_TwoUsersSameKey_Integration(t *testing.T) {
	h := newHarness(t)
	a, author, ev := h.tipWorld()
	b := h.user()
	h.fund(b, 10)
	key := newKey()
	require.Equal(t, http.StatusCreated, h.tip(a, key, ev, map[string]any{"amount": 7}).Code)
	w := h.tip(b, key, ev, map[string]any{"amount": 7})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.EqualValues(t, 14, h.balance(author, KindAvailable))
	require.EqualValues(t, 2, h.tipRows(ev))
}

// TestFR_CL_6_OwnEvidenceForbidden: tipping one's own evidence → 403 FORBIDDEN; no tips row, no posting, no stored key.
func TestFR_CL_6_OwnEvidenceForbidden_Integration(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	h.fund(u, 10)
	ev := testenv.NewEvidence(t, h.pool, u)
	w := h.tip(u, newKey(), ev, map[string]any{"amount": 10})
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Equal(t, "FORBIDDEN", errCode(t, w))
	require.Equal(t, "不能打赏自己的证据", decode[map[string]any](t, w)["message"])
	require.EqualValues(t, 100, h.balance(u, KindAvailable))
	require.EqualValues(t, 0, h.tipRows(ev))
	require.EqualValues(t, 0, h.tipTxns(u))
	require.EqualValues(t, 1, h.count(`SELECT count(*) FROM idempotency_keys WHERE user_id = $1`, u),
		"only the top-up's key is stored")
}

// TestFR_CL_6_OwnEvidenceTriggerBackstop: if the author lookup were wrong, the trigger trg_tips_not_self still
// refuses the tips row, and the answer is the same 403 with nothing written.
func TestFR_CL_6_OwnEvidenceTriggerBackstop_Integration(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	h.fund(u, 10)
	ev := testenv.NewEvidence(t, h.pool, u)
	svc := *h.svc
	svc.Evidences = lyingEvidences{}
	cfg, err := svc.TipConfig(context.Background())
	require.NoError(t, err)
	err = db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		_, err := svc.Tip(context.Background(), tx, cfg, u, newKey(), ev, "10")
		return err
	})
	require.ErrorIs(t, err, errTipOwnEvidence)
	require.EqualValues(t, 100, h.balance(u, KindAvailable))
	require.EqualValues(t, 0, h.tipRows(ev))
}

// TestFR_CL_6_UnknownEvidence: an unknown or malformed evidence id → 404 NOT_FOUND, nothing written.
func TestFR_CL_6_UnknownEvidence_Integration(t *testing.T) {
	h := newHarness(t)
	tipper, _, _ := h.tipWorld()
	for _, ev := range []string{"01JZZZZZZZZZZZZZZZZZZZZZZZ", "not-a-ulid"} {
		w := h.tip(tipper, newKey(), ev, map[string]any{"amount": 10})
		require.Equal(t, http.StatusNotFound, w.Code, ev)
		require.Equal(t, "NOT_FOUND", errCode(t, w))
	}
	require.EqualValues(t, 100, h.balance(tipper, KindAvailable))
	require.EqualValues(t, 0, h.tipTxns(tipper))
}

// TestFR_CL_6_AmountLimits: amount must be an integer in [tip.min_points, tip.max_points] (1..1000 by the seed);
// the bounds pass, everything else is 400 VALIDATION_FAILED on field amount and moves nothing.
func TestFR_CL_6_AmountLimits_Integration(t *testing.T) {
	h := newHarness(t)
	tipper, author, ev := h.tipWorld()
	h.fund(tipper, 100) // 1100 points: enough for the upper bound
	for _, body := range []string{`{"amount":0}`, `{"amount":-1}`, `{"amount":1001}`, `{"amount":1.5}`, `{"amount":"10"}`,
		`{"amount":1e2}`, `{}`, `{"amount":null}`, `[]`, `not json`} {
		w := h.tip(tipper, newKey(), ev, body)
		require.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", body, w.Body.String())
		require.Equal(t, "VALIDATION_FAILED", errCode(t, w), body)
	}
	require.EqualValues(t, 0, h.balance(author, KindAvailable))
	for _, amount := range []int{1, 1000} {
		w := h.tip(tipper, newKey(), ev, map[string]any{"amount": amount})
		require.Equal(t, http.StatusCreated, w.Code, "%d: %s", amount, w.Body.String())
	}
	require.EqualValues(t, 1001, h.balance(author, KindAvailable))
	require.EqualValues(t, 99, h.balance(tipper, KindAvailable))
}

// TestFR_CL_6_InsufficientBalance: available < amount → 409 INSUFFICIENT_BALANCE with required/available; no tips
// row, no posting; a later top-up and a retry with the same key then succeed (errors are not stored).
func TestFR_CL_6_InsufficientBalance_Integration(t *testing.T) {
	h := newHarness(t)
	tipper, author, ev := h.tipWorld()
	key := newKey()
	w := h.tip(tipper, key, ev, map[string]any{"amount": 101})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	b := decode[map[string]any](t, w)
	require.Equal(t, "INSUFFICIENT_BALANCE", b["code"])
	require.Equal(t, map[string]any{"required": float64(101), "available": float64(100)}, b["details"])
	require.EqualValues(t, 0, h.tipRows(ev))
	require.EqualValues(t, 0, h.tipTxns(tipper))

	h.fund(tipper, 10)
	w = h.tip(tipper, key, ev, map[string]any{"amount": 101})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.EqualValues(t, 99, h.balance(tipper, KindAvailable))
	require.EqualValues(t, 101, h.balance(author, KindAvailable))
}

// TestFR_CL_6_ConcurrentSpendOneBalance: 12 tips of 60 with different keys race for 100 points on a pool of 2:
// exactly one wins, the rest are 409 INSUFFICIENT_BALANCE, and no balance goes negative.
func TestFR_CL_6_ConcurrentSpendOneBalance_Integration(t *testing.T) {
	h := newHarnessMaxConns(t, 2)
	tipper, author, ev := h.tipWorld()
	res := h.burst(12, func(int) *httptest.ResponseRecorder {
		return h.tip(tipper, newKey(), ev, map[string]any{"amount": 60})
	})
	won := 0
	for _, w := range res {
		switch w.Code {
		case http.StatusCreated:
			won++
		case http.StatusConflict:
			require.Equal(t, "INSUFFICIENT_BALANCE", errCode(t, w), w.Body.String())
		default:
			t.Fatalf("unexpected %d %s", w.Code, w.Body.String())
		}
	}
	require.Equal(t, 1, won)
	require.EqualValues(t, 40, h.balance(tipper, KindAvailable))
	require.EqualValues(t, 60, h.balance(author, KindAvailable))
	require.EqualValues(t, 1, h.tipRows(ev))
	requireLedgerInvariants(t, h.pool)
}

// TestFR_CL_6_MutualTipsNoDeadlock: two users tip each other's evidence at the same time, many rounds, on a pool of
// 2: the accounts are locked in ascending id order, so every tip succeeds and nothing deadlocks.
func TestFR_CL_6_MutualTipsNoDeadlock_Integration(t *testing.T) {
	h := newHarnessMaxConns(t, 2)
	a, b := h.user(), h.user()
	h.fund(a, 10)
	h.fund(b, 10)
	evA, evB := testenv.NewEvidence(t, h.pool, a), testenv.NewEvidence(t, h.pool, b)
	res := h.burst(12, func(i int) *httptest.ResponseRecorder {
		if i%2 == 0 {
			return h.tip(a, newKey(), evB, map[string]any{"amount": 1})
		}
		return h.tip(b, newKey(), evA, map[string]any{"amount": 1})
	})
	for _, w := range res {
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	}
	require.EqualValues(t, 100, h.balance(a, KindAvailable))
	require.EqualValues(t, 100, h.balance(b, KindAvailable))
	require.EqualValues(t, 12, h.tipRows(evA)+h.tipRows(evB))
	requireLedgerInvariants(t, h.pool)
}

// TestFR_CL_6_BannedAndGuest: a guest gets 401 LOGIN_REQUIRED; a banned tipper gets 403 ACCOUNT_BANNED; a missing
// Idempotency-Key is 400 IDEMPOTENCY_KEY_REQUIRED. None of them moves a point.
func TestFR_CL_6_BannedAndGuest_Integration(t *testing.T) {
	h := newHarness(t)
	tipper, author, ev := h.tipWorld()
	w := h.tip("", newKey(), ev, map[string]any{"amount": 1})
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Equal(t, "LOGIN_REQUIRED", errCode(t, w))
	w = h.tip(tipper, "", ev, map[string]any{"amount": 1})
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Equal(t, "IDEMPOTENCY_KEY_REQUIRED", errCode(t, w))
	h.deps.Gates.Accounts.(interface{ Ban(string) }).Ban(tipper)
	w = h.tip(tipper, newKey(), ev, map[string]any{"amount": 1})
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Equal(t, "ACCOUNT_BANNED", errCode(t, w))
	require.EqualValues(t, 100, h.balance(tipper, KindAvailable))
	require.EqualValues(t, 0, h.balance(author, KindAvailable))
}

// TestFR_CL_6_TipTotals: TipTotals sums the tips per evidence in one query; an evidence without tips is absent.
func TestFR_CL_6_TipTotals_Integration(t *testing.T) {
	h := newHarness(t)
	tipper, author, ev := h.tipWorld()
	quiet := testenv.NewEvidence(t, h.pool, author)
	for _, n := range []int{3, 4} {
		require.Equal(t, http.StatusCreated, h.tip(tipper, newKey(), ev, map[string]any{"amount": n}).Code)
	}
	got, err := TipTotals(context.Background(), h.pool, []string{ev, quiet})
	require.NoError(t, err)
	require.Equal(t, map[string]int64{ev: 7}, got)
	got, err = TipTotals(context.Background(), h.pool, nil)
	require.NoError(t, err)
	require.Empty(t, got)
}

// burst runs n calls of fn at once (released together) and returns the responses; it fails the test if they do not
// finish within 30 s (a deadlock or a starved pool would hang).
func (h *harness) burst(n int, fn func(i int) *httptest.ResponseRecorder) []*httptest.ResponseRecorder {
	h.t.Helper()
	out := make([]*httptest.ResponseRecorder, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			out[i] = fn(i)
		}(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	close(start)
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		h.t.Fatal("burst did not finish in 30 s")
	}
	return out
}
