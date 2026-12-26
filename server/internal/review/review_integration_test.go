//go:build integration

package review

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
	"github.com/AryaII/yourtrust/server/internal/review/reviewdb"
)

// The dev database is shared by every package and agent: other tests leave eligible reviewers in every domain. The
// tests below therefore never assume who is drawn; they read the panel back and act as the drawn reviewers.

type harness struct {
	t     *testing.T
	pool  *pgxpool.Pool
	clk   *clock.Fake
	svc   *Service
	accts *authtest.Accounts
	e     *gin.Engine
}

// fakeSummaries stands in for cmd/api's claim.LookupReader adapter: a minimal ClaimSummary per normal claim.
type fakeSummaries struct{ pool *pgxpool.Pool }

func (f fakeSummaries) Summaries(ctx context.Context, claimIDs []string) (map[string]oapi.ClaimSummary, error) {
	rows, err := f.pool.Query(ctx, `SELECT id, title, domain::text, verdict_state, created_at FROM claims
		WHERE id = ANY($1::bpchar[]) AND status = 'normal'`, claimIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]oapi.ClaimSummary{}
	for rows.Next() {
		var s oapi.ClaimSummary
		var dom, st string
		if err := rows.Scan(&s.Id, &s.Title, &dom, &st, &s.CreatedAt); err != nil {
			return nil, err
		}
		s.Domain, s.VerdictState, s.Status = oapi.Domain(dom), oapi.ClaimSummaryVerdictState(st), oapi.ClaimSummaryStatus("normal")
		out[s.Id] = s
	}
	return out, rows.Err()
}

// newHarness builds the module on its own pool of maxConns connections (0 = 10) with a fake clock.
func newHarness(t *testing.T, maxConns int32) *harness {
	t.Helper()
	_ = testenv.PG(t) // skip without YT_TEST_PG_DSN; one-time migration
	if maxConns == 0 {
		maxConns = 10
	}
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Millisecond))
	log := logging.NewTo(io.Discard, "api-server", "debug")
	accts := &authtest.Accounts{}
	d := Deps{Pool: pool, Clock: clk, Gates: authtest.Gates(accts), Log: log, Summaries: fakeSummaries{pool}}
	svc := NewService(d)
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{Module(d, svc)})
	return &harness{t: t, pool: pool, clk: clk, svc: svc, accts: accts, e: e}
}

func (h *harness) exec(sql string, args ...any) {
	h.t.Helper()
	_, err := h.pool.Exec(context.Background(), sql, args...)
	require.NoError(h.t, err)
}

func (h *harness) count(sql string, args ...any) int {
	h.t.Helper()
	var n int
	require.NoError(h.t, h.pool.QueryRow(context.Background(), sql, args...).Scan(&n))
	return n
}

// reviewer creates an eligible reviewer in domain: human, normal, switch on, reputation score.
func (h *harness) reviewer(domain string, score int) string {
	h.t.Helper()
	u := testenv.NewUser(h.t, h.pool, "human")
	h.exec(`UPDATE users SET is_reviewer = true WHERE id = $1`, u)
	h.exec(`INSERT INTO user_domain_reputation (id, user_id, domain, score) VALUES ($1, $2, $3::text, $4)`,
		ids.NewULID(), u, domain, score)
	return u
}

// claim creates a normal claim in domain health by a new user who is also an eligible reviewer (so the test proves
// the creator is excluded), and returns the claim id and creator.
func (h *harness) claim() (claimID, creator string) {
	creator = h.reviewer("health", 90)
	return testenv.NewClaim(h.t, h.pool, creator, false).ID, creator
}

// evidence adds an active evidence item by author on claimID, created at the fake clock's now.
func (h *harness) evidence(claimID, author string) string {
	h.t.Helper()
	id := ids.NewULID()
	h.exec(`INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url, created_at, updated_at)
		VALUES ($1, $2, $3, 'support', '测试证据', $4, $5, $5)`, id, claimID, author, "https://example.org/e/"+id, h.clk.Now())
	return id
}

func (h *harness) open(claimID string) OpenResult {
	h.t.Helper()
	res, err := h.svc.Open(context.Background(), claimID)
	require.NoError(h.t, err)
	return res
}

func (h *harness) state(claimID string) (state string, verdict *string, due *time.Time) {
	h.t.Helper()
	require.NoError(h.t, h.pool.QueryRow(context.Background(),
		`SELECT verdict_state, verdict, due_at FROM claims WHERE id = $1`, claimID).Scan(&state, &verdict, &due))
	return
}

// tasks returns reviewer id → review task id of the open panel of claimID.
func (h *harness) tasks(claimID string) map[string]string {
	h.t.Helper()
	rows, err := h.pool.Query(context.Background(), `SELECT v.reviewer_id, v.id FROM review_votes v
		JOIN review_panels p ON p.id = v.panel_id WHERE p.claim_id = $1 AND p.status = 'open'`, claimID)
	require.NoError(h.t, err)
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]string, error) {
		var a [2]string
		return a, r.Scan(&a[0], &a[1])
	})
	require.NoError(h.t, err)
	m := map[string]string{}
	for _, a := range out {
		m[a[0]] = a[1]
	}
	return m
}

// events returns the payloads of eventType for claimID, oldest first.
func (h *harness) events(claimID, eventType string) []map[string]any {
	h.t.Helper()
	rows, err := h.pool.Query(context.Background(), `SELECT payload FROM outbox_events
		WHERE aggregate_id = $1 AND event_type = $2 ORDER BY created_at, id`, claimID, eventType)
	require.NoError(h.t, err)
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var env map[string]any
		require.NoError(h.t, rows.Scan(&env))
		p, _ := env["payload"].(map[string]any)
		out = append(out, p)
	}
	require.NoError(h.t, rows.Err())
	return out
}

func (h *harness) do(method, path, token, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	switch key {
	case "":
		req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
	case "-":
	default:
		req.Header.Set("Idempotency-Key", key)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	return w
}

func (h *harness) vote(token, taskID, decision, key string) *httptest.ResponseRecorder {
	return h.do(http.MethodPost, "/api/v1/reviews/"+taskID+"/vote", token, key,
		fmt.Sprintf(`{"decision":%q,"reason":"%s 的署名理由：证据一与证据二互相印证"}`, decision, decision))
}

func (h *harness) list(token, status string) oapi.ReviewTaskPage {
	h.t.Helper()
	w := h.do(http.MethodGet, "/api/v1/reviews/assigned?status="+status, token, "-", "")
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	schemaCheck(h.t, "ReviewTaskPage", w.Body.Bytes())
	var p oapi.ReviewTaskPage
	require.NoError(h.t, json.Unmarshal(w.Body.Bytes(), &p))
	return p
}

// closedTask returns task taskID from reviewer's status=closed list (the reviewer may hold tasks of other tests).
func (h *harness) closedTask(reviewer, taskID string) oapi.ReviewTask {
	h.t.Helper()
	for _, it := range h.list(reviewer, "closed").Items {
		if it.Id == taskID {
			return it
		}
	}
	h.t.Fatalf("task %s not in the closed list of %s", taskID, reviewer)
	return oapi.ReviewTask{}
}

// openPanel creates a claim with two evidence items and opens its panel; it returns the claim and the 3 reviewers'
// task ids.
func (h *harness) openPanel() (claimID string, tasks map[string]string) {
	h.t.Helper()
	for range 3 { // at least 3 eligible reviewers exist whatever the shared database holds
		h.reviewer("health", 80)
	}
	claimID, _ = h.claim()
	h.evidence(claimID, testenv.NewUser(h.t, h.pool, "human"))
	h.evidence(claimID, testenv.NewUser(h.t, h.pool, "human"))
	res := h.open(claimID)
	require.NotEmpty(h.t, res.PanelID, "skip %q", res.Skip)
	tasks = h.tasks(claimID)
	require.Len(h.t, tasks, 3)
	return claimID, tasks
}

var (
	contractOnce sync.Once
	contractDoc  *openapi3.T
	contractErr  error
)

func schemaCheck(t *testing.T, name string, body []byte) {
	t.Helper()
	contractOnce.Do(func() {
		contractDoc, contractErr = openapi3.NewLoader().LoadFromFile(filepath.Join("..", "..", "..", "api", "openapi.yaml"))
	})
	require.NoError(t, contractErr)
	var v any
	require.NoError(t, json.Unmarshal(body, &v))
	require.NoError(t, contractDoc.Components.Schemas[name].Value.VisitJSON(v), "%s: %s", name, body)
}

// TestFR_RV_1_EntryCondition_Integration: C1 needs review.min_evidence (2) active evidence items; then one panel of 3
// opens, the claim is in_review, and claim.status_changed and review.panel_opened are written; a second attempt finds
// in_review and does nothing.
func TestFR_RV_1_EntryCondition_Integration(t *testing.T) {
	h := newHarness(t, 0)
	for range 3 {
		h.reviewer("health", 80)
	}
	c, _ := h.claim()
	assert.Equal(t, SkipFewEvidence, h.open(c).Skip, "no evidence")
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	assert.Equal(t, SkipFewEvidence, h.open(c).Skip, "one evidence item")
	folded := h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	h.exec(`UPDATE evidences SET status = 'folded' WHERE id = $1`, folded)
	assert.Equal(t, SkipFewEvidence, h.open(c).Skip, "a folded item does not count")
	st, _, _ := h.state(c)
	require.Equal(t, "no_verdict", st)

	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	res := h.open(c)
	require.NotEmpty(t, res.PanelID)
	require.Len(t, res.ReviewerIDs, 3)
	st, verdict, due := h.state(c)
	assert.Equal(t, "in_review", st)
	assert.Nil(t, verdict)
	assert.Nil(t, due)
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM review_panels WHERE claim_id = $1 AND status = 'open' AND round = 1`, c))
	assert.Equal(t, 3, h.count(`SELECT count(*) FROM review_votes WHERE panel_id = $1 AND status = 'assigned'`, res.PanelID))

	changed := h.events(c, "claim.status_changed")
	require.Len(t, changed, 1)
	assert.Equal(t, map[string]any{"claim_id": c, "from_status": "no_verdict", "to_status": "in_review", "verdict": nil,
		"verdict_seq": float64(0)}, changed[0])
	opened := h.events(c, "review.panel_opened")
	require.Len(t, opened, 1)
	assert.Equal(t, res.PanelID, opened[0]["panel_id"])
	assert.ElementsMatch(t, res.ReviewerIDs, opened[0]["reviewer_ids"])

	assert.Equal(t, SkipState, h.open(c).Skip, "in_review: nothing more")
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM review_panels WHERE claim_id = $1`, c))
}

// TestFR_RV_1_DrawnReviewersAreEligible_Integration: every drawn reviewer is human, in good standing, has the switch
// on and reputation ≥ 60 in the claim's domain, and is neither the creator nor an evidence author (CI-B-017).
func TestFR_RV_1_DrawnReviewersAreEligible_Integration(t *testing.T) {
	h := newHarness(t, 0)
	for range 3 {
		h.reviewer("health", 60) // exactly the threshold is eligible
	}
	for range 5 {
		c, creator := h.claim()
		authorA, authorB := h.reviewer("health", 95), h.reviewer("health", 95) // eligible but interested
		h.evidence(c, authorA)
		folded := h.evidence(c, authorB)
		h.exec(`UPDATE evidences SET status = 'folded' WHERE id = $1`, folded)
		h.evidence(c, testenv.NewUser(t, h.pool, "human"))
		res := h.open(c)
		require.NotEmpty(t, res.PanelID, res.Skip)
		for _, r := range res.ReviewerIDs {
			assert.NotContains(t, []string{creator, authorA, authorB}, r)
			assert.Equal(t, 1, h.count(`SELECT count(*) FROM users u JOIN user_domain_reputation d ON d.user_id = u.id
				WHERE u.id = $1 AND u.kind = 'human' AND u.status = 'normal' AND u.is_reviewer
				  AND d.domain = 'health' AND d.score >= 60`, r), "reviewer %s eligible", r)
		}
	}
}

// TestFR_RV_1_EligibleReviewersExcludes_Integration: the candidate query leaves out the banned, the restricted, the
// switch-off, those below 60 in the domain (or with reputation only in another domain), and the ids the caller
// excludes; recusals on an earlier panel of the claim are excluded through Conflicts.
func TestFR_RV_1_EligibleReviewersExcludes_Integration(t *testing.T) {
	h := newHarness(t, 0)
	good := h.reviewer("finance", 60)
	banned := h.reviewer("finance", 90)
	h.exec(`UPDATE users SET status = 'banned' WHERE id = $1`, banned)
	restricted := h.reviewer("finance", 90)
	h.exec(`UPDATE users SET status = 'restricted' WHERE id = $1`, restricted)
	off := h.reviewer("finance", 90)
	h.exec(`UPDATE users SET is_reviewer = false WHERE id = $1`, off)
	low := h.reviewer("finance", 59)
	otherDomain := h.reviewer("health", 99)
	excluded := h.reviewer("finance", 99)

	c, creator := h.claim()
	recused := h.reviewer("finance", 99)
	p := ids.NewULID()
	h.exec(`INSERT INTO review_panels (id, claim_id, status) VALUES ($1, $2, 'closed')`, p, c)
	h.exec(`INSERT INTO review_votes (id, panel_id, reviewer_id, status) VALUES ($1, $2, $3, 'recused')`, ids.NewULID(), p, recused)

	var got []string
	require.NoError(t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		rec, err := reviewdb.New(tx).RecusedOnClaim(context.Background(), c)
		if err != nil {
			return err
		}
		got, err = account.EligibleReviewers(context.Background(), tx, "finance", 60, Conflicts(creator, []string{excluded}, rec))
		return err
	}))
	assert.Contains(t, got, good)
	for _, u := range []string{banned, restricted, off, low, otherDomain, excluded, recused, creator} {
		assert.NotContains(t, got, u)
	}
}

// TestFR_RV_1_TooFewReviewers_Integration: with fewer than 3 eligible reviewers nothing is opened and the claim stays
// no_verdict (the entry scan retries later).
func TestFR_RV_1_TooFewReviewers_Integration(t *testing.T) {
	h := newHarness(t, 0)
	c, _ := h.claim()
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	h.exec(`UPDATE config_params SET value = '100000'::jsonb WHERE key = $1`, KeyMinReputation)
	t.Cleanup(func() { h.exec(`UPDATE config_params SET value = '60'::jsonb WHERE key = $1`, KeyMinReputation) })
	h.svc.Params = noCacheParams{h.pool} // see the new value at once
	res := h.open(c)
	assert.Equal(t, SkipFewCandidates, res.Skip)
	st, _, _ := h.state(c)
	assert.Equal(t, "no_verdict", st)
	assert.Zero(t, h.count(`SELECT count(*) FROM review_panels WHERE claim_id = $1`, c))
}

// noCacheParams reads config_params without the reader's cache (TestFR_RV_1_TooFewReviewers changes a value).
type noCacheParams struct{ pool *pgxpool.Pool }

func (p noCacheParams) Int(ctx context.Context, key string) (int64, error) {
	var v int64
	err := p.pool.QueryRow(ctx, `SELECT (value #>> '{}')::bigint FROM config_params WHERE key = $1`, key).Scan(&v)
	return v, err
}

func (p noCacheParams) JSON(ctx context.Context, key string, v any) error {
	return params.New(p.pool, clock.Real{}).JSON(ctx, key, v)
}

// TestFR_RV_1_ConcurrentOpen_OnePanel_Integration: 12 C1 attempts on one claim at the same instant, on a pool of 2
// connections (AGENTS.md §8), open exactly one panel and write one transition.
func TestFR_RV_1_ConcurrentOpen_OnePanel_Integration(t *testing.T) {
	h := newHarness(t, 2)
	for range 3 {
		h.reviewer("health", 80)
	}
	c, _ := h.claim()
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	var wg sync.WaitGroup
	results := make([]OpenResult, 12)
	errs := make([]error, 12)
	start := make(chan struct{})
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			results[i], errs[i] = h.svc.Open(ctx, c)
		}()
	}
	close(start)
	wg.Wait()
	opened := 0
	for i := range 12 {
		require.NoError(t, errs[i])
		if results[i].PanelID != "" {
			opened++
		} else {
			assert.Equal(t, SkipState, results[i].Skip)
		}
	}
	assert.Equal(t, 1, opened)
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM review_panels WHERE claim_id = $1`, c))
	assert.Len(t, h.events(c, "claim.status_changed"), 1)
	assert.Len(t, h.events(c, "review.panel_opened"), 1)
}

// voteAll lets the reviewers vote decisions in order (reviewer ids ascending) and returns reviewer → decision.
func (h *harness) voteAll(tasks map[string]string, decisions ...string) map[string]string {
	h.t.Helper()
	reviewers := make([]string, 0, len(tasks))
	for r := range tasks {
		reviewers = append(reviewers, r)
	}
	sortStrings(reviewers)
	out := map[string]string{}
	for i, d := range decisions {
		w := h.vote(reviewers[i], tasks[reviewers[i]], d, "")
		require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
		require.JSONEq(h.t, `{"ok":true}`, w.Body.String())
		out[reviewers[i]] = d
	}
	return out
}

func sortStrings(s []string) { sort.Strings(s) }

// TestFR_RV_1_TwoOfThree_C2_Integration: three supported votes (and 2 supported with 1 insufficient) make the claim
// provisional with that verdict and due_at = now + 48 h; the panel closes without a dissenter.
func TestFR_RV_1_TwoOfThree_C2_Integration(t *testing.T) {
	for _, votes := range [][]string{{"supported", "supported", "supported"}, {"refuted", "insufficient", "refuted"}} {
		t.Run(strings.Join(votes, "-"), func(t *testing.T) {
			h := newHarness(t, 0)
			c, tasks := h.openPanel()
			h.voteAll(tasks, votes[0], votes[1])
			st, _, _ := h.state(c)
			assert.Equal(t, "in_review", st, "two votes do not close the panel")
			h.voteAll3(tasks, votes)
			want := votes[0]
			st, verdict, due := h.state(c)
			assert.Equal(t, "provisional", st)
			require.NotNil(t, verdict)
			assert.Equal(t, want, *verdict)
			require.NotNil(t, due)
			assert.WithinDuration(t, h.clk.Now().Add(48*time.Hour), *due, time.Millisecond)
			closed := h.events(c, "review.panel_closed")
			require.Len(t, closed, 1)
			assert.Equal(t, want, closed[0]["result"])
			assert.Nil(t, closed[0]["dissent_reviewer_id"])
			assert.Nil(t, closed[0]["dissent_until"])
			assert.Nil(t, closed[0]["dissent_decision"])
			changed := h.events(c, "claim.status_changed")
			require.Len(t, changed, 2)
			assert.Equal(t, "provisional", changed[1]["to_status"])
			assert.Equal(t, want, changed[1]["verdict"])
			assert.Equal(t, 1, h.count(`SELECT count(*) FROM review_panels WHERE claim_id = $1 AND status = 'closed'
				AND dissent_reviewer_id IS NULL`, c))
		})
	}
}

// voteAll3 casts the third vote of votes (the first two were cast by voteAll).
func (h *harness) voteAll3(tasks map[string]string, votes []string) {
	h.t.Helper()
	reviewers := make([]string, 0, len(tasks))
	for r := range tasks {
		reviewers = append(reviewers, r)
	}
	sortStrings(reviewers)
	w := h.vote(reviewers[2], tasks[reviewers[2]], votes[2], "")
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
}

// TestFR_RV_1_NoAgreement_C3_Integration: one vote of each kind leaves no verdict (C3): back to no_verdict, the panel
// closed; the same evidence does not reopen it, new evidence does (round 2).
func TestFR_RV_1_NoAgreement_C3_Integration(t *testing.T) {
	h := newHarness(t, 0)
	c, tasks := h.openPanel()
	h.voteAll(tasks, "supported", "refuted", "insufficient")
	st, verdict, due := h.state(c)
	assert.Equal(t, "no_verdict", st)
	assert.Nil(t, verdict)
	assert.Nil(t, due)
	closed := h.events(c, "review.panel_closed")
	require.Len(t, closed, 1)
	assert.Equal(t, "no_verdict", closed[0]["result"])
	assert.Nil(t, closed[0]["dissent_reviewer_id"])

	assert.Equal(t, SkipNoNewEvidence, h.open(c).Skip, "the panel saw this evidence")
	h.clk.Advance(time.Second)
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	res := h.open(c)
	require.NotEmpty(t, res.PanelID, res.Skip)
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM review_panels WHERE id = $1 AND round = 2`, res.PanelID))
}

// TestFR_RV_1_R1_DissentBothDirections_Integration: a 2:1 between supported and refuted records the lone reviewer,
// their vote and dissent_until = now + 24 h on the panel and in review.panel_closed, in both directions (CI-020).
func TestFR_RV_1_R1_DissentBothDirections_Integration(t *testing.T) {
	for _, votes := range [][]string{{"supported", "supported", "refuted"}, {"refuted", "refuted", "supported"}} {
		t.Run(strings.Join(votes, "-"), func(t *testing.T) {
			h := newHarness(t, 0)
			c, tasks := h.openPanel()
			cast := h.voteAll(tasks, votes...)
			var lone string
			for r, d := range cast {
				if d == votes[2] {
					lone = r
				}
			}
			st, verdict, _ := h.state(c)
			assert.Equal(t, "provisional", st)
			assert.Equal(t, votes[0], *verdict)
			until := h.clk.Now().Add(24 * time.Hour)
			var gotR, gotD string
			var gotU time.Time
			require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT dissent_reviewer_id, dissent_decision, dissent_until
				FROM review_panels WHERE claim_id = $1`, c).Scan(&gotR, &gotD, &gotU))
			assert.Equal(t, lone, gotR)
			assert.Equal(t, votes[2], gotD)
			assert.WithinDuration(t, until, gotU, time.Millisecond)
			closed := h.events(c, "review.panel_closed")
			require.Len(t, closed, 1)
			assert.Equal(t, lone, closed[0]["dissent_reviewer_id"])
			assert.Equal(t, votes[2], closed[0]["dissent_decision"])
			ts, err := time.Parse(time.RFC3339Nano, closed[0]["dissent_until"].(string))
			require.NoError(t, err)
			assert.WithinDuration(t, until, ts, time.Millisecond)

			// only the dissenter sees the window and may ask for arbitration, until it ends
			for r := range tasks {
				it := h.closedTask(r, tasks[r])
				assert.Equal(t, r == lone, it.CanRequestArbitration, r)
				assert.Equal(t, r == lone, it.DissentUntil != nil, r)
				assert.Equal(t, oapi.ReviewTaskPanelStatus("closed"), it.PanelStatus)
				assert.Equal(t, cast[r], string(*it.MyDecision))
				assert.Nil(t, it.ArbitrationId)
			}
			h.clk.Advance(24*time.Hour + time.Second)
			assert.False(t, h.closedTask(lone, tasks[lone]).CanRequestArbitration, "after dissent_until")
		})
	}
}

// TestFR_RV_1_ThreeVotesSameInstant_ClosesOnce_Integration: the three reviewers each send 4 votes with different keys
// at the same instant, 12 requests on a pool of 2 connections (AGENTS.md §8): exactly one vote per reviewer counts
// (3 × 200, 9 × 409), and the panel closes exactly once.
func TestFR_RV_1_ThreeVotesSameInstant_ClosesOnce_Integration(t *testing.T) {
	h := newHarness(t, 2)
	c, tasks := h.openPanel()
	type req struct{ reviewer, task string }
	var reqs []req
	for r, task := range tasks {
		for range 4 {
			reqs = append(reqs, req{r, task})
		}
	}
	codes := make([]int, len(reqs))
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, rq := range reqs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			codes[i] = h.vote(rq.reviewer, rq.task, "supported", "").Code
		}()
	}
	close(start)
	wg.Wait()
	ok, conflict := 0, 0
	for _, code := range codes {
		switch code {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
			conflict++
		}
	}
	assert.Equal(t, 3, ok, "%v", codes)
	assert.Equal(t, 9, conflict, "%v", codes)
	st, _, _ := h.state(c)
	assert.Equal(t, "provisional", st)
	assert.Len(t, h.events(c, "review.panel_closed"), 1)
	assert.Len(t, h.events(c, "review.vote_cast"), 3)
	assert.Len(t, h.events(c, "claim.status_changed"), 2, "C1 and C2, once each")
}

// TestFR_RV_1_VoteNegative_Integration: no token 401; another reviewer's task 403; the AI account 403; a banned
// reviewer 403 ACCOUNT_BANNED; unknown task 404; bad id or body 400; no key 400; a second vote 409 with nothing
// written; the replay of the same key the first answer.
func TestFR_RV_1_VoteNegative_Integration(t *testing.T) {
	h := newHarness(t, 0)
	c, tasks := h.openPanel()
	var a, b string
	for r := range tasks {
		if a == "" {
			a = r
		} else if b == "" {
			b = r
		}
	}
	code := func(w *httptest.ResponseRecorder) string {
		var e struct{ Code string }
		_ = json.Unmarshal(w.Body.Bytes(), &e)
		return fmt.Sprintf("%d %s", w.Code, e.Code)
	}
	assert.Equal(t, "401 LOGIN_REQUIRED", code(h.vote("", tasks[a], "supported", "")))
	assert.Equal(t, "403 FORBIDDEN", code(h.vote(b, tasks[a], "supported", "")), "not your task")
	assert.Equal(t, "403 FORBIDDEN", code(h.vote("ai:"+a, tasks[a], "supported", "")), "the AI account never reviews")
	assert.Equal(t, "404 NOT_FOUND", code(h.vote(a, ids.NewULID(), "supported", "")))
	assert.Equal(t, "400 VALIDATION_FAILED", code(h.vote(a, "not-a-ulid", "supported", "")))
	assert.Equal(t, "400 VALIDATION_FAILED", code(h.do(http.MethodPost, "/api/v1/reviews/"+tasks[a]+"/vote", a, "",
		`{"decision":"supported","reason":"太短"}`)))
	assert.Equal(t, "400 IDEMPOTENCY_KEY_REQUIRED", code(h.vote(a, tasks[a], "supported", "-")))
	h.accts.Ban(b)
	assert.Equal(t, "403 ACCOUNT_BANNED", code(h.vote(b, tasks[b], "supported", "")))
	assert.Zero(t, h.count(`SELECT count(*) FROM review_votes WHERE panel_id IN (SELECT id FROM review_panels WHERE claim_id = $1)
		AND status <> 'assigned'`, c), "nothing written by the refused calls")

	key := "k-" + ids.NewULID()
	first := h.vote(a, tasks[a], "refuted", key)
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	replay := h.vote(a, tasks[a], "refuted", key)
	assert.Equal(t, http.StatusOK, replay.Code)
	assert.JSONEq(t, first.Body.String(), replay.Body.String())
	assert.Equal(t, "true", replay.Header().Get("Idempotent-Replayed"))
	assert.Equal(t, "409 ILLEGAL_STATE_TRANSITION", code(h.vote(a, tasks[a], "supported", "")), "a vote is never changed")
	var d string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT decision FROM review_votes WHERE id = $1`, tasks[a]).Scan(&d))
	assert.Equal(t, "refuted", d)
	assert.Len(t, h.events(c, "review.vote_cast"), 1)
}

// TestFR_RV_1_VotesHiddenUntilCast_Integration: a reviewer's open task shows no decision of anyone, including after
// another reviewer voted; review.vote_cast never carries the decision or the reason; my own decision appears only in
// my own tasks.
func TestFR_RV_1_VotesHiddenUntilCast_Integration(t *testing.T) {
	h := newHarness(t, 0)
	c, tasks := h.openPanel()
	var a, b string
	for r := range tasks {
		if a == "" {
			a = r
		} else if b == "" {
			b = r
		}
	}
	w := h.vote(a, tasks[a], "refuted", "")
	require.Equal(t, http.StatusOK, w.Code)

	for _, r := range []string{b} {
		raw := h.do(http.MethodGet, "/api/v1/reviews/assigned", r, "-", "")
		require.Equal(t, http.StatusOK, raw.Code)
		assert.NotContains(t, raw.Body.String(), "refuted", "another reviewer's vote is not visible")
		assert.NotContains(t, raw.Body.String(), "署名理由")
		p := h.list(r, "open")
		var mine *oapi.ReviewTask
		for i := range p.Items {
			if p.Items[i].Id == tasks[r] {
				mine = &p.Items[i]
			}
		}
		require.NotNil(t, mine, "b's task is listed")
		assert.Nil(t, mine.MyDecision)
		assert.Equal(t, c, mine.Claim.Id)
		assert.Equal(t, 2, mine.EvidenceCount)
		assert.False(t, mine.CanRequestArbitration)
	}
	for _, p := range h.list(a, "open").Items {
		assert.NotEqual(t, tasks[a], p.Id, "a voted: the task left a's open list")
	}
	cast := h.events(c, "review.vote_cast")
	require.Len(t, cast, 1)
	assert.Equal(t, map[string]any{"panel_id": cast[0]["panel_id"], "claim_id": c, "reviewer_id": a}, cast[0])
}

// TestFR_RV_2_ReasonSignedAndStored_Integration: the reason is stored with the reviewer who cast it, trimmed, and the
// vote time; a vote without a reason is refused and writes nothing.
func TestFR_RV_2_ReasonSignedAndStored_Integration(t *testing.T) {
	h := newHarness(t, 0)
	_, tasks := h.openPanel()
	var a string
	for r := range tasks {
		a = r
		break
	}
	w := h.do(http.MethodPost, "/api/v1/reviews/"+tasks[a]+"/vote", a, "", `{"decision":"supported"}`)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM review_votes WHERE id = $1 AND status = 'assigned' AND reason IS NULL`, tasks[a]))

	w = h.do(http.MethodPost, "/api/v1/reviews/"+tasks[a]+"/vote", a, "", `{"decision":"supported","reason":"  两条证据均来自官方原始公告  "}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var reviewer, reason string
	var at time.Time
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT reviewer_id, reason, voted_at FROM review_votes WHERE id = $1`,
		tasks[a]).Scan(&reviewer, &reason, &at))
	assert.Equal(t, a, reviewer)
	assert.Equal(t, "两条证据均来自官方原始公告", reason)
	assert.WithinDuration(t, h.clk.Now(), at, time.Millisecond)
}

// TestFR_RV_1_ListAssignedReviews_Integration: 401 without a token, 400 for an unknown status, paging fields as the
// contract says.
func TestFR_RV_1_ListAssignedReviews_Integration(t *testing.T) {
	h := newHarness(t, 0)
	_, tasks := h.openPanel()
	var a string
	for r := range tasks {
		a = r
		break
	}
	assert.Equal(t, http.StatusUnauthorized, h.do(http.MethodGet, "/api/v1/reviews/assigned", "", "-", "").Code)
	assert.Equal(t, http.StatusBadRequest, h.do(http.MethodGet, "/api/v1/reviews/assigned?status=all", a, "-", "").Code)
	assert.Equal(t, http.StatusBadRequest, h.do(http.MethodGet, "/api/v1/reviews/assigned?page_size=51", a, "-", "").Code)
	p := h.list(a, "open")
	require.NotNil(t, p.Total)
	assert.GreaterOrEqual(t, *p.Total, 1)
	assert.Equal(t, 1, p.Page)
	assert.Equal(t, 20, p.PageSize)
	for _, it := range h.list(a, "closed").Items {
		assert.NotEqual(t, tasks[a], it.Id, "the panel is still open")
	}
}

// TestFR_RV_1_EntryScan_Integration: the entry scan opens the panel of a claim whose after-evidence attempt never ran,
// once, also with two scans at the same time.
func TestFR_RV_1_EntryScan_Integration(t *testing.T) {
	h := newHarness(t, 4)
	for range 3 {
		h.reviewer("health", 80)
	}
	c, _ := h.claim()
	h.clk.Advance(1000 * time.Hour) // the newest evidence in the shared database: the scan of 1 claim takes this one
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	var wg sync.WaitGroup
	res := make([]ScanResult, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			res[i], err = h.svc.Scan(context.Background(), 1, claim.EntryCursor{})
			assert.NoError(t, err)
		}()
	}
	wg.Wait()
	assert.Equal(t, 1, res[0].Opened+res[1].Opened)
	st, _, _ := h.state(c)
	assert.Equal(t, "in_review", st)
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM review_panels WHERE claim_id = $1`, c))
}

// TestFR_RV_1_EntryScan_CursorPassesSkippedClaims_Integration: a claim that the scan skips every time (no new evidence
// after C3) does not starve an older claim: the next run continues after the cursor and opens the older one (review
// finding 1). Offset +500 h stays below TestFR_RV_1_EntryScan's +1000 h, so leftovers of earlier runs (Y stays
// no_verdict) never come before that test's claim.
func TestFR_RV_1_EntryScan_CursorPassesSkippedClaims_Integration(t *testing.T) {
	h := newHarness(t, 0)
	for range 3 {
		h.reviewer("health", 80)
	}
	h.clk.Advance(500 * time.Hour)
	x, _ := h.claim() // missed its C1: older evidence
	h.evidence(x, testenv.NewUser(t, h.pool, "human"))
	h.evidence(x, testenv.NewUser(t, h.pool, "human"))
	h.clk.Advance(time.Second)
	y, tasks := h.openPanel() // newer evidence, closed by C3: skipped by every scan
	h.voteAll(tasks, "supported", "refuted", "insufficient")
	st, _, _ := h.state(y)
	require.Equal(t, "no_verdict", st)

	first, err := h.svc.Scan(context.Background(), 1, claim.EntryCursor{})
	require.NoError(t, err)
	assert.Equal(t, ScanResult{Checked: 1, Next: first.Next}, first, "y is checked and skipped")
	assert.Equal(t, y, first.Next.ID)
	second, err := h.svc.Scan(context.Background(), 1, first.Next)
	require.NoError(t, err)
	assert.Equal(t, 1, second.Opened)
	st, _, _ = h.state(x)
	assert.Equal(t, "in_review", st)
}

// TestFR_RV_1_AfterEvidenceAfterC3_EarlierTimestamp_Integration: evidence whose created_at was taken before it waited
// for a claim lock (so it looks older than the panel) still opens the next round after C3 when its createEvidence
// calls AfterEvidence; the scan alone would skip it (review finding 2).
func TestFR_RV_1_AfterEvidenceAfterC3_EarlierTimestamp_Integration(t *testing.T) {
	h := newHarness(t, 0)
	c, tasks := h.openPanel()
	opened := h.clk.Now()
	h.clk.Advance(time.Second)
	h.voteAll(tasks, "supported", "refuted", "insufficient")
	id := ids.NewULID()
	h.exec(`INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url, created_at, updated_at)
		VALUES ($1, $2, $3, 'refute', '晚到的证据', $4, $5, $5)`, id, c, testenv.NewUser(t, h.pool, "human"),
		"https://example.org/late/"+id, opened.Add(-500*time.Millisecond))
	assert.Equal(t, SkipNoNewEvidence, h.open(c).Skip, "by time alone the item looks old")
	h.svc.AfterEvidence(context.Background(), c)
	st, _, _ := h.state(c)
	assert.Equal(t, "in_review", st)
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM review_panels WHERE claim_id = $1 AND status = 'open' AND round = 2`, c))
}
