//go:build integration

package ledger

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_CL_6_Refused_Integration (CI-A-016 (4)): a tip is refused when the evidence is folded or its claim is folded
// (409 CLAIM_FOLDED) and when the author is banned or an AI account (403 FORBIDDEN, details.reason
// author_not_tippable). On every refusal no point moves: no tips row, no P-TIP, no stored key, balances unchanged.
// The happy path is TestFR_CL_6_TipMovesPoints_Integration, unchanged.
func TestFR_CL_6_Refused_Integration(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		_, err := h.pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	cases := []struct {
		name    string
		setup   func(author string) string // returns the evidence
		status  int
		code    string
		message string
		reason  string
	}{
		{"evidence folded", func(author string) string {
			ev := testenv.NewEvidence(t, h.pool, author)
			exec(`UPDATE evidences SET status = 'folded' WHERE id = $1`, ev)
			return ev
		}, http.StatusConflict, "CLAIM_FOLDED", "该证据已折叠", ""},
		{"claim folded", func(author string) string {
			ev := testenv.NewEvidence(t, h.pool, author)
			exec(`UPDATE claims SET status = 'folded' WHERE id = (SELECT claim_id FROM evidences WHERE id = $1)`, ev)
			return ev
		}, http.StatusConflict, "CLAIM_FOLDED", "该说法已折叠", ""},
		{"author banned", func(author string) string {
			ev := testenv.NewEvidence(t, h.pool, author)
			exec(`UPDATE users SET status = 'banned' WHERE id = $1`, author)
			return ev
		}, http.StatusForbidden, "FORBIDDEN", "该证据的作者不能接受打赏", ReasonAuthorNotTippable},
		{"author is the AI account", func(string) string {
			return testenv.NewEvidence(t, h.pool, testenv.NewUser(t, h.pool, "ai"))
		}, http.StatusForbidden, "FORBIDDEN", "该证据的作者不能接受打赏", ReasonAuthorNotTippable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tipper, author := h.user(), h.user()
			h.fund(tipper, 10)
			ev := tc.setup(author)
			w := h.tip(tipper, newKey(), ev, map[string]any{"amount": 10})
			require.Equal(t, tc.status, w.Code, w.Body.String())
			body := decode[map[string]any](t, w)
			require.Equal(t, tc.code, body["code"])
			require.Equal(t, tc.message, body["message"])
			if tc.reason != "" {
				require.Equal(t, map[string]any{"reason": tc.reason}, body["details"])
			}
			require.EqualValues(t, 100, h.balance(tipper, KindAvailable))
			require.EqualValues(t, 0, h.tipRows(ev))
			require.EqualValues(t, 0, h.tipTxns(tipper))
			require.EqualValues(t, 1, h.count(`SELECT count(*) FROM idempotency_keys WHERE user_id = $1`, tipper),
				"only the top-up's key is stored")
		})
	}
	requireLedgerInvariants(t, h.pool)
}

// TestFR_CL_6_RefusedReplayAfterFold_Integration: a tip that was paid replays with the same result after its evidence
// is folded, also when the stored response of the key is gone (the key, not the evidence state, decides); a new key
// on the folded evidence is refused. One payment in total.
func TestFR_CL_6_RefusedReplayAfterFold_Integration(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	tipper, author, ev := h.tipWorld()
	key := newKey()
	first := h.tip(tipper, key, ev, map[string]any{"amount": 10})
	require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
	tipID := decode[map[string]any](t, first)["tip_id"]
	_, err := h.pool.Exec(ctx, `UPDATE evidences SET status = 'folded' WHERE id = $1`, ev)
	require.NoError(t, err)

	again := h.tip(tipper, key, ev, map[string]any{"amount": 10})
	require.Equal(t, http.StatusCreated, again.Code, again.Body.String())
	require.Equal(t, tipID, decode[map[string]any](t, again)["tip_id"])
	_, err = h.pool.Exec(ctx, `DELETE FROM idempotency_keys WHERE user_id = $1 AND key = $2`, tipper, key)
	require.NoError(t, err)
	late := h.tip(tipper, key, ev, map[string]any{"amount": 10})
	require.Equal(t, http.StatusCreated, late.Code, late.Body.String())
	require.Equal(t, tipID, decode[map[string]any](t, late)["tip_id"])

	w := h.tip(tipper, newKey(), ev, map[string]any{"amount": 10})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Equal(t, "CLAIM_FOLDED", errCode(t, w))
	require.EqualValues(t, 90, h.balance(tipper, KindAvailable))
	require.EqualValues(t, 10, h.balance(author, KindAvailable))
	require.EqualValues(t, 1, h.tipTxns(tipper))
	requireLedgerInvariants(t, h.pool)
}

// TestFR_CL_6_RefusedFoldWaitsForTip_Integration: while a tip's transaction is open, a fold of its evidence or its
// claim and a ban of its author cannot commit (Evidences.ForTip holds the three rows FOR SHARE), so no fold or ban
// slips in between the check and the posting. Each write is tried with a 200 ms lock timeout and fails with 55P03
// (lock_not_available); once the tip commits, all three go through.
func TestFR_CL_6_RefusedFoldWaitsForTip_Integration(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	tipper, author, ev := h.tipWorld()
	cfg, err := h.svc.TipConfig(ctx)
	require.NoError(t, err)
	writes := []string{
		`UPDATE evidences SET status = 'folded' WHERE id = $1`,
		`UPDATE claims SET status = 'folded' WHERE id = (SELECT claim_id FROM evidences WHERE id = $1)`,
		`UPDATE users SET status = 'banned' WHERE id = (SELECT author_id FROM evidences WHERE id = $1)`,
	}
	try := func(sql string) error {
		return db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '200ms'`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, sql, ev)
			return err
		})
	}
	require.NoError(t, db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		if _, err := h.svc.Tip(ctx, tx, cfg, tipper, newKey(), ev, "10"); err != nil {
			return err
		}
		for _, sql := range writes {
			var pgErr *pgconn.PgError
			require.ErrorAs(t, try(sql), &pgErr, sql)
			require.Equal(t, "55P03", pgErr.Code, sql)
		}
		return nil
	}))
	for _, sql := range writes {
		require.NoError(t, try(sql), sql)
	}
	require.EqualValues(t, 10, h.balance(author, KindAvailable))
	requireLedgerInvariants(t, h.pool)
}
