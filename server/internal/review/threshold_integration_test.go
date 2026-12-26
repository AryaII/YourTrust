//go:build integration

package review

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
)

// Tests that need an exact number of eligible reviewers use a reputation threshold that nobody in the shared database
// reaches (aboveEveryone) and raise only their own users to it (raise). raise restores the previous scores when the
// test ends and fails the test if that does not work, so no user is ever left above a threshold; it changes only
// user_domain_reputation and never the users' switches, which ck_users_arbitrator_is_reviewer guards (an arbitrator
// cannot stop being a reviewer). Thresholds go through withParams, never through the shared config_params table.

// aboveEveryone returns max(score) + 1 of domain: a review.min_reputation that no user reaches now.
func (h *harness) aboveEveryone(domain string) int64 {
	h.t.Helper()
	var top int64
	require.NoError(h.t, h.pool.QueryRow(context.Background(),
		`SELECT COALESCE(max(score), 0) FROM user_domain_reputation WHERE domain = $1::text`, domain).Scan(&top))
	require.Less(h.t, top, int64(math.MaxInt32),
		"a user in %s has the highest possible score (a leftover of an older test run): lower it", domain)
	return top + 1
}

// raise sets the score of users (who each have a row in domain) to score and returns the restore function, which is
// also registered with t.Cleanup (it runs once). Restoring puts back every previous score and fails the test when a
// statement fails or a user is still at score.
func (h *harness) raise(domain string, score int64, users ...string) (restore func()) {
	h.t.Helper()
	ctx := context.Background()
	prev := make(map[string]int64, len(users))
	for _, u := range users {
		var s int64
		require.NoError(h.t, h.pool.QueryRow(ctx, `SELECT score FROM user_domain_reputation WHERE user_id = $1 AND domain = $2::text`,
			u, domain).Scan(&s), "user %s needs a row in %s", u, domain)
		prev[u] = s
	}
	done := false
	restore = func() {
		if done {
			return
		}
		done = true
		for u, s := range prev {
			tag, err := h.pool.Exec(ctx, `UPDATE user_domain_reputation SET score = $3 WHERE user_id = $1 AND domain = $2::text`, u, domain, s)
			if err != nil || tag.RowsAffected() != 1 {
				h.t.Errorf("restore the score of %s in %s: %v (rows %d)", u, domain, err, tag.RowsAffected())
			}
		}
		var left int
		if err := h.pool.QueryRow(ctx, `SELECT count(*) FROM user_domain_reputation WHERE user_id = ANY($1::bpchar[])
			AND domain = $2::text AND score >= $3`, users, domain, score).Scan(&left); err != nil || left != 0 {
			h.t.Errorf("users still at the threshold %d in %s: %d (%v)", score, domain, left, err)
		}
	}
	h.t.Cleanup(restore)
	tag, err := h.pool.Exec(ctx, `UPDATE user_domain_reputation SET score = $3 WHERE user_id = ANY($1::bpchar[]) AND domain = $2::text`,
		users, domain, score)
	require.NoError(h.t, err)
	require.EqualValues(h.t, len(users), tag.RowsAffected())
	return restore
}

// eligible returns the reviewers eligible in domain at threshold (no exclusions).
func (h *harness) eligible(domain string, threshold int64) []string {
	h.t.Helper()
	var got []string
	require.NoError(h.t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		var err error
		got, err = account.EligibleReviewers(context.Background(), tx, domain, int32(threshold), nil) //nolint:gosec // ≤ MaxInt32 (aboveEveryone)
		return err
	}))
	return got
}

// TestFR_RV_1_TestCleanupWithArbitrator_Integration confirms the cause of the CI failure of #179 and that the new
// cleanup does not have it. The old cleanup of the deadline tests switched the raised users off with one
// `UPDATE users SET is_reviewer = false WHERE id = ANY(...)` and ignored the error. When one of them is an arbitrator
// (the reviewer drawn from the shared database can be one of a1's FR-AR-2 users), ck_users_arbitrator_is_reviewer
// rejects the whole statement and every raised user stays eligible above the threshold: TooFewReviewers then found 3
// reviewers at 100000. Lowering the scores back does not touch the switches and works for an arbitrator too.
func TestFR_RV_1_TestCleanupWithArbitrator_Integration(t *testing.T) {
	h := newHarness(t, 0)
	threshold := h.aboveEveryone("health")
	arb, plain := h.reviewer("health", 60), h.reviewer("health", 60)
	h.exec(`UPDATE users SET is_arbitrator = true WHERE id = $1`, arb)
	t.Cleanup(func() { h.exec(`UPDATE users SET is_arbitrator = false WHERE id = $1`, arb) })
	restore := h.raise("health", threshold, arb, plain)
	require.ElementsMatch(t, []string{arb, plain}, h.eligible("health", threshold))

	_, err := h.pool.Exec(context.Background(), `UPDATE users SET is_reviewer = false WHERE id = ANY($1::bpchar[])`,
		[]string{plain, arb})
	var pgErr *pgconn.PgError
	require.True(t, errors.As(err, &pgErr), "the old cleanup fails: %v", err)
	assert.Equal(t, "23514", pgErr.Code)
	assert.Equal(t, "ck_users_arbitrator_is_reviewer", pgErr.ConstraintName)
	assert.ElementsMatch(t, []string{arb, plain}, h.eligible("health", threshold),
		"nothing was switched off: both stay eligible above the threshold (the leftover TooFewReviewers met)")

	restore()
	assert.Empty(t, h.eligible("health", threshold), "the new cleanup leaves nobody at the threshold, arbitrator or not")
	assert.Contains(t, h.eligible("health", 60), arb, "and leaves the switches alone")
}
