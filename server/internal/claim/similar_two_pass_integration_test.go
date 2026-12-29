//go:build integration

package claim

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// similarOnePass is SimilarClaims as it was before the two passes and the per-chunk LIMIT (main at a3ee0cd), verbatim:
// the reference answer.
const similarOnePass = `
SELECT m.id, m.title, m.domain, m.status, m.verdict_state, m.verdict, m.vote_count, m.evidence_count,
       m.comment_count, m.hot_score, m.last_activity_at, m.created_at, m.sim::float8 AS similarity,
       (m.ord <= $1::bigint)::boolean AS by_title
FROM (
  SELECT DISTINCT ON (t.id) t.id, t.title, t.domain, t.status, t.verdict_state, t.verdict, t.vote_count,
         t.evidence_count, t.comment_count, t.hot_score, t.last_activity_at, t.created_at,
         similarity(t.title, p.txt) AS sim, p.ord
  FROM unnest($2::text[]) WITH ORDINALITY AS p(txt, ord)
  CROSS JOIN LATERAL (
    SELECT cl.id, cl.title, cl.domain::text AS domain, cl.status, cl.verdict_state, cl.verdict, cl.vote_count,
           cl.evidence_count, cl.comment_count, cl.hot_score, cl.last_activity_at, cl.created_at
    FROM claims cl WHERE cl.status = 'normal' AND cl.title % p.txt
  ) t
  ORDER BY t.id, similarity(t.title, p.txt) DESC, p.ord
) m
ORDER BY m.sim DESC, m.hot_score DESC, m.created_at DESC, m.id DESC
LIMIT $3`

// TestFR_PL_1_SimilarTwoPassSameAnswer_Integration: the similar step of a lookup miss (NFR-PERF) gives, row for row,
// the answer of the old single pass at the configured threshold 0.3: when 5 or more claims reach 0.5 (the first pass
// is enough: fewer statements), when fewer do (the second pass runs), with ties on similarity broken by hot_score and
// age at the cut, with a second chunk that a claim matches better (by_title false), and with the same text twice (the
// earlier chunk wins the tie: by_title true).
func TestFR_PL_1_SimilarTwoPassSameAnswer_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	creator := testenv.NewUser(t, pool, "human")
	var made []string
	t.Cleanup(func() { // fold them, so no later lookup of another test meets them
		_, _ = pool.Exec(context.Background(), `UPDATE claims SET status = 'folded' WHERE id = ANY($1::bpchar[])`, made)
	})
	insert := func(title string, hot float64, age time.Duration) {
		t.Helper()
		id := ids.NewULID()
		_, err := pool.Exec(ctx, `INSERT INTO claims (id, title, domain, creator_id, hot_score, created_at, updated_at)
			VALUES ($1, $2, 'health', $3, $4, now() - $5::interval, now())`, id, title, creator, hot, fmt.Sprintf("%d seconds", int(age.Seconds())))
		require.NoError(t, err)
		made = append(made, id)
	}
	// seed puts `strong` claims of the same sentence as the page (similarity about 0.85, all equal: the cut falls
	// inside a tie on similarity, decided by hot_score, then age) and 8 that only share its phrasing (about 0.44).
	seed := func(nonce string, strong int) {
		for i := 1; i <= strong; i++ {
			insert(fmt.Sprintf("%s 网传台风将在下个月全面停运 第%d条", nonce, i), float64(i%2), time.Duration(i)*time.Minute)
		}
		for i := 1; i <= 8; i++ {
			insert(fmt.Sprintf("%s 网传地铁将在下个月停运 第%d条", nonce, i), float64(i), time.Duration(i)*time.Minute)
		}
	}
	nonce := func() string {
		var b strings.Builder
		for range 8 {
			b.WriteByte(byte('a' + rand.IntN(26))) //nolint:gosec // a test marker, not a secret
		}
		return b.String()
	}

	runAt := func(texts []string, titleChunks int, threshold float64, wantLen int) (got, want []claimdb.SimilarClaimsRow, statements int64) {
		t.Helper()
		p := claimdb.SimilarClaimsParams{TitleChunks: int64(titleChunks), Texts: texts, Lim: 5}
		statements = testenv.Statements(t, func(ctx context.Context) {
			tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			got, err = similarTwoPass(ctx, claimdb.New(tx), p, threshold)
			require.NoError(t, err)
		})
		tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		_, err = tx.Exec(ctx, `SELECT set_config('pg_trgm.similarity_threshold', $1, true)`, fmt.Sprint(threshold))
		require.NoError(t, err)
		rows, err := tx.Query(ctx, similarOnePass, p.TitleChunks, p.Texts, p.Lim)
		require.NoError(t, err)
		want, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (claimdb.SimilarClaimsRow, error) {
			var s claimdb.SimilarClaimsRow
			err := r.Scan(&s.ID, &s.Title, &s.Domain, &s.Status, &s.VerdictState, &s.Verdict, &s.VoteCount,
				&s.EvidenceCount, &s.CommentCount, &s.HotScore, &s.LastActivityAt, &s.CreatedAt, &s.Similarity, &s.ByTitle)
			return s, err
		})
		require.NoError(t, err)
		require.Len(t, want, wantLen, "the reference finds this many")
		require.Equal(t, want, got, "the same rows in the same order, by_title included")
		return got, want, statements
	}
	run := func(texts []string, titleChunks int) (got, want []claimdb.SimilarClaimsRow, statements int64) {
		return runAt(texts, titleChunks, 0.3, 5)
	}

	enough, few := nonce(), nonce()
	seed(enough, 6) // six reach 0.5: the first pass is enough
	seed(few, 2)    // two reach 0.5: the second pass adds three of the eight
	_, want, oneSQL := run([]string{enough + " 网传台风将在下个月全面停运"}, 1)
	for _, r := range want {
		require.GreaterOrEqual(t, r.Similarity, similarFirstPass, "the five are the strong ones")
		require.True(t, r.ByTitle)
	}
	_, want, twoSQL := run([]string{few + " 网传台风将在下个月全面停运"}, 1)
	require.Less(t, want[2].Similarity, similarFirstPass, "the answer reaches below the first pass")
	require.Equal(t, oneSQL+2, twoSQL, "the second pass is one more threshold and one more query, and runs only then")

	_, want, _ = run([]string{few + " 网传台风将在下个月全面停运", few + " 网传地铁将在下个月停运"}, 1)
	bySnippet := 0
	for _, r := range want {
		if !r.ByTitle {
			bySnippet++
		}
	}
	require.Positive(t, bySnippet, "a claim the snippet chunk matches better has the snippet basis")
	_, want, _ = run([]string{enough + " 网传台风将在下个月全面停运", enough + " 网传台风将在下个月全面停运"}, 1)
	for _, r := range want {
		require.True(t, r.ByTitle, "on a tie the earlier chunk (the title) wins")
	}

	// A configured threshold at or above the first pass: one pass only, at that threshold (the two strong of few).
	_, _, atFirst := runAt([]string{few + " 网传台风将在下个月全面停运"}, 1, similarFirstPass, 2)
	require.Equal(t, oneSQL, atFirst, "no first pass when the configured threshold is not below it")
	// Fewer matches than the limit: both passes run and the answer is everything the configured pass finds.
	// Two random markers and no common phrase, so no row of another test can match.
	scarce := nonce() + " " + nonce()
	for i := 1; i <= 3; i++ {
		insert(fmt.Sprintf("%s 第%d条", scarce, i), 0, time.Duration(i)*time.Minute)
	}
	_, _, both := runAt([]string{scarce}, 1, 0.3, 3)
	require.Equal(t, twoSQL, both, "both passes run when neither fills the limit")
}
