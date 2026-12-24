//go:build integration

package vote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// claimsAdapter is the production adapter of cmd/api (voteClaims): claim.Directory, FOR SHARE on the caller's tx.
type claimsAdapter struct{}

func (claimsAdapter) Claim(ctx context.Context, tx pgx.Tx, id string) (ClaimInfo, error) {
	c, err := claim.Directory{}.Claim(ctx, tx, id)
	if errors.Is(err, claim.ErrNotFound) {
		return ClaimInfo{}, ErrClaimNotFound
	}
	return ClaimInfo{Folded: c.Folded, CreatorID: c.CreatorID}, err
}

type harness struct {
	t     *testing.T
	pool  *pgxpool.Pool
	accts *authtest.Accounts
	e     *gin.Engine
}

type opts struct {
	maxConns int32           // 0 = sharedServerConns
	redis    *goredis.Client // nil = testenv Redis (if any); see redisDown
	log      io.Writer       // nil = discard
}

// sharedServerConns caps the harness pool. The dev PostgreSQL is shared by every namespace and agent (97 slots), and
// testenv.PG allows 40 connections per pool: 100 parallel castVote calls opened up to 40, and when other packages or
// agents were using the server at the same time it refused them (SQLSTATE 53300 "too many clients") and castVote
// answered 500 (the E33 flake, 2026-12-22). Requests above the cap wait for a connection, as on a production pool;
// 10 transactions still race on uq_votes at once.
const sharedServerConns = 10

func newHarness(t *testing.T, o opts) *harness {
	t.Helper()
	_ = testenv.PG(t) // only for the skip without YT_TEST_PG_DSN and the one-time migration; its pool is not used
	if o.maxConns == 0 {
		o.maxConns = sharedServerConns
	}
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = o.maxConns
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	rdb, n := testenv.Redis(t)
	if o.redis != nil {
		rdb = o.redis
	}
	w := o.log
	if w == nil {
		w = io.Discard
	}
	log := logging.NewTo(w, "api-server", "debug")
	accts := &authtest.Accounts{}
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{Module(Deps{
		Pool: pool, Redis: rdb, NS: n, Clock: clock.Real{}, Gates: authtest.Gates(accts), Log: log, Claims: claimsAdapter{},
	})})
	return &harness{t: t, pool: pool, accts: accts, e: e}
}

func (h *harness) user() string { return testenv.NewUser(h.t, h.pool, "human") }

func (h *harness) claim(folded bool) string {
	return testenv.NewClaim(h.t, h.pool, h.user(), folded).ID
}

// cast posts castVote; key "" = a fresh key, "-" = no header. token is the bearer (authtest: the user id).
func (h *harness) cast(token, claimID, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/claims/"+claimID+"/votes", strings.NewReader(body))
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

func (h *harness) unlike(token, claimID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/claims/"+claimID+"/votes/like", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	return w
}

const (
	like        = `{"kind":"like","value":"like"}`
	dislike     = `{"kind":"like","value":"dislike"}`
	credible    = `{"kind":"credibility","value":"credible"}`
	notCredible = `{"kind":"credibility","value":"not_credible"}`
	partly      = `{"kind":"credibility","value":"partly_credible"}` // CI-O-003
)

func (h *harness) count(sql string, args ...any) int {
	var n int
	require.NoError(h.t, h.pool.QueryRow(context.Background(), sql, args...).Scan(&n))
	return n
}

func (h *harness) votes(claimID string) int {
	return h.count(`SELECT count(*) FROM votes WHERE claim_id = $1`, claimID)
}

func (h *harness) stats(claimID string) oapi.ClaimStats {
	s, err := Reader{}.Stats(context.Background(), h.pool, claimID)
	require.NoError(h.t, err)
	return s
}

// events returns the vote.cast payloads of claimID, oldest first.
func (h *harness) events(claimID string) []map[string]any {
	rows, err := h.pool.Query(context.Background(),
		`SELECT payload FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'vote.cast' ORDER BY created_at, id`, claimID)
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

func myVotes(t *testing.T, w *httptest.ResponseRecorder) oapi.MyVotes {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	schemaCheck(t, "MyVotes", w.Body.Bytes())
	var m oapi.MyVotes
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &m))
	return m
}

func cred(v string) *oapi.MyVotesCredibility { c := oapi.MyVotesCredibility(v); return &c }

func intp(n int) *int    { return &n }
func boolp(b bool) *bool { return &b }

// wantVotes is the expected MyVotes: dislike is always sent (CI-O-002), false unless the case sets it.
func wantVotes(m oapi.MyVotes) oapi.MyVotes {
	if m.Dislike == nil {
		m.Dislike = boolp(false)
	}
	return m
}

// wantStats is the expected ClaimStats: dislike_count is always sent (CI-O-002), 0 unless the case sets it.
func wantStats(s oapi.ClaimStats) oapi.ClaimStats {
	if s.DislikeCount == nil {
		s.DislikeCount = intp(0)
	}
	if s.PartlyCredibleCount == nil { // always sent too (CI-O-003)
		s.PartlyCredibleCount = intp(0)
	}
	return s
}

type errBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func errOf(t *testing.T, w *httptest.ResponseRecorder) errBody {
	t.Helper()
	schemaCheck(t, "Error", w.Body.Bytes())
	var e errBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &e))
	return e
}

var (
	contractOnce sync.Once
	contractDoc  *openapi3.T
	contractErr  error
)

// schemaCheck validates body against components.schemas[name] of api/openapi.yaml.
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

// TestFR_CL_4_CastAndChange_Integration: one vote per kind, the credibility vote can be changed, like and credibility
// are independent, the stats follow at once (FR-CL-4: within 5 s), and vote.cast never carries the value.
func TestFR_CL_4_CastAndChange_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	c, u := h.claim(false), h.user()

	require.Equal(t, wantVotes(oapi.MyVotes{Like: true}), myVotes(t, h.cast(u, c, "", like)))
	require.Equal(t, wantVotes(oapi.MyVotes{Like: true, Credibility: cred("credible")}), myVotes(t, h.cast(u, c, "", credible)))
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 1, CredibleCount: 1, ParticipantCount: 1}), h.stats(c))

	start := time.Now()
	require.Equal(t, wantVotes(oapi.MyVotes{Like: true, Credibility: cred("not_credible")}), myVotes(t, h.cast(u, c, "", notCredible)))
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 1, NotCredibleCount: 1, ParticipantCount: 1}), h.stats(c), "changed, like untouched")
	require.Less(t, time.Since(start), 5*time.Second)
	require.Equal(t, 2, h.votes(c), "one row per kind")

	// the same value again with a new key: 200, same result, nothing written
	require.Equal(t, wantVotes(oapi.MyVotes{Like: true, Credibility: cred("not_credible")}), myVotes(t, h.cast(u, c, "", notCredible)))
	require.Equal(t, wantVotes(oapi.MyVotes{Like: true, Credibility: cred("not_credible")}), myVotes(t, h.cast(u, c, "", like)))

	// another user's votes count separately
	u2 := h.user()
	require.Equal(t, wantVotes(oapi.MyVotes{Credibility: cred("not_credible")}), myVotes(t, h.cast(u2, c, "", notCredible)))
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 1, NotCredibleCount: 2, ParticipantCount: 2}), h.stats(c))

	// removing the like leaves the credibility vote (FR-CL-3: the two bars are independent)
	require.Equal(t, wantVotes(oapi.MyVotes{Credibility: cred("not_credible")}), myVotes(t, h.unlike(u, c)))
	require.Equal(t, wantStats(oapi.ClaimStats{NotCredibleCount: 2, ParticipantCount: 2}), h.stats(c), "a user with a credibility vote still takes part")

	ev := h.events(c)
	require.Equal(t, []map[string]any{
		{"claim_id": c, "user_id": u, "kind": "like", "removed": false},
		{"claim_id": c, "user_id": u, "kind": "credibility", "removed": false},
		{"claim_id": c, "user_id": u, "kind": "credibility", "removed": false},
		{"claim_id": c, "user_id": u2, "kind": "credibility", "removed": false},
		{"claim_id": c, "user_id": u, "kind": "like", "removed": true},
	}, ev, "one event per change, none for a repeat; no value in the payload")
}

// TestFR_CL_4_RemoveLike_Integration: removeLike deletes the row once; repeating it is 200 with no event; unknown or
// malformed ids are 404 (the contract has no 400 here); a like on a folded claim can still be withdrawn (CI-B-003).
func TestFR_CL_4_RemoveLike_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	c, u := h.claim(false), h.user()
	require.Equal(t, wantVotes(oapi.MyVotes{}), myVotes(t, h.unlike(u, c)), "nothing to remove is not an error")
	require.Empty(t, h.events(c))

	myVotes(t, h.cast(u, c, "", like))
	require.Equal(t, wantVotes(oapi.MyVotes{}), myVotes(t, h.unlike(u, c)))
	require.Equal(t, wantVotes(oapi.MyVotes{}), myVotes(t, h.unlike(u, c)))
	require.Equal(t, 0, h.votes(c))
	require.Len(t, h.events(c), 2, "cast + one removal")

	for _, id := range []string{ids.NewULID(), "not-a-ulid"} {
		w := h.unlike(u, id)
		require.Equal(t, http.StatusNotFound, w.Code, id)
		require.Equal(t, "NOT_FOUND", errOf(t, w).Code)
	}

	f := h.claim(false)
	myVotes(t, h.cast(u, f, "", like))
	_, err := h.pool.Exec(context.Background(), `UPDATE claims SET status = 'folded' WHERE id = $1`, f)
	require.NoError(t, err)
	require.Equal(t, wantVotes(oapi.MyVotes{}), myVotes(t, h.unlike(u, f)))
}

// TestFR_CL_4_E33_ConcurrentDuplicateVotes_Integration: 100 parallel identical castVote calls by one user (each with
// its own Idempotency-Key, as a double-clicking client would send) all answer 200 and leave exactly one row, a
// correct count and one event. 100 parallel calls that flip between credible and not_credible also leave one row.
// The harness pool (sharedServerConns = 10) keeps 10 transactions racing on uq_votes at once; do not lower it to 1-2,
// or the race this test exists for no longer happens.
func TestFR_CL_4_E33_ConcurrentDuplicateVotes_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	c, u := h.claim(false), h.user()

	codes := parallel(100, func(int) int { return h.cast(u, c, "", credible).Code })
	for i, code := range codes {
		require.Equal(t, http.StatusOK, code, "call %d", i)
	}
	require.Equal(t, 1, h.votes(c))
	require.Equal(t, wantStats(oapi.ClaimStats{CredibleCount: 1, ParticipantCount: 1}), h.stats(c))
	require.Len(t, h.events(c), 1, "only the call that inserted wrote an event")

	c2 := h.claim(false)
	parallel(100, func(i int) int {
		b := credible
		if i%2 == 1 {
			b = notCredible
		}
		return h.cast(u, c2, "", b).Code
	})
	require.Equal(t, 1, h.votes(c2))
	s := h.stats(c2)
	require.Equal(t, 1, s.CredibleCount+s.NotCredibleCount)
	require.Zero(t, s.LikeCount)
}

// TestFR_CL_4_E33_SameKeyRace_Integration: 100 parallel calls with ONE Idempotency-Key run the vote once. Each answer
// is either the stored 200 or 409 REQUEST_IN_PROGRESS (the Redis SETNX pre-check, or the key row while the first
// call is still open); a later replay returns the same body with Idempotent-Replayed; the same key with another body
// is 422 IDEMPOTENCY_KEY_REUSED.
func TestFR_CL_4_E33_SameKeyRace_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	c, u := h.claim(false), h.user()
	key := "race-" + ids.NewULID()

	var mu sync.Mutex
	bodies := map[string]int{}
	codes := parallel(100, func(int) int {
		w := h.cast(u, c, key, like)
		mu.Lock()
		defer mu.Unlock()
		if w.Code == http.StatusOK {
			// a replay comes from the jsonb column (other white space), so compare the decoded value
			var m oapi.MyVotes
			if json.Unmarshal(w.Body.Bytes(), &m) != nil {
				return -w.Code
			}
			raw, _ := json.Marshal(m)
			bodies[string(raw)]++
		} else if !strings.Contains(w.Body.String(), `"REQUEST_IN_PROGRESS"`) {
			return -w.Code // reported below, outside the goroutine
		}
		return w.Code
	})
	ok := 0
	for _, code := range codes {
		require.Contains(t, []int{http.StatusOK, http.StatusConflict}, code, "only the stored 200 or 409 REQUEST_IN_PROGRESS")
		if code == http.StatusOK {
			ok++
		}
	}
	require.Positive(t, ok)
	require.Len(t, bodies, 1, "every 200 is the same response")
	require.Equal(t, 1, h.votes(c))
	require.Len(t, h.events(c), 1)
	require.Equal(t, 1, h.count(`SELECT count(*) FROM idempotency_keys WHERE user_id = $1 AND key = $2`, u, key))

	w := h.cast(u, c, key, like)
	require.Equal(t, "true", w.Header().Get("Idempotent-Replayed"))
	require.Equal(t, wantVotes(oapi.MyVotes{Like: true}), myVotes(t, w))

	w = h.cast(u, c, key, credible)
	require.Equal(t, http.StatusUnprocessableEntity, w.Code)
	require.Equal(t, "IDEMPOTENCY_KEY_REUSED", errOf(t, w).Code)
	require.Equal(t, 1, h.votes(c))
}

// TestFR_CL_4_E34_FoldedClaim_Integration: every write on a folded claim answers 409 CLAIM_FOLDED "该说法已折叠" and
// writes nothing (no vote, no event, no idempotency key). Table-driven so FR-CL-3 (comment) and FR-CL-5 (evidence)
// add their rows here.
func TestFR_CL_4_E34_FoldedClaim_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	c, u := h.claim(true), h.user()
	for _, tc := range []struct {
		name string
		do   func() *httptest.ResponseRecorder
	}{
		{"vote like", func() *httptest.ResponseRecorder { return h.cast(u, c, "", like) }},
		{"vote dislike", func() *httptest.ResponseRecorder { return h.cast(u, c, "", dislike) }},
		{"vote credibility", func() *httptest.ResponseRecorder { return h.cast(u, c, "", credible) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := tc.do()
			require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
			e := errOf(t, w)
			require.Equal(t, "CLAIM_FOLDED", e.Code)
			require.Equal(t, "该说法已折叠", e.Message)
		})
	}
	require.Equal(t, 0, h.votes(c))
	require.Empty(t, h.events(c))
	require.Equal(t, 0, h.count(`SELECT count(*) FROM idempotency_keys WHERE user_id = $1`, u))
}

// TestFR_CL_4_E34_FoldDuringVote_Integration: the claim row is read FOR SHARE. A fold that holds the row makes the
// vote wait; once the fold commits the vote sees status folded and answers 409, so no vote lands on a folded claim.
func TestFR_CL_4_E34_FoldDuringVote_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	c, u := h.claim(false), h.user()
	ctx := context.Background()

	fold, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = fold.Rollback(ctx) }()
	_, err = fold.Exec(ctx, `UPDATE claims SET status = 'folded' WHERE id = $1`, c)
	require.NoError(t, err)

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- h.cast(u, c, "", credible) }()
	select {
	case w := <-done:
		t.Fatalf("the vote did not wait for the fold: %d %s", w.Code, w.Body.String())
	case <-time.After(300 * time.Millisecond):
	}
	require.NoError(t, fold.Commit(ctx))
	w := <-done
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Equal(t, "CLAIM_FOLDED", errOf(t, w).Code)
	require.Equal(t, 0, h.votes(c))
}

// TestFR_CL_4_Refusals_Integration: what is refused before or instead of a vote, and that it writes nothing.
func TestFR_CL_4_Refusals_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	c, u := h.claim(false), h.user()
	banned := h.user()
	h.accts.Ban(banned)
	ai := testenv.NewUser(t, h.pool, "ai")

	for _, tc := range []struct {
		name, token, claim, key, body string
		status                        int
		code                          string
	}{
		{"no token (E14)", "", c, "", like, 401, "LOGIN_REQUIRED"},
		{"bad token", "nope", c, "", like, 401, "UNAUTHENTICATED"},
		{"banned", banned, c, "", like, 403, "ACCOUNT_BANNED"},
		{"banned dislike", banned, c, "", dislike, 403, "ACCOUNT_BANNED"},
		{"ai account", "ai:" + ai, c, "", credible, 403, "FORBIDDEN"},
		{"ai account dislike", "ai:" + ai, c, "", dislike, 403, "FORBIDDEN"},
		{"ai account partly_credible", "ai:" + ai, c, "", partly, 403, "FORBIDDEN"},
		{"banned partly_credible", banned, c, "", partly, 403, "ACCOUNT_BANNED"},
		{"partly_credible no token (E14)", "", c, "", partly, 401, "LOGIN_REQUIRED"},
		{"partly_credible without key", u, c, "-", partly, 400, "IDEMPOTENCY_KEY_REQUIRED"},
		{"partly_credible is not a like value", u, c, "", `{"kind":"like","value":"partly_credible"}`, 400, "VALIDATION_FAILED"},
		{"no idempotency key", u, c, "-", like, 400, "IDEMPOTENCY_KEY_REQUIRED"},
		{"dislike without key", u, c, "-", dislike, 400, "IDEMPOTENCY_KEY_REQUIRED"},
		{"kind/value mismatch", u, c, "", `{"kind":"like","value":"credible"}`, 400, "VALIDATION_FAILED"},
		{"dislike is not a credibility value", u, c, "", `{"kind":"credibility","value":"dislike"}`, 400, "VALIDATION_FAILED"},
		{"dislike no token (E14)", "", c, "", dislike, 401, "LOGIN_REQUIRED"},
		{"unknown kind", u, c, "", `{"kind":"dislike","value":"like"}`, 400, "VALIDATION_FAILED"},
		{"not json", u, c, "", `{`, 400, "VALIDATION_FAILED"},
		{"too large", u, c, "", `{"kind":"like","value":"like","pad":"` + strings.Repeat("x", maxBody) + `"}`, 400, "VALIDATION_FAILED"},
		{"malformed claim id", u, "nope", "", like, 400, "VALIDATION_FAILED"},
		{"unknown claim", u, ids.NewULID(), "", like, 404, "NOT_FOUND"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := h.cast(tc.token, tc.claim, tc.key, tc.body)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Equal(t, tc.code, errOf(t, w).Code)
		})
	}
	require.Equal(t, 0, h.votes(c))
	require.Empty(t, h.events(c))
	require.Equal(t, 0, h.count(`SELECT count(*) FROM idempotency_keys WHERE user_id = ANY($1)`, []string{u, banned, ai}))

	// removeLike: login and an active account are required too
	require.Equal(t, "LOGIN_REQUIRED", errOf(t, h.unlike("", c)).Code)
	require.Equal(t, "ACCOUNT_BANNED", errOf(t, h.unlike(banned, c)).Code)
}

// TestNfrSec_VoteForbidden_Integration (CI-B-003 (1)(2), castVote x-errors FORBIDDEN): the creator of a claim may like
// it but gets 403 FORBIDDEN for a credibility vote, also when it is a change of a vote that does not exist yet; the AI
// account gets 403 FORBIDDEN for both kinds. A refusal writes no vote, no event and no idempotency key, and another
// user's credibility vote on the same claim still works.
func TestNfrSec_VoteForbidden_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	creator := h.user()
	c := testenv.NewClaim(t, h.pool, creator, false).ID
	ai := testenv.NewUser(t, h.pool, "ai")

	for _, body := range []string{credible, partly, `{"kind":"credibility","value":"not_credible"}`} {
		w := h.cast(creator, c, "", body)
		require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
		e := errOf(t, w)
		require.Equal(t, "FORBIDDEN", e.Code)
		require.Equal(t, "不能给自己发起的说法投可信度票", e.Message)
	}
	for _, body := range []string{like, dislike, credible, partly} {
		w := h.cast("ai:"+ai, c, "", body)
		require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
		require.Equal(t, "FORBIDDEN", errOf(t, w).Code)
		require.Equal(t, "AI 账号不能投票", errOf(t, w).Message)
	}
	require.Equal(t, 0, h.votes(c))
	require.Empty(t, h.events(c))
	require.Equal(t, 0, h.count(`SELECT count(*) FROM idempotency_keys WHERE user_id = ANY($1)`, []string{creator, ai}))

	require.Equal(t, http.StatusOK, h.cast(creator, c, "", like).Code, "the creator may like the claim")
	require.Equal(t, wantVotes(oapi.MyVotes{Dislike: boolp(true)}), myVotes(t, h.cast(creator, c, "", dislike)),
		"the creator may dislike the claim, under the rule of like (CI-O-002)")
	require.Equal(t, http.StatusOK, h.cast(h.user(), c, "", credible).Code, "others vote on credibility as before")
	require.Equal(t, 2, h.votes(c))
}

// TestFR_CL_4_PoolOfTwo_Integration (AGENTS.md §8): 12 concurrent votes and like removals on a pool of 2 connections
// finish; nothing inside the transaction takes a second pool connection.
func TestFR_CL_4_PoolOfTwo_Integration(t *testing.T) {
	h := newHarness(t, opts{maxConns: 2})
	c := h.claim(false)
	users := make([]string, 12)
	for i := range users {
		users[i] = h.user()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	codes := parallel(12, func(i int) int {
		if ctx.Err() != nil {
			return 0
		}
		if i%3 == 2 {
			return h.unlike(users[i], c).Code
		}
		return h.cast(users[i], c, "", like).Code
	})
	for i, code := range codes {
		require.Equal(t, http.StatusOK, code, "call %d", i)
	}
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 8, ParticipantCount: 8}), h.stats(c))
}

// TestFR_CL_4_RedisDown_Integration: Redis is only the idempotency pre-check; with a Redis that fails every command
// votes still work and replays still come from PostgreSQL.
func TestFR_CL_4_RedisDown_Integration(t *testing.T) {
	dead := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	t.Cleanup(func() { _ = dead.Close() })
	h := newHarness(t, opts{redis: dead})
	c, u := h.claim(false), h.user()
	key := "down-" + ids.NewULID()
	require.Equal(t, wantVotes(oapi.MyVotes{Credibility: cred("credible")}), myVotes(t, h.cast(u, c, key, credible)))
	w := h.cast(u, c, key, credible)
	require.Equal(t, "true", w.Header().Get("Idempotent-Replayed"))
	require.Equal(t, 1, h.votes(c))
}

// TestFR_CL_4_NoVoteValueInLogs_Integration: the value of a vote and the token never appear in a log line (AGENTS.md
// §8: vote values are not logged), at debug level, on success and on refusal.
func TestFR_CL_4_NoVoteValueInLogs_Integration(t *testing.T) {
	var buf safeBuffer
	h := newHarness(t, opts{log: &buf})
	c, u := h.claim(false), h.user()
	myVotes(t, h.cast(u, c, "", notCredible))
	myVotes(t, h.cast(u, c, "", credible))
	h.cast(u, c, "", `{"kind":"credibility","value":"like"}`)
	logs := buf.String()
	require.NotEmpty(t, logs, "the request log is captured")
	for _, s := range []string{"credible", "Bearer"} {
		require.NotContains(t, logs, s)
	}
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *safeBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// parallel runs fn(0..n-1) at the same moment and returns the results in order.
func parallel(n int, fn func(i int) int) []int {
	out := make([]int, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			out[i] = fn(i)
		}()
	}
	close(start)
	wg.Wait()
	return out
}
