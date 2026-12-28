//go:build integration

package main

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/cmd/worker/reconcile"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// claimDir is the part of bounty.Directory that Publish reads: one claim, not folded.
type claimDir struct {
	bounty.Directory
	claim bounty.ClaimInfo
}

func (d claimDir) Claim(context.Context, pgx.Tx, string) (bounty.ClaimInfo, error) {
	return d.claim, nil
}
func (d claimDir) Nickname(context.Context, pgx.Tx, string) (string, error) { return "poster", nil }

// TestFR_BT_11_ReconcileAIFailed_Integration: the reconciliation knows B3b and B8b. Three AI bounties of one poster
// end refunded with reason ai_failed (B3b from open, B3b from in_progress after a return, B8b after the third return)
// and one stays in ai_precheck; the poster and the AI user reconcile to zero (the fee is consumption, the refunded
// rewards are no longer frozen, nothing was held). Then two drifts, each written and reconciled inside a transaction
// that is rolled back, are reported: a P-REFUND for the live bounty (one refund too many), and a bounty marked
// refunded without its P-REFUND.
func TestFR_BT_11_ReconcileAIFailed_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
	poster, ai := testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "ai")
	claim := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false)
	svc := bounty.NewService(bounty.Deps{Pool: pool, Clock: clk,
		Directory: claimDir{claim: bounty.ClaimInfo{ID: claim.ID, Title: claim.Title, Domain: claim.Domain}}})
	lp := ledger.NewPoster(clk, outbox.ProducerServer)

	order := ids.NewULID()
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		r, err := lp.Post(ctx, tx, ledger.TopupPosting(order, poster, 1000))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO topup_orders (id, user_id, amount_cny, points, status, expires_at, paid_at, txn_id)
			VALUES ($1, $2, 100, 1000, 'paid', now() + interval '30 minutes', now(), $3)`, order, poster, r.TxnID)
		return err
	}))

	pcfg, err := svc.PublishConfig(ctx)
	require.NoError(t, err)
	vcfg, err := svc.VerifyConfig(ctx)
	require.NoError(t, err)
	tm, err := svc.TimingConfig(ctx)
	require.NoError(t, err)
	publish := func(reward int64) string {
		var id string
		require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
			d, err := svc.Publish(ctx, tx, pcfg, poster, bounty.PublishInput{ClaimID: claim.ID, Reward: reward, Mode: bounty.ModeAI,
				AcceptanceCriteria: "需要提供原始出处链接", Deadline: clk.Now().Add(48 * time.Hour)}, clk.Now())
			id = d.Bounty.Id
			return err
		}))
		return id
	}
	// record is what the ai-task-dispatcher does with ai.verify_requested (CI-A-028 (1)).
	record := func(id string) string {
		task := ids.NewULID()
		require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
			ok, err := bounty.RecordVerifyTask(ctx, tx, id, task)
			require.True(t, ok)
			return err
		}))
		return task
	}
	verify := func(id string) string {
		var sub string
		task := record(id)
		require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
			got, err := svc.ApplyVerifyResult(ctx, tx, vcfg, bounty.VerifyResult{TaskID: task, BountyID: id, AIUserID: ai,
				Evidence: []bounty.VerifyEvidence{{Stance: "refute", Body: "官方公告。", SourceURL: "https://gov.example/n/1"}}}, clk.Now())
			sub = got.SubmissionID
			return err
		}))
		require.NotEmpty(t, sub)
		return sub
	}
	fail := func(id, sub string, round int) string {
		var rule string
		require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
			got, err := svc.ApplyPrecheckResult(ctx, tx, tm, bounty.PrecheckResult{TaskID: ids.NewULID(), BountyID: id,
				SubmissionID: sub, Round: round, Reasons: []string{"来源不可核实"}, Model: "fake"}, clk.Now())
			rule = got.Rule
			return err
		}))
		return rule
	}
	failVerify := func(id string) {
		task := record(id)
		require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
			got, err := svc.FailVerifyTask(ctx, tx, task, clk.Now())
			require.Equal(t, "B3b", got.Rule)
			return err
		}))
	}

	b3bOpen := publish(100)
	failVerify(b3bOpen)

	b3bRunning := publish(50)
	require.Equal(t, "B7", fail(b3bRunning, verify(b3bRunning), 1))
	failVerify(b3bRunning)

	b8b := publish(30)
	for round := 1; round <= 3; round++ {
		rule := fail(b8b, verify(b8b), round)
		if round < 3 {
			require.Equal(t, "B7", rule)
		} else {
			require.Equal(t, "B8b", rule)
		}
	}

	live := publish(20)
	verify(live)

	users := []string{poster, ai}
	rep, err := reconcile.Run(ctx, pool, users, clk.Now())
	require.NoError(t, err)
	assert.Empty(t, rep.Diffs, "B3b and B8b reconcile to zero")
	var avail, frozen int64
	require.NoError(t, pool.QueryRow(ctx, `SELECT balance FROM ledger_accounts WHERE owner_id=$1 AND kind='available'`, poster).Scan(&avail))
	require.NoError(t, pool.QueryRow(ctx, `SELECT balance FROM ledger_accounts WHERE owner_id=$1 AND kind='frozen'`, poster).Scan(&frozen))
	assert.Equal(t, int64(1000-4-20), avail, "four fees kept; the live bounty's reward frozen")
	assert.Equal(t, int64(20), frozen)

	drifts := map[string]func(tx pgx.Tx) error{
		"a refund posted for a bounty that is still live": func(tx pgx.Tx) error {
			p := ledger.RefundPosting(live, poster, 20)
			p.Key += "_again"
			_, err := lp.Post(ctx, tx, p)
			return err
		},
		"refunded without its P-REFUND": func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE bounties SET status='refunded' WHERE id=$1`, live)
			return err
		},
	}
	for name, mutate := range drifts {
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		require.NoError(t, mutate(tx), name)
		rep, err := reconcile.InTx(ctx, tx, users, clk.Now())
		require.NoError(t, err)
		require.NoError(t, tx.Rollback(ctx))
		kinds := map[string]bool{}
		for _, d := range rep.Diffs {
			kinds[d.Kind+" "+d.Ref] = true
		}
		assert.True(t, kinds[ledger.DiffFrozen+" "+poster], "%s: frozen of the poster reported, got %v", name, rep.Diffs)
	}
}
