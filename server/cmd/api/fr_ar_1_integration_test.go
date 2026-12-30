//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/arbitration"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// FR-AR-1 (PRD 3.5): the taker of a rejected mode=human bounty asks for arbitration once (E6); B13 and A1 commit in
// one transaction; no points move and the poster's balance is never read, because the 20 % hold was frozen at publish
// (CI-022). The tests mount module bounty and module arbitration with the production wiring (withArbitration).

type arbHarness struct {
	t     *testing.T
	pool  *pgxpool.Pool
	clk   *clock.Fake
	e     *gin.Engine
	bsvc  *bounty.Service // drives B9 as the ai-result consumer does
	accts *authtest.Accounts
	asvc  *arbitration.Service // same deps as the mounted module: Request on a test transaction
	ad    arbitration.Deps     // the deps the module was mounted with (FR-AR-2 builds scoped services from them)
}

// newArbHarness uses the shared test pool, or its own pool of maxConns connections when maxConns > 0 (AGENTS.md §8).
func newArbHarness(t *testing.T, maxConns int32) *arbHarness {
	t.Helper()
	pool := testenv.PG(t)
	if maxConns > 0 {
		cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
		require.NoError(t, err)
		cfg.MaxConns = maxConns
		pool, err = pgxpool.NewWithConfig(context.Background(), cfg)
		require.NoError(t, err)
		t.Cleanup(pool.Close)
	}
	rdb, n := testenv.Redis(t)
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
	log := logging.NewTo(io.Discard, "api-server", "error")
	accts := &authtest.Accounts{}
	bd := bounty.Deps{Pool: pool, Redis: rdb, NS: n, Clock: clk, Gates: authtest.Gates(accts), Log: log,
		Directory: sqlDirectory{}, Materials: bountyMaterials{fakeClaimMaterials{}}}
	bd, ad := withArbitration(bd)
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{bounty.Module(bd), arbitration.Module(ad)})
	return &arbHarness{t: t, pool: pool, clk: clk, e: e, bsvc: bounty.NewService(bd), accts: accts,
		asvc: arbitration.NewService(ad), ad: ad}
}

func (h *arbHarness) user() string { return testenv.NewUser(h.t, h.pool, "human") }

// taker is a human with reputation 100 in health, the domain of testenv claims (above every reward tier).
func (h *arbHarness) taker() string {
	u := h.user()
	_, err := h.pool.Exec(context.Background(), `INSERT INTO user_domain_reputation (id, user_id, domain, score)
		VALUES ($1, $2, 'health'::yt_domain, 100)`, ids.NewULID(), u)
	require.NoError(h.t, err)
	return u
}

func (h *arbHarness) fund(user string, points int64) {
	h.t.Helper()
	p := ledger.NewPoster(h.clk, outbox.ProducerServer)
	require.NoError(h.t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		_, err := p.Post(context.Background(), tx, ledger.TopupPosting(ids.NewULID(), user, points))
		return err
	}))
}

// send is goroutine-safe (no require). user "" sends no Authorization, key "" no Idempotency-Key.
func (h *arbHarness) send(method, path, user, key, body string) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != "" {
		rd = bytes.NewBufferString(body)
	}
	req := httptest.NewRequestWithContext(context.Background(), method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("Authorization", "Bearer "+user)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	return w
}

func (h *arbHarness) step(path, user, body string, want int) {
	h.t.Helper()
	w := h.send(http.MethodPost, path, user, ids.NewULID(), body)
	require.Equal(h.t, want, w.Code, "%s: %s", path, w.Body.String())
}

func (h *arbHarness) request(user, key, bountyID string) *httptest.ResponseRecorder {
	return h.send(http.MethodPost, "/api/v1/bounties/"+bountyID+"/arbitration", user, key, "")
}

func (h *arbHarness) getArb(user, id string) *httptest.ResponseRecorder {
	return h.send(http.MethodGet, "/api/v1/arbitrations/"+id, user, "", "")
}

func (h *arbHarness) detail(user, bountyID string) oapi.BountyDetail {
	h.t.Helper()
	w := h.send(http.MethodGet, "/api/v1/bounties/"+bountyID, user, "", "")
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	var d oapi.BountyDetail
	require.NoError(h.t, json.Unmarshal(w.Body.Bytes(), &d))
	return d
}

func (h *arbHarness) count(sql string, args ...any) int64 {
	h.t.Helper()
	var n int64
	require.NoError(h.t, h.pool.QueryRow(context.Background(), sql, args...).Scan(&n))
	return n
}

func (h *arbHarness) str(sql string, args ...any) string {
	h.t.Helper()
	var s string
	require.NoError(h.t, h.pool.QueryRow(context.Background(), sql, args...).Scan(&s))
	return s
}

// balance is the user's account of kind (available or frozen); 0 when the account does not exist yet.
func (h *arbHarness) balance(user, kind string) int64 {
	return h.count(`SELECT COALESCE((SELECT balance FROM ledger_accounts WHERE owner_type = 'user' AND owner_id = $1
		AND kind = $2), 0)`, user, kind)
}

// arbBounty is a bounty moved through the real endpoints (B1, B2, B5, B11) and B9 to state.
type arbBounty struct{ poster, taker, id string }

// rejected publishes a mode=human bounty of reward with a poster funded with exactly reward + 1 + floor(reward×20/100)
// (so the poster's available balance is 0 afterwards), and takes it to rejected.
func (h *arbHarness) rejected(reward int64) arbBounty { return h.rejectedBy(h.user(), reward) }

// rejectedBy is rejected with a given poster (funded the same way). A test never moves a bounty to another poster by
// SQL: the hold would stay frozen on the old poster and break the ledger invariants that other packages check over the
// whole database (internal/bounty requireLedgerInvariants).
func (h *arbHarness) rejectedBy(poster string, reward int64) arbBounty {
	b := h.pendingAcceptanceBy(poster, reward)
	h.step("/api/v1/bounties/"+b.id+"/reject", b.poster, consReject, http.StatusOK)
	return b
}

// pendingAcceptance is rejected without the last step.
func (h *arbHarness) pendingAcceptance(reward int64) arbBounty {
	return h.pendingAcceptanceBy(h.user(), reward)
}

func (h *arbHarness) pendingAcceptanceBy(poster string, reward int64) arbBounty {
	h.t.Helper()
	b := h.inProgressBy(poster, reward)
	h.step("/api/v1/bounties/"+b.id+"/submit", b.taker, consSubmission, http.StatusOK)
	ctx := context.Background()
	tm, err := h.bsvc.TimingConfig(ctx)
	require.NoError(h.t, err)
	require.NoError(h.t, db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		row, err := bountydb.New(tx).LockBounty(ctx, b.id)
		if err != nil {
			return err
		}
		_, err = h.bsvc.ApplyWith(ctx, tx, row, bounty.TrigPrecheckPassed, nil, h.clk.Now(), bounty.Effects{Timing: tm})
		return err
	}))
	return b
}

func (h *arbHarness) inProgress(reward int64) arbBounty { return h.inProgressBy(h.user(), reward) }

func (h *arbHarness) inProgressBy(poster string, reward int64) arbBounty {
	h.t.Helper()
	b := arbBounty{poster: poster, taker: h.taker()}
	h.fund(b.poster, reward+1+reward*20/100)
	claim := testenv.NewClaim(h.t, h.pool, h.user(), false)
	w := h.send(http.MethodPost, "/api/v1/bounties", b.poster, ids.NewULID(), mustJSON(map[string]any{
		"claim_id": claim.ID, "reward": reward, "mode": "human", "acceptance_criteria": "需要提供原始出处链接和截图",
		"deadline": h.clk.Now().Add(10 * 24 * time.Hour).Format(time.RFC3339),
	}))
	require.Equal(h.t, http.StatusCreated, w.Code, w.Body.String())
	var d oapi.BountyDetail
	require.NoError(h.t, json.Unmarshal(w.Body.Bytes(), &d))
	b.id = d.Bounty.Id
	h.step("/api/v1/bounties/"+b.id+"/take", b.taker, "", http.StatusOK)
	return b
}

// written counts what a request could have written for bounty id: arbitrations, bounty_events, outbox rows, ledger
// txns of the bounty. A refused request leaves it unchanged.
func (h *arbHarness) written(id string) [4]int64 {
	return [4]int64{
		h.count(`SELECT count(*) FROM arbitrations WHERE bounty_id = $1`, id),
		h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id = $1`, id),
		h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id = $1`, id),
		h.count(`SELECT count(*) FROM ledger_txns WHERE ref_id = $1`, id),
	}
}

func arbView(t *testing.T, w *httptest.ResponseRecorder) oapi.ArbitrationView {
	t.Helper()
	var v oapi.ArbitrationView
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v), w.Body.String())
	arbSchemaCheck(t, w.Body.Bytes())
	return v
}

var (
	arbContractOnce sync.Once
	arbContract     *contract
)

// arbSchemaCheck validates body against ArbitrationView of api/openapi.yaml (the loader of the guest matrix test).
func arbSchemaCheck(t *testing.T, body []byte) {
	t.Helper()
	arbContractOnce.Do(func() { arbContract = loadContract(t) })
	require.NotNil(t, arbContract)
	doc := arbContract.doc
	var v any
	require.NoError(t, json.Unmarshal(body, &v))
	require.NoError(t, doc.Components.Schemas["ArbitrationView"].Value.VisitJSON(v), string(body))
}

// TestFR_AR_1_RequestArbitration_Integration: B13 + A1 in one transaction. The poster's available balance is 0 (the
// hold was frozen at publish) and the request still succeeds; no ledger txn is written and no balance moves; the case
// is accepted with the hold snapshot; bounty_events, bounty.status_changed and arbitration.opened are written; the
// bounty detail shows the arbitration id and no longer offers the action.
func TestFR_AR_1_RequestArbitration_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	b := h.rejected(200) // hold 40
	require.Equal(t, int64(0), h.balance(b.poster, "available"), "the poster has nothing left: no balance check (CI-022)")
	require.Equal(t, int64(240), h.balance(b.poster, "frozen"), "reward + hold frozen since publish")

	d := h.detail(b.taker, b.id)
	assert.Contains(t, d.AllowedActions, oapi.BountyDetailAllowedActionsRequestArbitration)
	assert.Nil(t, d.ArbitrationId)
	assert.NotContains(t, h.detail(b.poster, b.id).AllowedActions, oapi.BountyDetailAllowedActionsRequestArbitration)

	before := h.written(b.id)
	takerAvail, takerFrozen := h.balance(b.taker, "available"), h.balance(b.taker, "frozen")
	w := h.request(b.taker, ids.NewULID(), b.id)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	v := arbView(t, w)
	require.NotNil(t, v.BountyId)
	assert.Equal(t, b.id, *v.BountyId)
	assert.Nil(t, v.ClaimId)
	assert.Equal(t, oapi.ArbitrationViewKindBounty, v.Kind)
	assert.Equal(t, oapi.ArbitrationViewStatusAccepted, v.Status)
	assert.Equal(t, oapi.ArbitrationViewMyRoleTaker, v.MyRole)
	assert.Equal(t, 0, v.Round)
	assert.Equal(t, oapi.Points(40), v.CompensationHold)
	assert.Equal(t, oapi.Points(0), v.Compensation)
	assert.Nil(t, v.DueAt, "A2 (FR-AR-2) sets the statement deadline")
	assert.Nil(t, v.Outcome)
	assert.Nil(t, v.ClosedBy)
	assert.Empty(t, v.Members)
	assert.Empty(t, v.Rounds)
	assert.Empty(t, v.AllowedActions)

	// the money did not move
	assert.Equal(t, int64(0), h.balance(b.poster, "available"))
	assert.Equal(t, int64(240), h.balance(b.poster, "frozen"))
	assert.Equal(t, takerAvail, h.balance(b.taker, "available"))
	assert.Equal(t, takerFrozen, h.balance(b.taker, "frozen"))
	after := h.written(b.id)
	assert.Equal(t, [4]int64{before[0] + 1, before[1] + 1, before[2] + 2, before[3]}, after,
		"one arbitration, one bounty event, two outbox rows, no ledger txn")

	assert.Equal(t, "arbitrating", h.str(`SELECT status FROM bounties WHERE id = $1`, b.id))
	assert.Equal(t, "held", h.str(`SELECT hold_state FROM bounties WHERE id = $1`, b.id))
	assert.Equal(t, "rejected|arbitrating|user|"+b.taker+"|arbitration_requested", h.str(`SELECT from_status || '|' ||
		to_status || '|' || actor_type || '|' || actor_id || '|' || reason FROM bounty_events WHERE bounty_id = $1
		ORDER BY created_at DESC, id DESC LIMIT 1`, b.id))
	assert.Equal(t, "bounty|"+b.taker+"|accepted|40|0|0", h.str(`SELECT kind || '|' || requested_by || '|' || status || '|'
		|| compensation_hold || '|' || compensation || '|' || round FROM arbitrations WHERE id = $1`, v.Id))

	var opened struct {
		Topic, Key, Agg string
		Payload         map[string]any
	}
	var raw []byte
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT topic, partition_key, aggregate_type, payload->'payload'
		FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'arbitration.opened'`, b.id).
		Scan(&opened.Topic, &opened.Key, &opened.Agg, &raw))
	require.NoError(t, json.Unmarshal(raw, &opened.Payload))
	assert.Equal(t, "bounty.events", opened.Topic)
	assert.Equal(t, b.id, opened.Key)
	assert.Equal(t, "bounty", opened.Agg)
	assert.Equal(t, map[string]any{"arbitration_id": v.Id, "bounty_id": b.id, "compensation_hold": float64(40)}, opened.Payload)
	assert.Equal(t, `{"reason": "arbitration_requested", "taker_id": "`+b.taker+`", "bounty_id": "`+b.id+`", "to_status": "arbitrating", "actor_type": "user", "from_status": "rejected"}`,
		h.str(`SELECT (payload->'payload')::text FROM outbox_events WHERE aggregate_id = $1
			AND event_type = 'bounty.status_changed' ORDER BY created_at DESC LIMIT 1`, b.id))

	// every logged-in viewer sees the id; nobody is offered the action any more
	for _, u := range []string{b.poster, b.taker, h.user()} {
		d := h.detail(u, b.id)
		require.NotNil(t, d.ArbitrationId, u)
		assert.Equal(t, v.Id, *d.ArbitrationId)
		assert.Empty(t, d.AllowedActions)
	}

	// the parties read the case
	assert.Equal(t, oapi.ArbitrationViewMyRolePoster, arbView(t, h.getArb(b.poster, v.Id)).MyRole)
	assert.Equal(t, oapi.ArbitrationViewMyRoleTaker, arbView(t, h.getArb(b.taker, v.Id)).MyRole)
}

// TestFR_AR_1_E6_SecondRequestRefused_Integration: the same key replays the first answer; a new key gets 409
// ARBITRATION_ALREADY_REQUESTED (E6); neither writes anything.
func TestFR_AR_1_E6_SecondRequestRefused_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	b := h.rejected(100)
	key := ids.NewULID()
	first := h.request(b.taker, key, b.id)
	require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
	snap := h.written(b.id)

	again := h.request(b.taker, key, b.id)
	require.Equal(t, http.StatusCreated, again.Code)
	assert.Equal(t, norm(first.Body.Bytes()), norm(again.Body.Bytes()), "replay: same answer")

	failures := map[string]string{"machine": bounty.Machine, "from": "arbitrating", "to": "arbitrating"}
	before := metrics.Value("state_transition_failures_total", failures)
	w := h.request(b.taker, ids.NewULID(), b.id)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, string(oapi.ARBITRATIONALREADYREQUESTED), errCodeOf(w.Body.String()))
	assert.Equal(t, snap, h.written(b.id), "nothing written by the replay or the refusal")
	assert.Equal(t, before, metrics.Value("state_transition_failures_total", failures),
		"CI-O-010: E6 is not ILLEGAL_STATE_TRANSITION and is not counted")
}

// TestFR_AR_1_E6_ConcurrentRequests_Integration: 12 requests with 12 keys at once on a pool of 2 connections
// (AGENTS.md §8): exactly one 201, eleven 409 ARBITRATION_ALREADY_REQUESTED, one case, one event of each kind.
func TestFR_AR_1_E6_ConcurrentRequests_Integration(t *testing.T) {
	h := newArbHarness(t, 2)
	b := h.rejected(150)
	before := h.written(b.id)
	const n = 12
	codes := make([]int, n)
	bodies := make([]string, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			w := h.request(b.taker, ids.NewULID(), b.id)
			codes[i], bodies[i] = w.Code, w.Body.String()
		}(i)
	}
	close(start)
	wg.Wait()
	created := 0
	for i := range n {
		switch codes[i] {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			assert.Equal(t, string(oapi.ARBITRATIONALREADYREQUESTED), errCodeOf(bodies[i]), bodies[i])
		default:
			t.Errorf("unexpected %d: %s", codes[i], bodies[i])
		}
	}
	assert.Equal(t, 1, created, "exactly one winner")
	assert.Equal(t, [4]int64{before[0] + 1, before[1] + 1, before[2] + 2, before[3]}, h.written(b.id))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id = $1
		AND event_type = 'arbitration.opened'`, b.id))
}

// TestFR_AR_1_OnlyTheTaker_Integration: the poster, another user, a guest, a banned taker and a request without a key
// are refused before anything is written; then the taker succeeds (the control).
func TestFR_AR_1_OnlyTheTaker_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	b := h.rejected(100)
	snap := h.written(b.id)

	for _, c := range []struct {
		name, user, key string
		code            int
		err             oapi.ErrorCode
	}{
		{"poster", b.poster, ids.NewULID(), http.StatusForbidden, oapi.FORBIDDEN},
		{"another user", h.user(), ids.NewULID(), http.StatusForbidden, oapi.FORBIDDEN},
		{"guest", "", ids.NewULID(), http.StatusUnauthorized, oapi.LOGINREQUIRED},
		{"no idempotency key", b.taker, "", http.StatusBadRequest, oapi.IDEMPOTENCYKEYREQUIRED},
	} {
		w := h.request(c.user, c.key, b.id)
		assert.Equal(t, c.code, w.Code, "%s: %s", c.name, w.Body.String())
		assert.Equal(t, string(c.err), errCodeOf(w.Body.String()), c.name)
	}
	h.accts.Ban(b.taker)
	w := h.request(b.taker, ids.NewULID(), b.id)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, string(oapi.ACCOUNTBANNED), errCodeOf(w.Body.String()))
	assert.Equal(t, snap, h.written(b.id), "nothing written")
	assert.Equal(t, "rejected", h.str(`SELECT status FROM bounties WHERE id = $1`, b.id))

	other := h.rejected(100)
	require.Equal(t, http.StatusCreated, h.request(other.taker, ids.NewULID(), other.id).Code, "control: the taker may")
}

// TestFR_AR_1_IllegalStates_Integration: B13 only from rejected. An unknown or malformed id is 404; in_progress,
// pending_acceptance and refunded (the taker accepted the rejection, B12) are 409 ILLEGAL_STATE_TRANSITION, not E6,
// and write nothing.
func TestFR_AR_1_IllegalStates_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	u := h.user()
	for _, id := range []string{ids.NewULID(), "not-a-ulid"} {
		w := h.request(u, ids.NewULID(), id)
		assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	}

	inProgress := h.inProgress(100)
	pending := h.pendingAcceptance(100)
	refunded := h.rejected(100)
	h.step("/api/v1/bounties/"+refunded.id+"/accept-result", refunded.taker, "", http.StatusOK)
	for _, b := range []arbBounty{inProgress, pending, refunded} {
		snap := h.written(b.id)
		w := h.request(b.taker, ids.NewULID(), b.id)
		assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
		assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), errCodeOf(w.Body.String()))
		assert.Equal(t, snap, h.written(b.id))
	}
}

// TestFR_AR_1_ResponseWindow_Integration: the taker may ask for arbitration until due_at (the 48 h to answer the
// rejection). From due_at on the no-reply scan owns the bounty, as the reject endpoint leaves a due bounty to the
// auto-accept scan: the request is 409 ILLEGAL_STATE_TRANSITION and writes nothing, the action is no longer offered,
// and the scan refunds the bounty. A request one second before due_at succeeds and the scan then leaves it alone.
func TestFR_AR_1_ResponseWindow_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	ctx := context.Background()
	dueOf := func(id string) time.Time {
		var due time.Time
		require.NoError(t, h.pool.QueryRow(ctx, `SELECT due_at FROM bounties WHERE id = $1`, id).Scan(&due))
		return due
	}

	late := h.rejected(100)
	h.clk.Set(dueOf(late.id))
	assert.NotContains(t, h.detail(late.taker, late.id).AllowedActions, oapi.BountyDetailAllowedActionsRequestArbitration)
	assert.Contains(t, h.detail(late.taker, late.id).AllowedActions, oapi.BountyDetailAllowedActionsAcceptResult)
	snap := h.written(late.id)
	w := h.request(late.taker, ids.NewULID(), late.id)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), errCodeOf(w.Body.String()))
	assert.Equal(t, snap, h.written(late.id))
	_, err := h.bsvc.AutoAcceptResult(ctx, h.pool, 100)
	require.NoError(t, err)
	assert.Equal(t, "refunded", h.str(`SELECT status FROM bounties WHERE id = $1`, late.id))
	assert.Equal(t, int64(0), h.count(`SELECT count(*) FROM arbitrations WHERE bounty_id = $1`, late.id))

	inTime := h.rejected(100)
	due := dueOf(inTime.id)
	h.clk.Set(due.Add(-time.Second))
	require.Equal(t, http.StatusCreated, h.request(inTime.taker, ids.NewULID(), inTime.id).Code)
	assert.Equal(t, int64(0), h.count(`SELECT count(*) FROM bounties WHERE id = $1 AND due_at IS NOT NULL`, inTime.id),
		"B13 clears the B11 timer")
	h.clk.Set(due.Add(time.Hour))
	_, err = h.bsvc.AutoAcceptResult(ctx, h.pool, 100)
	require.NoError(t, err)
	assert.Equal(t, "arbitrating", h.str(`SELECT status FROM bounties WHERE id = $1`, inTime.id), "the scan matches rejected only")
}

// TestFR_AR_1_AIBountyForbidden_Integration: a mode=ai bounty has no hold and its AI taker cannot request arbitration
// (CI-024): 403 FORBIDDEN and nothing written. The bounty is inserted directly, already rejected, in a transaction
// that is rolled back.
func TestFR_AR_1_AIBountyForbidden_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	ctx := context.Background()
	poster, ai := h.user(), testenv.NewUser(t, h.pool, "ai")
	claim := testenv.NewClaim(t, h.pool, h.user(), false)
	tx, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	id := ids.NewULID()
	_, err = tx.Exec(ctx, `INSERT INTO bounties (id, claim_id, poster_id, taker_id, mode, reward, fee, acceptance_criteria,
		deadline, status, compensation_hold, hold_state)
		VALUES ($1, $2, $3, $4, 'ai', 100, 1, '需要提供原始出处链接和截图', $5, 'rejected', 0, 'none')`,
		id, claim.ID, poster, ai, h.clk.Now().Add(24*time.Hour))
	require.NoError(t, err)
	_, err = h.asvc.Request(ctx, tx, ai, id, h.clk.Now()) // the whole service path, as the handler runs it
	require.ErrorIs(t, err, yterr.ErrForbidden)
	assert.Equal(t, "rejected|0|0|0|0", txWritten(t, tx, id), "status, arbitrations, bounty_events, outbox, ledger txns")
}

// txWritten reads, inside tx, the status of bounty id and what a request could have written for it.
func txWritten(t *testing.T, tx pgx.Tx, id string) string {
	t.Helper()
	var s string
	require.NoError(t, tx.QueryRow(context.Background(), `SELECT b.status || '|' ||
		(SELECT count(*) FROM arbitrations WHERE bounty_id = b.id) || '|' ||
		(SELECT count(*) FROM bounty_events WHERE bounty_id = b.id) || '|' ||
		(SELECT count(*) FROM outbox_events WHERE aggregate_id = b.id) || '|' ||
		(SELECT count(*) FROM ledger_txns WHERE ref_id = b.id)
		FROM bounties b WHERE b.id = $1`, id).Scan(&s))
	return s
}

// TestFR_AR_1_E6_AfterTheCaseClosed_Integration: once the arbitration has ended and the bounty is terminal (B14–B16
// are FR-AR-2 to FR-AR-5, so the end state is set by SQL in a transaction that is rolled back, which keeps the shared
// ledger consistent), a new request is still E6, not ILLEGAL_STATE_TRANSITION, and writes nothing.
func TestFR_AR_1_E6_AfterTheCaseClosed_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	ctx := context.Background()
	b := h.rejected(100)
	w := h.request(b.taker, ids.NewULID(), b.id)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	arb := arbView(t, w).Id

	for _, end := range []struct{ bounty, hold, outcome string }{
		{"refunded", "released", "poster"}, {"completed", "consumed", "taker"}, {"completed", "released", "mediated"},
	} {
		tx, err := h.pool.Begin(ctx)
		require.NoError(t, err)
		_, err = tx.Exec(ctx, `UPDATE bounties SET status = $2, hold_state = $3 WHERE id = $1`, b.id, end.bounty, end.hold)
		require.NoError(t, err)
		_, err = tx.Exec(ctx, `UPDATE arbitrations SET status = 'closed', outcome = $2, closed_by = 'vote' WHERE id = $1`,
			arb, end.outcome)
		require.NoError(t, err)
		before := txWritten(t, tx, b.id)
		_, err = h.asvc.Request(ctx, tx, b.taker, b.id, h.clk.Now())
		var ye *yterr.Error
		require.ErrorAs(t, err, &ye, end.bounty)
		assert.Equal(t, oapi.ARBITRATIONALREADYREQUESTED, ye.Code, end.bounty)
		assert.Equal(t, before, txWritten(t, tx, b.id), end.bounty)
		require.NoError(t, tx.Rollback(ctx))
	}
	assert.Equal(t, "arbitrating", h.str(`SELECT status FROM bounties WHERE id = $1`, b.id), "rolled back")
}

// TestFR_AR_1_E6_UniqueKeyIsE6_Integration: the unique key on arbitrations.bounty_id has the name the service maps to
// E6 (any other unique violation stays a 500): a second row for one bounty fails on exactly that constraint.
func TestFR_AR_1_E6_UniqueKeyIsE6_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	ctx := context.Background()
	b := h.rejected(100)
	require.Equal(t, http.StatusCreated, h.request(b.taker, ids.NewULID(), b.id).Code)
	tx, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `INSERT INTO arbitrations (id, kind, bounty_id, requested_by) VALUES ($1, 'bounty', $2, $3)`,
		ids.NewULID(), b.id, b.taker)
	require.True(t, db.HasCode(err, db.CodeUniqueViolation), "%v", err)
	assert.Equal(t, "arbitrations_bounty_id_key", db.ConstraintName(err))
}

// TestFR_AR_1_GetArbitration_Integration: getArbitration lets in the parties and the active arbitrators, nobody else
// (403; a guest 401; unknown 404); a recused arbitrator is out. Statements: a reader sees their own at once, the
// other side's only after awaiting_statements; mediation answers are shown from the reader's side.
func TestFR_AR_1_GetArbitration_Integration(t *testing.T) {
	h := newArbHarness(t, 0)
	b := h.rejected(100)
	w := h.request(b.taker, ids.NewULID(), b.id)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	arb := arbView(t, w).Id
	ctx := context.Background()

	arbitrator, recused, stranger := h.user(), h.user(), h.user()
	for _, m := range []struct{ user, status string }{{arbitrator, "active"}, {recused, "recused"}} {
		_, err := h.pool.Exec(ctx, `INSERT INTO arbitration_members (id, arbitration_id, arbitrator_id, status)
			VALUES ($1, $2, $3, $4)`, ids.NewULID(), arb, m.user, m.status)
		require.NoError(t, err)
	}

	for _, c := range []struct {
		name, user, id string
		code           int
	}{
		{"stranger", stranger, arb, http.StatusForbidden},
		{"recused arbitrator", recused, arb, http.StatusForbidden},
		{"guest", "", arb, http.StatusUnauthorized},
		{"unknown id", stranger, ids.NewULID(), http.StatusNotFound},
		{"malformed id", stranger, "x", http.StatusNotFound},
	} {
		assert.Equal(t, c.code, h.getArb(c.user, c.id).Code, c.name)
	}
	v := arbView(t, h.getArb(arbitrator, arb))
	assert.Equal(t, oapi.ArbitrationViewMyRoleArbitrator, v.MyRole)
	nick := h.str(`SELECT nickname FROM users WHERE id = $1`, arbitrator)
	recNick := h.str(`SELECT nickname FROM users WHERE id = $1`, recused)
	got := []string{}
	for _, m := range v.Members {
		got = append(got, m.Nickname+"/"+string(m.Status))
		assert.False(t, m.Voted)
	}
	sort.Strings(got)
	want := []string{nick + "/active", recNick + "/recused"}
	sort.Strings(want)
	assert.Equal(t, want, got)

	// statements while awaiting_statements: each party sees only its own, an arbitrator neither
	_, err := h.pool.Exec(ctx, `UPDATE arbitrations SET status = 'awaiting_statements' WHERE id = $1`, arb)
	require.NoError(t, err)
	for _, s := range []struct{ user, body string }{{b.taker, "接单人陈述：证据符合验收标准"}, {b.poster, "发起人陈述：缺少原始出处链接"}} {
		_, err := h.pool.Exec(ctx, `INSERT INTO arbitration_statements (id, arbitration_id, user_id, body) VALUES ($1, $2, $3, $4)`,
			ids.NewULID(), arb, s.user, s.body)
		require.NoError(t, err)
	}
	str := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	tv, pv, av := arbView(t, h.getArb(b.taker, arb)), arbView(t, h.getArb(b.poster, arb)), arbView(t, h.getArb(arbitrator, arb))
	assert.Equal(t, [2]string{"接单人陈述：证据符合验收标准", "<nil>"}, [2]string{str(tv.ApplicantStatement), str(tv.RespondentStatement)})
	assert.Equal(t, [2]string{"<nil>", "发起人陈述：缺少原始出处链接"}, [2]string{str(pv.ApplicantStatement), str(pv.RespondentStatement)})
	assert.Equal(t, [2]string{"<nil>", "<nil>"}, [2]string{str(av.ApplicantStatement), str(av.RespondentStatement)})

	// mediating: everyone of the case sees both statements; answers from the reader's side
	_, err = h.pool.Exec(ctx, `UPDATE arbitrations SET status = 'mediating', round = 1 WHERE id = $1`, arb)
	require.NoError(t, err)
	_, err = h.pool.Exec(ctx, `INSERT INTO arbitration_rounds (id, arbitration_id, n, ratio, poster_resp, deadline)
		VALUES ($1, $2, 1, 70, 'reject', $3)`, ids.NewULID(), arb, h.clk.Now().Add(48*time.Hour))
	require.NoError(t, err)
	for _, u := range []string{b.taker, b.poster, arbitrator} {
		v := arbView(t, h.getArb(u, arb))
		assert.Equal(t, "接单人陈述：证据符合验收标准", str(v.ApplicantStatement), u)
		assert.Equal(t, "发起人陈述：缺少原始出处链接", str(v.RespondentStatement), u)
		require.Len(t, v.Rounds, 1)
		assert.Equal(t, oapi.N70, v.Rounds[0].Ratio)
	}
	resp := func(u string) [2]string {
		r := arbView(t, h.getArb(u, arb)).Rounds[0]
		out := [2]string{"<nil>", "<nil>"}
		if r.MyResponse != nil {
			out[0] = string(*r.MyResponse)
		}
		if r.OtherResponse != nil {
			out[1] = string(*r.OtherResponse)
		}
		return out
	}
	assert.Equal(t, [2]string{"reject", "<nil>"}, resp(b.poster))
	assert.Equal(t, [2]string{"<nil>", "reject"}, resp(b.taker))
	assert.Equal(t, [2]string{"<nil>", "<nil>"}, resp(arbitrator))
}
