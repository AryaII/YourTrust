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
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// publishOn publishes a mode=human bounty of 10 points on claim at the harness clock and returns its id.
func (h *harness) publishOn(claim string) (poster, id string) {
	h.t.Helper()
	poster = h.user()
	h.fund(poster, 100)
	w := h.publish(poster, h.req(claim, 10))
	require.Equal(h.t, http.StatusCreated, w.Code, w.Body.String())
	return poster, decode[oapi.BountyDetail](h.t, w).Bounty.Id
}

// takeOn moves bounty id to in_progress with a fresh taker.
func (h *harness) takeOn(id string) {
	h.t.Helper()
	taker := h.user()
	h.setRep(taker, "health", 100)
	w := h.take(taker, newKey(), id)
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
}

// claimBountyIDs calls ClaimBountyIDs on its own transaction at the harness clock.
func (h *harness) claimBountyIDs(claim string) []string {
	h.t.Helper()
	var got []string
	require.NoError(h.t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		var err error
		got, err = ClaimBountyIDs(context.Background(), tx, claim, h.clk.Now())
		return err
	}))
	return got
}

// CI-B-004 (2), CI-A-006: a claim's bounties that have not ended and those that ended in the last 30 days, newest
// first. Bounties that ended more than 30 days ago and other claims' bounties are left out. The window is inclusive: a
// bounty that ended exactly 30 days ago is listed, one that ended a second earlier is not. The end time is the
// terminal event's time (the domain clock), not updated_at.
func TestCI_B_004_ClaimBountyIDs_Integration(t *testing.T) {
	h := newHarness(t)
	t0 := h.clk.Now()
	claim, other := h.newClaim(false), h.newClaim(false)

	h.clk.Set(t0.Add(-5 * time.Hour))
	_, open := h.publishOn(claim)
	h.clk.Set(t0.Add(-4 * time.Hour))
	_, inProgress := h.publishOn(claim)
	h.takeOn(inProgress)
	h.clk.Set(t0.Add(-3 * time.Hour))
	cancelPoster, cancelledAtEdge := h.publishOn(claim)
	h.clk.Set(t0.Add(-2 * time.Hour))
	_, refundedTooOld := h.publishOn(claim)
	h.clk.Set(t0.Add(-1 * time.Hour))
	_, completed := h.publishOn(claim)
	h.takeOn(completed)
	_, otherOpen := h.publishOn(other)

	h.clk.Set(t0)
	require.Equal(t, http.StatusOK, h.cancel(cancelPoster, newKey(), cancelledAtEdge).Code) // ended at t0
	h.clk.Set(t0.Add(-time.Second))
	require.NoError(t, h.applyIn(h.svc, refundedTooOld, TrigForceRefund, nil)) // ended at t0 − 1 s
	h.clk.Set(t0.Add(10 * 24 * time.Hour))
	require.NoError(t, h.applyIn(h.svc, completed, TrigForceComplete, nil)) // ended at t0 + 10 d

	h.clk.Set(t0.Add(10*24*time.Hour + time.Minute))
	assert.Equal(t, []string{completed, refundedTooOld, cancelledAtEdge, inProgress, open}, h.claimBountyIDs(claim),
		"after every end, before any is 30 days old: open, in_progress and every ended bounty, newest first")

	h.clk.Set(t0.Add(RecentBountyWindow))
	assert.Equal(t, []string{completed, cancelledAtEdge, inProgress, open}, h.claimBountyIDs(claim),
		"ended exactly 30 days ago is listed, a second earlier is not")

	h.clk.Set(t0.Add(RecentBountyWindow + time.Second))
	assert.Equal(t, []string{completed, inProgress, open}, h.claimBountyIDs(claim))

	h.clk.Set(t0.Add(41 * 24 * time.Hour))
	assert.Equal(t, []string{inProgress, open}, h.claimBountyIDs(claim),
		"a bounty that has not ended stays listed however old")

	assert.Equal(t, []string{otherOpen}, h.claimBountyIDs(other))
	assert.Equal(t, "in_progress", h.count2status(inProgress))
}

// CI-A-006 (1): every in-flight status is listed, however long ago it was published (a bounty in arbitration for
// weeks stays on the claim page). The statuses after in_progress are set directly on a taken bounty, as in the
// FR-BT-6 illegal-state test. Two bounties published at the same instant are ordered by id, descending (on a claim of
// their own). (B8, reopen to open, is refused by Apply until FR-BT-5 and cannot be built here yet.)
func TestCI_A_006_ClaimBountyIDsInFlightAndTieBreak_Integration(t *testing.T) {
	h := newHarness(t)
	t0 := h.clk.Now()
	claim := h.newClaim(false)
	var inFlight []string
	for i, s := range []Status{StatusInProgress, StatusAIPrecheck, StatusPendingAcceptance, StatusRejected, StatusArbitrating} {
		h.clk.Set(t0.Add(time.Duration(i) * time.Hour))
		_, id := h.publishOn(claim)
		h.takeOn(id)
		_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET status=$2 WHERE id=$1`, id, string(s))
		require.NoError(t, err)
		require.Equal(t, string(s), h.count2status(id))
		inFlight = append([]string{id}, inFlight...) // newest first
	}
	h.clk.Set(t0.Add(90 * 24 * time.Hour))
	assert.Equal(t, inFlight, h.claimBountyIDs(claim), "every in-flight bounty is listed, newest first, 90 days on")

	claim = h.newClaim(false)
	_, a := h.publishOn(claim) // same clock instant
	_, b := h.publishOn(claim)
	want := []string{a, b}
	if a < b {
		want = []string{b, a}
	}
	assert.Equal(t, want, h.claimBountyIDs(claim), "equal created_at: id descending")
}

// CI-A-006 (2): at most MaxClaimBountyIDs ids, newest first; the oldest are cut whatever their status (the oldest
// here is in_progress). The cap counts listed bounties only: the newest bounty of the claim ended more than 30 days
// ago, is filtered out, and does not use up a place.
func TestCI_A_006_ClaimBountyIDsCap_Integration(t *testing.T) {
	h := newHarness(t)
	t0 := h.clk.Now()
	claim := h.newClaim(false)
	const n = MaxClaimBountyIDs + 2
	var listed []string // newest first
	for i := 0; i < n; i++ {
		h.clk.Set(t0.Add(-60*24*time.Hour + time.Duration(i)*time.Minute))
		_, id := h.publishOn(claim)
		if i == 0 {
			h.takeOn(id)
		}
		listed = append([]string{id}, listed...)
	}
	h.clk.Set(t0.Add(-60*24*time.Hour + time.Duration(n)*time.Minute))
	poster, endedLongAgo := h.publishOn(claim)
	require.Equal(t, http.StatusOK, h.cancel(poster, newKey(), endedLongAgo).Code)

	h.clk.Set(t0)
	got := h.claimBountyIDs(claim)
	require.Len(t, got, MaxClaimBountyIDs)
	assert.Equal(t, listed[:MaxClaimBountyIDs], got, "the 50 newest listed bounties; the two oldest are cut")
	assert.NotContains(t, got, endedLongAgo)
}

// Unknown, malformed and empty claim ids give an empty, non-nil slice (bounty_ids serialises as [] not null).
func TestCI_B_004_ClaimBountyIDsEmpty_Integration(t *testing.T) {
	h := newHarness(t)
	for _, id := range []string{ids.NewULID(), "not-a-ulid", "", h.newClaim(false)} {
		got := h.claimBountyIDs(id)
		require.NotNil(t, got, id)
		assert.Empty(t, got, id)
	}
}

// AGENTS.md §8: ClaimBountyIDs runs on the caller's transaction. With a pool of exactly one connection, held by the
// open transaction, any second checkout would block until the context times out; the call must return at once.
func TestCI_B_004_ClaimBountyIDsOnCallerTx_Integration(t *testing.T) {
	h := buildHarnessPool(t, true, 1)
	claim := h.newClaim(false)
	_, id := h.publishOn(claim)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var got []string
	require.NoError(t, db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		var err error
		got, err = ClaimBountyIDs(ctx, tx, claim, h.clk.Now())
		return err
	}))
	assert.Equal(t, []string{id}, got)
}
