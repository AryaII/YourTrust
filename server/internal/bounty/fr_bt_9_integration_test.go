//go:build integration

package bounty

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// FR-BT-9: the result of a completed bounty becomes public bounty.result_public_days (30) after completion. Before
// that a reader who is not a party gets submissions [] (the "stance and link only" preview of CI-C-012 (3) cannot be
// written in the current schema, CI-A-031 (1)); from result_public_at on the accepted submission in full.

const publicAfter = 30 * 24 * time.Hour

// requirePublicView checks what a non-party sees: nothing before the result is public, then exactly the accepted
// submission with body and note, without materials or their keys (CI-A-031 (3)), and no pre-check reasons. Every body passes the BountyDetail schema.
func requirePublicView(t *testing.T, d oapi.BountyDetail, public bool, wantSeq int) {
	t.Helper()
	assert.Equal(t, oapi.BountyDetailMyRoleOther, d.MyRole)
	assert.Nil(t, d.RejectReason)
	if !public {
		assert.Empty(t, d.Submissions)
		return
	}
	require.Len(t, d.Submissions, 1)
	s := d.Submissions[0]
	assert.Equal(t, wantSeq, s.Seq)
	assert.Empty(t, s.PrecheckReasons)
	require.Len(t, s.Evidence, 2)
	assert.Equal(t, "原始报道写的是 2019 年", s.Evidence[0].Body)
	require.NotNil(t, s.Evidence[0].SourceUrl)
	assert.Equal(t, "https://example.com/news/1", *s.Evidence[0].SourceUrl)
	assert.Nil(t, s.Evidence[1].Materials, "materials stay with the parties until CI-A-031 (3) is decided")
	assert.Nil(t, s.Evidence[1].MaterialKeys)
	assert.Equal(t, "官方公告截图", s.Evidence[1].Body)
	require.NotNil(t, s.Note)
	assert.Equal(t, "两条证据互相印证", *s.Note)
}

// A third user sees nothing until exactly result_public_at (accept + 30 d), then the accepted submission. The
// parties' views do not change. A reader without a login (Get with no caller) never sees it. Reading again gives the
// same answer: the expiry is a comparison at read time, not a job.
func TestFR_BT_9_ResultPublicAfterDays_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.passed(100)
	acceptedAt := h.clk.Now()
	require.Equal(t, http.StatusOK, h.accept(poster, newKey(), id).Code)
	pub := h.resultPublicAt(id)
	require.NotNil(t, pub)
	assert.WithinDuration(t, acceptedAt.Add(publicAfter), *pub, time.Second)

	stranger := h.user()
	requirePublicView(t, h.detailAs(stranger, id), false, 0)
	h.clk.Set(pub.Add(-time.Second))
	requirePublicView(t, h.detailAs(stranger, id), false, 0)

	h.clk.Set(*pub)
	requirePublicView(t, h.detailAs(stranger, id), true, 1)
	requirePublicView(t, h.detailAs(stranger, id), true, 1) // same answer on every read

	for _, u := range []string{poster, taker} {
		d := h.detailAs(u, id)
		require.Len(t, d.Submissions, 1)
		assert.Equal(t, 1, d.Submissions[0].Seq)
	}
	assert.Empty(t, h.getAs("", id).Submissions, "no caller: nothing is public")
}

// Only the accepted submission is public: a submission returned by the pre-check (B7) stays with the parties.
func TestFR_BT_9_OnlyAcceptedSubmission_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id, sub := h.submitted(100)
	got, err := h.applyResult(precheckResult(id, sub, 1, false))
	require.NoError(t, err)
	require.Equal(t, "B7", got.Rule)
	sub = h.resubmit(taker, id)
	got, err = h.applyResult(precheckResult(id, sub, 2, true))
	require.NoError(t, err)
	require.Equal(t, "B9", got.Rule)
	require.Equal(t, http.StatusOK, h.accept(poster, newKey(), id).Code)

	h.clk.Advance(publicAfter)
	requirePublicView(t, h.detailAs(h.user(), id), true, 2)
	assert.Len(t, h.detailAs(poster, id).Submissions, 2, "the poster still sees both")
}

// A bounty that ends refunded (B12) never has a public result, however long ago it ended.
func TestFR_BT_9_RefundedNeverPublic_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.passed(100)
	require.Equal(t, http.StatusOK, h.reject(poster, newKey(), id, rejectBody()).Code)
	require.Equal(t, http.StatusOK, h.acceptResult(taker, newKey(), id).Code)
	h.clk.Advance(2 * publicAfter)
	requirePublicView(t, h.detailAs(h.user(), id), false, 0)
}

// B16 (mediated) reaches completed without result_public_at: the public time is the completion event + 30 d
// (CI-A-031 (2)). The submission under arbitration is the accepted one.
func TestFR_BT_9_MediatedFromCompletionTime_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.passed(100)
	require.Equal(t, http.StatusOK, h.reject(poster, newKey(), id, rejectBody()).Code)
	require.NoError(t, h.applyIn(h.svc, id, TrigRequestArbitration, &taker))
	h.clk.Advance(24 * time.Hour)
	completedAt := h.clk.Now()
	require.NoError(t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		b, err := lockForTransition(context.Background(), tx, id)
		if err != nil {
			return err
		}
		_, err = h.svc.ApplyWith(context.Background(), tx, b, TrigMediated, nil, completedAt, Effects{Mediation: &Mediation{Ratio: 70}})
		return err
	}))
	require.Nil(t, h.resultPublicAt(id), "B16 does not set result_public_at")

	stranger := h.user()
	h.clk.Set(completedAt.Add(publicAfter - time.Second))
	requirePublicView(t, h.detailAs(stranger, id), false, 0)
	h.clk.Set(completedAt.Add(publicAfter))
	requirePublicView(t, h.detailAs(stranger, id), true, 1)
}

// passed brings a mode=human bounty to pending_acceptance through the production path: submit through the API, then
// a passing pre-check result through ApplyPrecheckResult (B9), which also marks the submission pass.
func (h *harness) passed(reward int64) (poster, taker, id string) {
	h.t.Helper()
	poster, taker, id, sub := h.submitted(reward)
	got, err := h.applyResult(precheckResult(id, sub, 1, true))
	require.NoError(h.t, err)
	require.Equal(h.t, "B9", got.Rule)
	return poster, taker, id
}

func (h *harness) resultPublicAt(id string) *time.Time {
	h.t.Helper()
	var p *time.Time
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT result_public_at FROM bounties WHERE id=$1`, id).Scan(&p))
	return p
}

// getAs calls Service.Get directly (the route needs a login; this reaches the guest branch).
func (h *harness) getAs(caller, id string) oapi.BountyDetail {
	h.t.Helper()
	cfg, err := h.svc.DetailConfig(context.Background())
	require.NoError(h.t, err)
	var d oapi.BountyDetail
	require.NoError(h.t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		var err error
		d, err = h.svc.Get(context.Background(), tx, cfg, caller, id, h.clk.Now())
		return err
	}))
	return d
}
