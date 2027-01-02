//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_MD_1_ReportTargets_Integration: on the production wiring (moderationTargets over claim.Directory,
// bounty.PartiesOf and account.Directory), createReport accepts each of the five target types and stores the user the
// report is about: a claim's creator, a comment's and an evidence item's author, a bounty's poster, the user itself.
// A folded claim, and a comment on it, are unknown to anyone but the claim's creator (400 on target_id, as getClaim
// hides them); an id that names nothing is 400 too. Every 201 body matches the contract.
func TestFR_MD_1_ReportTargets_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	rdb, n := testenv.Redis(t)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	schema := loadContract(t).ids["createReport"].Op.Responses.Status(http.StatusCreated).Value.Content["application/json"].Schema.Value

	access := func(user string) string {
		pair, err := tok.Issue(user, "human", 0, time.Hour)
		require.NoError(t, err)
		return pair.Access
	}
	report := func(token, targetType, targetID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/reports",
			strings.NewReader(`{"target_type":"`+targetType+`","target_id":"`+targetID+`","category":"other"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w
	}
	subjectOf := func(w *httptest.ResponseRecorder) string {
		t.Helper()
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var raw any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
		require.NoError(t, schema.VisitJSON(raw), "createReport body matches the contract")
		var v struct {
			ID string `json:"id"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
		var s string
		require.NoError(t, pool.QueryRow(ctx, `SELECT subject_user_id FROM tickets WHERE id = $1`, v.ID).Scan(&s))
		return s
	}

	reporter := access(testenv.NewUser(t, pool, "human"))
	creator, commenter, evAuthor, poster, reported := testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human"),
		testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human")
	claimID := testenv.NewClaim(t, pool, creator, false).ID
	commentID := ids.NewULID()
	_, err := pool.Exec(ctx, `INSERT INTO comments (id, claim_id, user_id, body) VALUES ($1, $2, $3, '评论')`, commentID, claimID, commenter)
	require.NoError(t, err)
	evidenceID := testenv.NewEvidence(t, pool, evAuthor)
	bountyID := ids.NewULID()
	_, err = pool.Exec(ctx, `INSERT INTO bounties (id, claim_id, poster_id, mode, reward, fee, compensation_hold, hold_state,
		acceptance_criteria, status, deadline)
		VALUES ($1, $2, $3, 'human', 100, 1, 20, 'released', '请提供原始报道的链接和发布时间', 'cancelled', now() + interval '2 days')`,
		bountyID, claimID, poster)
	require.NoError(t, err)

	assert.Equal(t, creator, subjectOf(report(reporter, "claim", claimID)))
	assert.Equal(t, commenter, subjectOf(report(reporter, "comment", commentID)))
	assert.Equal(t, evAuthor, subjectOf(report(reporter, "evidence", evidenceID)))
	assert.Equal(t, poster, subjectOf(report(reporter, "bounty", bountyID)))
	assert.Equal(t, reported, subjectOf(report(reporter, "user", reported)))

	folded := testenv.NewClaim(t, pool, creator, true).ID
	onFolded := ids.NewULID()
	_, err = pool.Exec(ctx, `INSERT INTO comments (id, claim_id, user_id, body) VALUES ($1, $2, $3, '评论')`, onFolded, folded, commenter)
	require.NoError(t, err)
	for _, c := range []struct{ typ, id string }{
		{"claim", folded}, {"comment", onFolded}, {"claim", ids.NewULID()}, {"comment", ids.NewULID()},
		{"evidence", ids.NewULID()}, {"bounty", ids.NewULID()}, {"user", ids.NewULID()},
	} {
		w := report(reporter, c.typ, c.id)
		require.Equal(t, http.StatusBadRequest, w.Code, "%s %s: %s", c.typ, c.id, w.Body.String())
		assert.Contains(t, w.Body.String(), `"field":"target_id"`)
	}
	assert.Equal(t, creator, subjectOf(report(access(creator), "claim", folded)), "the creator still sees (and may report) a folded claim")
}

// TestFR_MD_1_ReportTargets_PoolOfTwo_Integration (AGENTS.md §8): on the production wiring with a pool of 2
// connections, 12 users report the same evidence item and the same bounty at once (24 requests); all answer 201, and
// each target has exactly one ticket with 12 reports. moderationTargets reads on the request's transaction, never on a
// second pool connection, or this would deadlock.
func TestFR_MD_1_ReportTargets_PoolOfTwo_Integration(t *testing.T) {
	testenv.PG(t)
	ctx := context.Background()
	pcfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	pcfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	rdb, n := testenv.Redis(t)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}

	poster := testenv.NewUser(t, pool, "human")
	evidenceID := testenv.NewEvidence(t, pool, poster)
	bountyID := ids.NewULID()
	_, err = pool.Exec(ctx, `INSERT INTO bounties (id, claim_id, poster_id, mode, reward, fee, compensation_hold, hold_state,
		acceptance_criteria, status, deadline)
		VALUES ($1, $2, $3, 'human', 100, 1, 20, 'released', '请提供原始报道的链接和发布时间', 'cancelled', now() + interval '2 days')`,
		bountyID, testenv.NewClaim(t, pool, poster, false).ID, poster)
	require.NoError(t, err)

	tokens := make([]string, 12)
	for i := range tokens {
		pair, err := tok.Issue(testenv.NewUser(t, pool, "human"), "human", 0, time.Hour)
		require.NoError(t, err)
		tokens[i] = pair.Access
	}
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	codes := make(chan int, 2*len(tokens))
	for _, tk := range tokens {
		for _, tg := range []struct{ typ, id string }{{"evidence", evidenceID}, {"bounty", bountyID}} {
			wg.Add(1)
			go func(tk, typ, id string) {
				defer wg.Done()
				req := httptest.NewRequest(http.MethodPost, "/api/v1/reports",
					strings.NewReader(`{"target_type":"`+typ+`","target_id":"`+id+`","category":"other"}`)).WithContext(rctx)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
				req.Header.Set("Authorization", "Bearer "+tk)
				w := httptest.NewRecorder()
				e.ServeHTTP(w, req)
				codes <- w.Code
			}(tk, tg.typ, tg.id)
		}
	}
	wg.Wait()
	close(codes)
	for c := range codes {
		require.Equal(t, http.StatusCreated, c)
	}
	for _, id := range []string{evidenceID, bountyID} {
		var tickets, reports int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(DISTINCT t.id), count(r.id) FROM tickets t JOIN reports r ON r.ticket_id = t.id
			WHERE t.target_id = $1`, id).Scan(&tickets, &reports))
		assert.Equal(t, []int{1, 12}, []int{tickets, reports}, id)
	}
}
