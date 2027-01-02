//go:build integration

package moderation

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// fakeTargets is Targets over a map (target type + "/" + id → subject). It reads on the transaction it is given, so a
// read outside the handler's transaction fails the test (AGENTS.md §8).
type fakeTargets struct {
	mu sync.Mutex
	m  map[string]string
}

func (f *fakeTargets) Subject(ctx context.Context, tx pgx.Tx, targetType, targetID, _ string) (string, error) {
	if _, err := tx.Exec(ctx, `SELECT 1`); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.m[targetType+"/"+targetID]
	if !ok {
		return "", ErrUnknownTarget
	}
	return s, nil
}

type harness struct {
	t       *testing.T
	pool    *pgxpool.Pool
	clk     *clock.Fake
	accts   *authtest.Accounts
	targets *fakeTargets
	e       http.Handler
	doc     *openapi3.T
}

func newHarness(t *testing.T, maxConns int32) *harness {
	t.Helper()
	_ = testenv.PG(t)
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Millisecond))
	log := logging.NewTo(io.Discard, "api-server", "debug")
	accts := &authtest.Accounts{}
	ft := &fakeTargets{m: map[string]string{}}
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{Module(Deps{Pool: pool, Clock: clk, Gates: authtest.Gates(accts), Log: log, Targets: ft})})
	path, err := filepath.Abs(filepath.Join("..", "..", "..", "api", "openapi.yaml"))
	require.NoError(t, err)
	doc, err := openapi3.NewLoader().LoadFromFile(path)
	require.NoError(t, err)
	return &harness{t: t, pool: pool, clk: clk, accts: accts, targets: ft, e: e, doc: doc}
}

func (h *harness) user() string { return testenv.NewUser(h.t, h.pool, "human") }

// target registers a report target about subject and returns its id.
func (h *harness) target(targetType, subject string) string {
	id := ids.NewULID()
	h.targets.mu.Lock()
	h.targets.m[targetType+"/"+id] = subject
	h.targets.mu.Unlock()
	return id
}

func (h *harness) do(method, path, token, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	return w
}

func (h *harness) report(user, targetType, targetID, category, key string) *httptest.ResponseRecorder {
	if key == "" {
		key = "k-" + ids.NewULID()
	}
	return h.do(http.MethodPost, "/api/v1/reports", user, key,
		`{"target_type":"`+targetType+`","target_id":"`+targetID+`","category":"`+category+`","detail":"这条证据的截图是伪造的"}`)
}

func (h *harness) schema(name string, body []byte) {
	h.t.Helper()
	var v any
	require.NoError(h.t, json.Unmarshal(body, &v))
	require.NoError(h.t, h.doc.Components.Schemas[name].Value.VisitJSON(v), string(body))
}

type view struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Stage     string    `json:"stage"`
	Status    string    `json:"status"`
	Summary   string    `json:"summary"`
	Result    *string   `json:"result"`
	CreatedAt time.Time `json:"created_at"`
	DueAt     time.Time `json:"due_at"`
	CanAppeal bool      `json:"can_appeal"`
}

func (h *harness) view(w *httptest.ResponseRecorder) view {
	h.t.Helper()
	require.Equal(h.t, http.StatusCreated, w.Code, w.Body.String())
	h.schema("TicketView", w.Body.Bytes())
	var v view
	require.NoError(h.t, json.Unmarshal(w.Body.Bytes(), &v))
	return v
}

func (h *harness) count(sql string, args ...any) int {
	h.t.Helper()
	var n int
	require.NoError(h.t, h.pool.QueryRow(context.Background(), sql, args...).Scan(&n))
	return n
}

// TestFR_MD_1_ReportOpensTicket_Integration: the first report of a target answers 201 with a TicketView (contract
// schema) of a new report ticket: pending, stage submitted, due after ticket.sla_hours.report (48 h). The ticket knows
// the reported user (subject_user_id); the report row keeps the reporter, the category and the detail; the ticket log
// has one `created` row with no actor (the reporter stays anonymous, read only through adminViewReporter).
func TestFR_MD_1_ReportOpensTicket_Integration(t *testing.T) {
	h := newHarness(t, 4)
	reporter, author := h.user(), h.user()
	target := h.target("evidence", author)
	v := h.view(h.report(reporter, "evidence", target, "fake_evidence", ""))
	assert.Equal(t, "report", v.Kind)
	assert.Equal(t, "pending", v.Status)
	assert.Equal(t, "submitted", v.Stage)
	assert.Equal(t, "举报证据：虚假证据", v.Summary)
	assert.Nil(t, v.Result)
	assert.False(t, v.CanAppeal)
	assert.True(t, v.DueAt.Equal(h.clk.Now().Add(48*time.Hour)), "due = now + 48 h, got %s", v.DueAt)

	var subject, creator, tt, tid string
	require.NoError(t, h.pool.QueryRow(context.Background(),
		`SELECT subject_user_id, creator_id, target_type, target_id FROM tickets WHERE id = $1`, v.ID).Scan(&subject, &creator, &tt, &tid))
	assert.Equal(t, []string{author, reporter, "evidence", target}, []string{subject, creator, tt, tid})
	var rep, cat, detail string
	var merged *string
	require.NoError(t, h.pool.QueryRow(context.Background(),
		`SELECT reporter_id, category, detail, merged_into FROM reports WHERE ticket_id = $1`, v.ID).Scan(&rep, &cat, &detail, &merged))
	assert.Equal(t, []string{reporter, "fake_evidence", "这条证据的截图是伪造的"}, []string{rep, cat, detail})
	assert.Nil(t, merged)
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM ticket_logs WHERE ticket_id = $1 AND action = 'created'
		AND actor_id IS NULL AND to_status = 'pending'`, v.ID))
}

// TestFR_MD_1_E16_DuplicateReportsMerge_Integration (E16): a second reporter of the same target gets the same open
// ticket; their report row points at the first (merged_into) and the log gets `report_merged`, no new ticket. The
// same reporter again (a new key) gets the ticket back and nothing is written. Another target opens its own ticket.
func TestFR_MD_1_E16_DuplicateReportsMerge_Integration(t *testing.T) {
	h := newHarness(t, 4)
	a, b, author := h.user(), h.user(), h.user()
	target := h.target("comment", author)
	first := h.view(h.report(a, "comment", target, "violence_incitement", ""))
	second := h.view(h.report(b, "comment", target, "ad_spam", ""))
	assert.Equal(t, first.ID, second.ID, "E16: one ticket per open target")
	assert.Equal(t, "举报评论：广告灰产", second.Summary, "the summary shows the caller's own category")
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM tickets WHERE target_type = 'comment' AND target_id = $1`, target))
	var firstReport string
	require.NoError(t, h.pool.QueryRow(context.Background(),
		`SELECT id FROM reports WHERE ticket_id = $1 AND reporter_id = $2`, first.ID, a).Scan(&firstReport))
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM reports WHERE ticket_id = $1 AND reporter_id = $2 AND merged_into = $3`,
		first.ID, b, firstReport))
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM ticket_logs WHERE ticket_id = $1 AND action = 'report_merged' AND actor_id IS NULL`, first.ID))

	again := h.view(h.report(b, "comment", target, "other", ""))
	assert.Equal(t, first.ID, again.ID)
	assert.Equal(t, "举报评论：广告灰产", again.Summary, "a repeated report answers with the category b stored, as listMyTickets shows")
	assert.Equal(t, 2, h.count(`SELECT count(*) FROM reports WHERE ticket_id = $1`, first.ID), "the same reporter adds no second row")
	assert.Equal(t, 2, h.count(`SELECT count(*) FROM ticket_logs WHERE ticket_id = $1`, first.ID))

	other := h.view(h.report(b, "comment", h.target("comment", author), "other", ""))
	assert.NotEqual(t, first.ID, other.ID)

	// a closed ticket is not merged into: the next report opens a new one
	_, err := h.pool.Exec(context.Background(), `UPDATE tickets SET status = 'done', stage = 'closed', resolved_at = now() WHERE id = $1`, first.ID)
	require.NoError(t, err)
	reopened := h.view(h.report(a, "comment", target, "other", ""))
	assert.NotEqual(t, first.ID, reopened.ID)
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM reports WHERE ticket_id = $1 AND merged_into IS NULL`, reopened.ID))
}

// TestFR_MD_1_Replay_Integration: the same Idempotency-Key answers the stored 201 again and writes nothing; no key is
// 400 and writes nothing.
func TestFR_MD_1_Replay_Integration(t *testing.T) {
	h := newHarness(t, 4)
	reporter := h.user()
	target := h.target("user", h.user())
	key := "k-" + ids.NewULID()
	w1 := h.report(reporter, "user", target, "ad_spam", key)
	v := h.view(w1)
	w2 := h.report(reporter, "user", target, "ad_spam", key)
	require.Equal(t, http.StatusCreated, w2.Code, w2.Body.String())
	assert.JSONEq(t, w1.Body.String(), w2.Body.String())
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM reports WHERE ticket_id = $1`, v.ID))
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM ticket_logs WHERE ticket_id = $1`, v.ID))

	w := h.do(http.MethodPost, "/api/v1/reports", reporter, "",
		`{"target_type":"user","target_id":"`+h.target("user", h.user())+`","category":"other"}`)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM reports WHERE reporter_id = $1`, reporter))
}

// TestFR_MD_1_E16_ConcurrentReports_Integration: 12 reporters of one target at once on a pool of 2 connections: every
// request answers 201 with the same ticket, exactly one ticket exists, 12 reports, 11 of them merged into the first.
// No request deadlocks on a second connection (AGENTS.md §8).
func TestFR_MD_1_E16_ConcurrentReports_Integration(t *testing.T) {
	h := newHarness(t, 2)
	target := h.target("claim", h.user())
	users := make([]string, 12)
	for i := range users {
		users[i] = h.user()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	codes := make([]int, len(users))
	tickets := make([]string, len(users))
	var wg sync.WaitGroup
	for i, u := range users {
		wg.Add(1)
		go func(i int, u string) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/reports",
				strings.NewReader(`{"target_type":"claim","target_id":"`+target+`","category":"other"}`)).WithContext(ctx)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+u)
			req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
			w := httptest.NewRecorder()
			h.e.ServeHTTP(w, req)
			codes[i] = w.Code
			var v view
			_ = json.Unmarshal(w.Body.Bytes(), &v)
			tickets[i] = v.ID
		}(i, u)
	}
	wg.Wait()
	for i := range users {
		require.Equal(t, http.StatusCreated, codes[i], "request %d", i)
		require.Equal(t, tickets[0], tickets[i])
	}
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM tickets WHERE target_type = 'claim' AND target_id = $1`, target))
	assert.Equal(t, 12, h.count(`SELECT count(*) FROM reports WHERE ticket_id = $1`, tickets[0]))
	assert.Equal(t, 11, h.count(`SELECT count(*) FROM reports WHERE ticket_id = $1 AND merged_into IS NOT NULL`, tickets[0]))
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM ticket_logs WHERE ticket_id = $1 AND action = 'created'`, tickets[0]))
}

// TestFR_MD_1_Refusals_Integration: an unknown target (or one the reporter cannot see) is 400 on target_id, a bad
// body 400, a guest 401 LOGIN_REQUIRED, a banned user 403 ACCOUNT_BANNED; none of them writes a row.
func TestFR_MD_1_Refusals_Integration(t *testing.T) {
	h := newHarness(t, 4)
	u := h.user()
	w := h.report(u, "bounty", ids.NewULID(), "other", "")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"field":"target_id"`)
	assert.Contains(t, w.Body.String(), "举报对象不存在")

	w = h.report(u, "ticket", ids.NewULID(), "other", "")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// 1000 emoji written as \uXXXX surrogate pairs (12 bytes each) are a valid detail, not a body too large
	long := h.do(http.MethodPost, "/api/v1/reports", h.user(), "k-"+ids.NewULID(), `{"target_type":"user","target_id":"`+
		h.target("user", h.user())+`","category":"other","detail":"`+strings.Repeat(`\ud83d\ude00`, 1000)+`"}`)
	require.Equal(t, http.StatusCreated, long.Code, long.Body.String())

	target := h.target("bounty", h.user())
	w = h.report("", "bounty", target, "other", "")
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "LOGIN_REQUIRED")

	banned := h.user()
	h.accts.Ban(banned)
	w = h.report(banned, "bounty", target, "other", "")
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "ACCOUNT_BANNED")
	assert.Equal(t, 0, h.count(`SELECT count(*) FROM tickets WHERE target_id = $1`, target))
	assert.Equal(t, 0, h.count(`SELECT count(*) FROM reports WHERE reporter_id = ANY($1::bpchar[])`, []string{u, banned}))
}
