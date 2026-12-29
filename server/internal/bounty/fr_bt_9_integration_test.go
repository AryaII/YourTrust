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
// that a reader who is not a party gets submissions [], only the card (CI-A-031 (1)); from result_public_at on the
// accepted submission in full, materials included (CI-A-031 (3)). Every way into completed sets result_public_at
// (B10, B14, B16; CI-A-031 (2)); a bounty completed before that rule falls back to the completion event + 30 d.

const publicAfter = 30 * 24 * time.Hour

// requirePublicView checks what a non-party sees: nothing before the result is public, then exactly the accepted
// submission with body and note, with its materials and their 15-minute links as the parties get them (CI-A-031
// (3)), and no pre-check reasons. Every body passes the BountyDetail schema.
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
	assert.Nil(t, s.Evidence[0].Materials)
	require.NotNil(t, s.Evidence[1].MaterialKeys)
	assert.Equal(t, []string{"u/01ABC/notice.png"}, *s.Evidence[1].MaterialKeys)
	require.NotNil(t, s.Evidence[1].Materials, "materials are public with the rest of the result")
	require.Len(t, *s.Evidence[1].Materials, 1)
	mr := (*s.Evidence[1].Materials)[0]
	assert.Equal(t, oapi.MaterialRef{Id: mr.Id, Mime: "image/png", SizeBytes: 118, DownloadUrl: fakeURL("u/01ABC/notice.png")}, mr)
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

// B16 (mediated) and B14 (arbitrated for the taker), through CloseArbitration, set result_public_at = completion +
// 30 d as B10 does (CI-A-031 (2)), and the result is public from exactly then. The submission under arbitration is
// the accepted one. B15 (refunded) sets nothing.
func TestFR_BT_9_ArbitratedSetsResultPublicAt_Integration(t *testing.T) {
	for _, outcome := range []string{ArbitrationOutcomeMediated, ArbitrationOutcomeTaker} {
		t.Run(outcome, func(t *testing.T) {
			h := newHarness(t)
			id, completedAt := h.closedByArbitration(outcome)
			pub := h.resultPublicAt(id)
			require.NotNil(t, pub, "%s sets result_public_at", outcome)
			assert.WithinDuration(t, completedAt.Add(publicAfter), *pub, time.Second)

			stranger := h.user()
			h.clk.Set(pub.Add(-time.Second))
			requirePublicView(t, h.detailAs(stranger, id), false, 0)
			h.clk.Set(*pub)
			requirePublicView(t, h.detailAs(stranger, id), true, 1)
		})
	}
	t.Run(ArbitrationOutcomePoster, func(t *testing.T) {
		h := newHarness(t)
		id, _ := h.closedByArbitration(ArbitrationOutcomePoster)
		assert.Nil(t, h.resultPublicAt(id), "B15 ends refunded: no public result")
		h.clk.Advance(2 * publicAfter)
		requirePublicView(t, h.detailAs(h.user(), id), false, 0)
	})
}

// A bounty completed by B14 or B16 before CI-A-031 (2) has result_public_at NULL (no backfill): its public time is
// the time of its completion event + 30 d.
func TestFR_BT_9_LegacyNullFromCompletionTime_Integration(t *testing.T) {
	h := newHarness(t)
	id, completedAt := h.closedByArbitration(ArbitrationOutcomeMediated)
	_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET result_public_at = NULL WHERE id = $1`, id)
	require.NoError(t, err)

	stranger := h.user()
	h.clk.Set(completedAt.Add(publicAfter - time.Second))
	requirePublicView(t, h.detailAs(stranger, id), false, 0)
	h.clk.Set(completedAt.Add(publicAfter))
	requirePublicView(t, h.detailAs(stranger, id), true, 1)
}

// closedByArbitration brings a bounty through B13 to arbitrating and closes it with outcome through
// ArbitrationSide.CloseArbitration, the entry point module arbitration uses (mediated at 70 %; taker with three
// arbitrators and the seeded percentages). It returns the bounty id and the time of the close.
func (h *harness) closedByArbitration(outcome string) (string, time.Time) {
	h.t.Helper()
	poster, taker, id := h.passed(100)
	require.Equal(h.t, http.StatusOK, h.reject(poster, newKey(), id, rejectBody()).Code)
	require.NoError(h.t, h.applyIn(h.svc, id, TrigRequestArbitration, &taker))
	h.clk.Advance(24 * time.Hour)
	closedAt := h.clk.Now()
	c := ArbitrationClose{Outcome: outcome}
	switch outcome {
	case ArbitrationOutcomeMediated:
		c.Mediation = &Mediation{Ratio: 70}
	case ArbitrationOutcomeTaker:
		c.Compensation = &Compensation{Arbitrators: [3]string{h.user(), h.user(), h.user()}, PctTaker: 10, PctArbitrators: 9}
	}
	side := ArbitrationSide{svc: h.svc}
	require.NoError(h.t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		_, err := side.CloseArbitration(context.Background(), tx, id, c, closedAt)
		return err
	}))
	return id, closedAt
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
