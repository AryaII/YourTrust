//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_CL_7_ListFavouritesStatementsDoNotGrowWithRows_Integration (CI-O-007 (3), the regression test of CI-B-027):
// on the production wiring, listFavourites of a page with 1 bounty row and of a page with 50 bounty rows sends the
// same number of statements to PostgreSQL, so the bounty rows' titles come from one batch call (bounty.ClaimIDsOf
// and one read of the claims) and not from a lookup per row. The two counts are compared; no absolute number is
// asserted. Every row carries the title of its bounty's claim, so the batch did run.
func TestFR_CL_7_ListFavouritesStatementsDoNotGrowWithRows_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	rdb, n := testenv.Redis(t)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	poster := testenv.NewUser(t, pool, "human")

	// userWith returns the access token of a new user whose favourites are `rows` cancelled bounties (hold released:
	// no scan of another test moves them, and they balance the ledger as they are), each on a claim of its own.
	var bounties, claims []string
	t.Cleanup(func() {
		for i, b := range bounties {
			_, _ = pool.Exec(context.Background(), `DELETE FROM favourites WHERE target_id = $1`, b)
			_, _ = pool.Exec(context.Background(), `DELETE FROM bounties WHERE id = $1`, b)
			_, _ = pool.Exec(context.Background(), `DELETE FROM claims WHERE id = $1`, claims[i]) // best effort, as above
		}
	})
	userWith := func(rows int) (string, map[string]string) {
		t.Helper()
		user := testenv.NewUser(t, pool, "human")
		titles := map[string]string{}
		for i := 0; i < rows; i++ {
			c := testenv.NewClaim(t, pool, poster, false)
			b := ids.NewULID()
			bounties, claims = append(bounties, b), append(claims, c.ID)
			_, err := pool.Exec(ctx, `INSERT INTO bounties (id, claim_id, poster_id, mode, reward, fee, compensation_hold,
				hold_state, acceptance_criteria, status, deadline)
				VALUES ($1, $2, $3, 'human', 100, 1, 20, 'released', '请提供原始报道的链接和发布时间', 'cancelled', now() + interval '2 days')`,
				b, c.ID, poster)
			require.NoError(t, err)
			_, err = pool.Exec(ctx, `INSERT INTO favourites (id, user_id, target_type, target_id, created_at, updated_at)
				VALUES ($1, $2, 'bounty', $3, now(), now())`, ids.NewULID(), user, b)
			require.NoError(t, err)
			titles[b] = c.Title
		}
		pair, err := tok.Issue(user, "human", 0, time.Hour)
		require.NoError(t, err)
		return pair.Access, titles
	}

	// list runs listFavourites (page_size 50) under testenv.Statements and checks every row's title.
	list := func(token string, titles map[string]string) int64 {
		t.Helper()
		var w *httptest.ResponseRecorder
		got := testenv.Statements(t, func(ctx context.Context) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/favourites?page_size=50", nil).WithContext(ctx)
			req.Header.Set("Authorization", "Bearer "+token)
			w = httptest.NewRecorder()
			e.ServeHTTP(w, req)
		})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var page struct {
			Items []struct {
				TargetType string  `json:"target_type"`
				TargetID   string  `json:"target_id"`
				Title      *string `json:"title"`
			} `json:"items"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
		require.Len(t, page.Items, len(titles))
		for _, it := range page.Items {
			require.Equal(t, "bounty", it.TargetType)
			require.NotNil(t, it.Title, "bounty %s has a title", it.TargetID)
			require.Equal(t, titles[it.TargetID], *it.Title)
		}
		return got
	}

	one, oneTitles := userWith(1)
	fifty, fiftyTitles := userWith(50)
	// a first call of each warms what is cached per process (parameters, the ban state), so the two measured calls
	// differ only in the number of rows
	list(one, oneTitles)
	list(fifty, fiftyTitles)
	n1, n50 := list(one, oneTitles), list(fifty, fiftyTitles)
	require.Positive(t, n1, "the statements of the request are counted")
	require.Equal(t, n1, n50, "1 bounty row: %d statements, 50 bounty rows: %d; the per-row work must be one batch", n1, n50)
}
