//go:build integration

package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/cmd/worker/reconcile"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestNfrCons_ReconcileTipShopAdjust_Integration: the postings outside the bounty flow (the M1 suite in cmd/api covers
// P-TOPUP, P-PUBLISH, P-SETTLE, P-REFUND, P-RELEASE), each written with its business record, reconcile to zero:
// P-TIP (a tips row; between users, not consumption), P-SHOP (a paid shop order; consumption), P-ADJUST (against
// platform_payable; an adjustment). The balances match the hand-computed ones, and a run over every user (the daily
// job) works on the shared database and keeps Σ over all accounts at 0.
func TestNfrCons_ReconcileTipShopAdjust_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	buyer, author := testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human")
	evidence := testenv.NewEvidence(t, pool, author)
	lp := ledger.NewPoster(clock.Real{}, outbox.ProducerWorker)
	order, tip, item, shopOrder, approval := ids.NewULID(), ids.NewULID(), ids.NewULID(), ids.NewULID(), ids.NewULID()
	idem := ledger.TipIdem(buyer, "k-"+ids.NewULID())
	payable := ledger.Account{Kind: ledger.KindPlatformPayable}

	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		r, err := lp.Post(ctx, tx, ledger.TopupPosting(order, buyer, 1000))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO topup_orders (id, user_id, amount_cny, points, status, expires_at, paid_at, txn_id)
			VALUES ($1, $2, 100, 1000, 'paid', now() + interval '30 minutes', now(), $3)`, order, buyer, r.TxnID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tips (id, evidence_id, from_user, amount, idem_key) VALUES ($1, $2, $3, 7, $4)`,
			tip, evidence, buyer, idem); err != nil {
			return err
		}
		if _, err := lp.Post(ctx, tx, ledger.TipPosting(tip, idem, buyer, author, 7)); err != nil {
			return err
		}
		shop := ledger.Posting{Key: "shop:" + shopOrder + ":pay", BizType: "shop", RefType: "shop_order", RefID: shopOrder,
			Legs: []ledger.Leg{{From: ledger.UserAvailable(buyer), To: ledger.PlatformIncome(), Amount: 120}}}
		require.Equal(t, int64(120), ledger.Consumption(shop))
		r, err = lp.Post(ctx, tx, shop)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO shop_items (id, name, price) VALUES ($1, '测试商品', 120)`, item); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO shop_orders (id, user_id, item_id, price, idem_key, txn_id)
			VALUES ($1, $2, $3, 120, $4, $5)`, shopOrder, buyer, item, "shop-"+shopOrder, r.TxnID); err != nil {
			return err
		}
		_, err = lp.Post(ctx, tx, ledger.Posting{Key: "adjust:" + approval + ":post", BizType: "adjust",
			RefType: "approval_request", RefID: approval, Legs: []ledger.Leg{{From: payable, To: ledger.UserAvailable(buyer), Amount: 50}}})
		return err
	}))

	users := []string{buyer, author}
	start := time.Now()
	rep, err := reconcile.Run(ctx, pool, users, time.Now().UTC())
	require.NoError(t, err)
	t.Logf("scoped run (2 users): %s", time.Since(start).Round(time.Millisecond))
	assert.Empty(t, rep.Diffs, "tip, shop order and adjustment reconcile to zero")
	assert.Equal(t, 2, rep.CheckedCount)
	assert.Zero(t, rep.TotalBalanceSum)
	var buyerAvail, authorAvail int64
	require.NoError(t, pool.QueryRow(ctx, `SELECT balance FROM ledger_accounts WHERE owner_id = $1 AND kind = 'available'`, buyer).Scan(&buyerAvail))
	require.NoError(t, pool.QueryRow(ctx, `SELECT balance FROM ledger_accounts WHERE owner_id = $1 AND kind = 'available'`, author).Scan(&authorAvail))
	assert.Equal(t, int64(1000-7-120+50), buyerAvail, "top-up − tip − shop (consumption) + adjustment")
	assert.Equal(t, int64(7), authorAvail, "the tip, a movement between users")

	// The daily job's run: every user. Other tests' rows in the shared database may differ from business records (a
	// direct posting without a record), so only "it runs", Σ = 0 and "nothing about these two users" are asserted.
	start = time.Now()
	all, err := reconcile.Run(ctx, pool, nil, time.Now().UTC())
	require.NoError(t, err)
	t.Logf("every-user run: %d users checked, %d diffs (rows of other tests), %s", all.CheckedCount, all.DiffCount(),
		time.Since(start).Round(time.Millisecond))
	assert.Zero(t, all.TotalBalanceSum)
	assert.GreaterOrEqual(t, all.CheckedCount, 2)
	for _, d := range all.Diffs {
		for _, u := range []string{buyer, author} {
			assert.False(t, strings.HasPrefix(d.Ref, u), "diff about a user of this test: %s", d) // u, u.available, u.frozen
		}
		assert.NotEqual(t, tip, d.Ref, "diff about the tip of this test: %s", d)
	}
}

// TestNfrCons_ReconcileTipReceiver_Integration (CI-A-019 (2)): the receiver of each P-TIP is checked against the
// evidence author, read through adapters.Evidences on the job's transaction. A tip paid to the author reconciles to
// zero; a tip whose P-TIP credits another user than the author is exactly one tip_receiver diff (ref = the tip), in a
// scoped run that names only the tipper and in the every-user run. The wrong receiver's balance itself matches the
// ledger (tips received are read from the ledger), which is why this check is needed.
func TestNfrCons_ReconcileTipReceiver_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	tipper, author, other := testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human")
	evidence := testenv.NewEvidence(t, pool, author)
	lp := ledger.NewPoster(clock.Real{}, outbox.ProducerWorker)
	order := ids.NewULID()
	tipTo := func(tx pgx.Tx, receiver string) (string, error) {
		id, idem := ids.NewULID(), ledger.TipIdem(tipper, "k-"+ids.NewULID())
		if _, err := tx.Exec(ctx, `INSERT INTO tips (id, evidence_id, from_user, amount, idem_key) VALUES ($1, $2, $3, 7, $4)`,
			id, evidence, tipper, idem); err != nil {
			return "", err
		}
		_, err := lp.Post(ctx, tx, ledger.TipPosting(id, idem, tipper, receiver, 7))
		return id, err
	}
	var good, wrong string
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		r, err := lp.Post(ctx, tx, ledger.TopupPosting(order, tipper, 100))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO topup_orders (id, user_id, amount_cny, points, status, expires_at, paid_at, txn_id)
			VALUES ($1, $2, 10, 100, 'paid', now() + interval '30 minutes', now(), $3)`, order, tipper, r.TxnID); err != nil {
			return err
		}
		good, err = tipTo(tx, author)
		return err
	}))
	rep, err := reconcile.Run(ctx, pool, []string{tipper, author}, time.Now().UTC())
	require.NoError(t, err)
	require.Empty(t, rep.Diffs, "a tip paid to the evidence author reconciles to zero")

	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		wrong, err = tipTo(tx, other)
		return err
	}))
	for name, users := range map[string][]string{"scoped to the tipper": {tipper}, "every user": nil} {
		rep, err := reconcile.Run(ctx, pool, users, time.Now().UTC())
		require.NoError(t, err, name)
		var mine []string
		for _, d := range rep.Diffs {
			if d.Ref == good || d.Ref == wrong || strings.HasPrefix(d.Ref, tipper) || strings.HasPrefix(d.Ref, author) ||
				strings.HasPrefix(d.Ref, other) {
				mine = append(mine, d.String())
			}
		}
		assert.Equal(t, []string{ledger.DiffTipReceiver + " " + wrong + ": expected 1, actual 0"}, mine, name)
	}
}
