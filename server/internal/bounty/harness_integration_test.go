//go:build integration

package bounty

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// fakeDir is the test Directory: claims registered by newClaim, nickname derived from the user id.
type fakeDir struct {
	mu     sync.Mutex
	claims map[string]ClaimInfo
	kinds  map[string]string
	reps   map[string]int64
}

func (d *fakeDir) Claim(_ context.Context, _ pgx.Tx, id string) (ClaimInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.claims[id]
	if !ok {
		return ClaimInfo{}, ErrClaimNotFound
	}
	return c, nil
}

// FavouriteID reads the favourites row the test inserted (module claim owns the table; cmd/api uses
// claim.FavouriteID).
func (d *fakeDir) FavouriteID(ctx context.Context, tx pgx.Tx, userID, bountyID string) (*string, error) {
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM favourites WHERE user_id=$1 AND target_type='bounty' AND target_id=$2`,
		userID, bountyID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &id, nil
}

func (d *fakeDir) Nickname(_ context.Context, _ pgx.Tx, userID string) (string, error) {
	return nickOf(userID), nil
}

// Taker: kind from kinds (default human), reputation from reps keyed "user/domain" (default 0).
func (d *fakeDir) Taker(_ context.Context, _ pgx.Tx, userID, domain string) (TakerInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ti := TakerInfo{Kind: KindHuman, Reputation: d.reps[userID+"/"+domain]}
	if k, ok := d.kinds[userID]; ok {
		ti.Kind = k
	}
	return ti, nil
}

func (d *fakeDir) ClaimRefs(_ context.Context, _ pgx.Tx, ids []string) (map[string]ClaimInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := map[string]ClaimInfo{}
	for _, id := range ids {
		if c, ok := d.claims[id]; ok {
			out[id] = ClaimInfo{ID: c.ID, Title: c.Title, Domain: c.Domain}
		}
	}
	return out, nil
}

func (d *fakeDir) Nicknames(_ context.Context, _ pgx.Tx, userIDs []string) (map[string]string, error) {
	out := map[string]string{}
	for _, id := range userIDs {
		out[id] = nickOf(id)
	}
	return out, nil
}

func (d *fakeDir) DomainClaimIDs(_ context.Context, _ pgx.Tx, domain string) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := []string{}
	for id, c := range d.claims {
		if c.Domain == domain {
			out = append(out, id)
		}
	}
	return out, nil
}

func nickOf(userID string) string { return "nick-" + userID[len(userID)-6:] }

type harness struct {
	t    *testing.T
	pool *pgxpool.Pool
	clk  *clock.Fake
	dir  *fakeDir
	mats *fakeMaterials
	svc  *Service // same deps as the mounted module: drives system transitions directly
	e    *gin.Engine
}

func newHarness(t *testing.T) *harness { return buildHarness(t, true) }

func buildHarness(t *testing.T, withRedis bool) *harness { return buildHarnessPool(t, withRedis, 0) }

// buildHarnessPool uses the shared test pool, or its own pool of maxConns connections when maxConns > 0 (pool
// exhaustion tests, AGENTS.md §8).
func buildHarnessPool(t *testing.T, withRedis bool, maxConns int32) *harness {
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
	if !withRedis {
		rdb = nil
	}
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
	log := logging.NewTo(io.Discard, "api-server", "error")
	dir := &fakeDir{claims: map[string]ClaimInfo{}, kinds: map[string]string{}, reps: map[string]int64{}}
	mats := &fakeMaterials{}
	d := Deps{Pool: pool, Redis: rdb, NS: n, Clock: clk, Gates: authtest.Gates(&authtest.Accounts{}), Log: log, Directory: dir,
		Materials: mats}
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{Module(d)})
	return &harness{t: t, pool: pool, clk: clk, dir: dir, mats: mats, e: e, svc: NewService(d)}
}

func (h *harness) user() string { return testenv.NewUser(h.t, h.pool, "human") }

func (h *harness) newClaim(folded bool) string {
	c := testenv.NewClaim(h.t, h.pool, h.user(), folded)
	h.dir.mu.Lock()
	h.dir.claims[c.ID] = ClaimInfo{ID: c.ID, Title: c.Title, Domain: c.Domain, Folded: c.Folded}
	h.dir.mu.Unlock()
	return c.ID
}

// fund credits points to user through a real P-TOPUP posting.
func (h *harness) fund(user string, points int64) {
	h.t.Helper()
	p := ledger.NewPoster(h.clk, outbox.ProducerServer)
	err := db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		_, err := p.Post(context.Background(), tx, ledger.TopupPosting(ids.NewULID(), user, points))
		return err
	})
	require.NoError(h.t, err)
}

// do sends a publish request; user "" means no Authorization header, key "" means no Idempotency-Key.
func (h *harness) do(user, key string, body any) *httptest.ResponseRecorder {
	return h.call(context.Background(), http.MethodPost, "/api/v1/bounties", user, key, body)
}

// call sends any request to the module; ctx bounds how long the handler may wait (pool tests).
func (h *harness) call(ctx context.Context, method, path, user, key string, body any) *httptest.ResponseRecorder {
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = bytes.NewBufferString(b)
	default:
		raw, err := json.Marshal(b)
		require.NoError(h.t, err)
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequestWithContext(ctx, method, path, rd)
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

// req is a valid human publish request for claim with reward, deadline 48 h after the clock.
func (h *harness) req(claim string, reward any) map[string]any {
	return map[string]any{
		"claim_id": claim, "reward": reward, "mode": "human",
		"acceptance_criteria": "需要提供原始出处链接和截图",
		"deadline":            h.clk.Now().Add(48 * time.Hour).Format(time.RFC3339),
	}
}

func (h *harness) publish(user string, body any) *httptest.ResponseRecorder {
	return h.do(user, newKey(), body)
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v), w.Body.String())
	return v
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	return decode[map[string]any](t, w)["code"].(string)
}

func errFields(t *testing.T, w *httptest.ResponseRecorder) []string {
	t.Helper()
	var body struct {
		Details struct {
			Fields []struct {
				Field string `json:"field"`
			} `json:"fields"`
		} `json:"details"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	out := []string{}
	for _, f := range body.Details.Fields {
		out = append(out, f.Field)
	}
	return out
}

func newKey() string { return "k-" + ids.NewULID() }

func (h *harness) balance(user string, kind ledger.AccountKind) int64 {
	return h.count(`SELECT COALESCE(SUM(balance),0) FROM ledger_accounts WHERE owner_type='user' AND owner_id=$1 AND kind=$2`,
		user, string(kind))
}

func (h *harness) count(sql string, args ...any) int64 {
	h.t.Helper()
	var n int64
	require.NoError(h.t, h.pool.QueryRow(context.Background(), sql, args...).Scan(&n))
	return n
}

func (h *harness) bounties(poster string) int64 {
	return h.count(`SELECT count(*) FROM bounties WHERE poster_id=$1`, poster)
}

// requireNothingWritten checks that a refused publish left no bounty, no event, no outbox row and no money moved:
// the poster's balances are exactly available and frozen.
func (h *harness) requireNothingWritten(poster string, available, frozen int64) {
	h.t.Helper()
	require.Zero(h.t, h.bounties(poster))
	require.Zero(h.t, h.count(`SELECT count(*) FROM bounty_events WHERE actor_id=$1`, poster))
	require.Zero(h.t, h.count(`SELECT count(*) FROM outbox_events WHERE event_type=$1 AND payload->'payload'->>'poster_id'=$2`,
		EventPublished, poster))
	require.Equal(h.t, available, h.balance(poster, ledger.KindAvailable))
	require.Equal(h.t, frozen, h.balance(poster, ledger.KindFrozen))
}

// requireLedgerInvariants checks docs/state-machines.md §7 over the whole database.
func requireLedgerInvariants(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	var n int64
	require.NoError(t, pool.QueryRow(ctx, `SELECT COALESCE(SUM(balance),0) FROM ledger_accounts`).Scan(&n))
	require.Zero(t, n, "Σ over all accounts must be 0")
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT txn_id FROM ledger_entries GROUP BY txn_id
		HAVING SUM(CASE direction WHEN 'debit' THEN amount ELSE -amount END) <> 0) x`).Scan(&n))
	require.Zero(t, n, "every txn_id: debits = credits")
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM ledger_accounts WHERE owner_type='user' AND balance < 0`).Scan(&n))
	require.Zero(t, n, "no negative user balance")
	// every open human bounty: the poster's frozen balance covers reward + hold of all its live bounties
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM (
		SELECT b.poster_id, SUM(b.reward + b.compensation_hold) need FROM bounties b
		WHERE b.status NOT IN ('completed','refunded','cancelled') GROUP BY b.poster_id) x
		JOIN ledger_accounts a ON a.owner_type='user' AND a.owner_id = x.poster_id AND a.kind='frozen'
		WHERE a.balance < x.need`).Scan(&n))
	require.Zero(t, n, "frozen balance covers every live bounty")
}
