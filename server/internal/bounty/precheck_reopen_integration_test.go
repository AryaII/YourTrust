//go:build integration

package bounty

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// CI-A-013 (2) and (3): submissions count per taker, so a bounty reopened by B8 really can be finished by a new taker
// (E61); and a pre-check that never answers is skipped by the timeout scan (B9b).

// E61: after three failed pre-checks and the reopen, a new taker takes the bounty and submits three times (seq 1, 2, 3
// of its own); the old taker stays excluded. getBounty shows each taker only its own submissions and lists them by
// created_at; the poster sees all six in that order.
func TestFR_BT_5_E61_NewTakerSubmitsThreeTimes_Integration(t *testing.T) {
	h := newHarness(t)
	poster, oldTaker, id, sub := h.submitted(100)
	oldSubs := h.failRounds(id, oldTaker, sub)
	require.Equal(t, string(StatusOpen), h.snap(id, poster).status)

	newTaker := h.user()
	h.setRep(newTaker, "health", 100)
	h.clk.Advance(time.Minute)
	w := h.take(newTaker, newKey(), id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, h.detailAs(newTaker, id).AllowedActions, oapi.BountyDetailAllowedActionsSubmit,
		"the new taker has submissions left")

	h.clk.Advance(time.Minute)
	first := h.resubmit(newTaker, id)
	newSubs := h.failRounds(id, newTaker, first)
	for i, s := range newSubs {
		assert.Equal(t, i+1, h.seqOf(s), "seq counts this taker's submissions")
	}
	// the third failure of the new taker reopens again: both takers are excluded now
	var excluded []string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT excluded_taker_ids FROM bounties WHERE id=$1`, id).Scan(&excluded))
	assert.Equal(t, []string{oldTaker, newTaker}, excluded)

	// the old taker stays excluded
	w = h.take(oldTaker, newKey(), id)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Equal(t, string(oapi.TAKEREXCLUDED), errCode(t, w))

	// the poster sees all six by created_at; a taker of the current round sees only its own (checked before B8 with a
	// third taker below, since after a reopen a former taker is a stranger)
	all := h.detailAs(poster, id).Submissions
	require.Len(t, all, 6)
	want := append(append([]string{}, oldSubs...), newSubs...)
	for i := range all {
		assert.Equal(t, want[i], all[i].Id, "position %d", i)
		if i > 0 {
			assert.False(t, all[i].CreatedAt.Before(all[i-1].CreatedAt), "ordered by created_at")
		}
	}

	third := h.user()
	h.setRep(third, "health", 100)
	h.clk.Advance(time.Minute)
	w = h.take(third, newKey(), id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	h.clk.Advance(time.Minute)
	mine := h.resubmit(third, id)
	d := h.detailAs(third, id)
	require.Equal(t, oapi.BountyDetailMyRoleTaker, d.MyRole)
	require.Len(t, d.Submissions, 1, "a taker sees only its own submissions")
	assert.Equal(t, mine, d.Submissions[0].Id)
	assert.Equal(t, 1, d.Submissions[0].Seq)
	assert.Empty(t, h.detailAs(oldTaker, id).Submissions)
	assert.Len(t, h.detailAs(poster, id).Submissions, 7)

	// a pre-check result for an old taker's submission with the same seq as the current round is stale
	got, err := h.applyResult(precheckResult(id, oldSubs[0], 1, true))
	require.NoError(t, err)
	assert.Equal(t, "", got.Rule)
	assert.Equal(t, string(StatusAIPrecheck), h.snap(id, poster).status)
	requireLedgerInvariants(t, h.pool)
}

// precheckScan runs the pre-check timeout scan as cmd/worker does.
func (h *harness) precheckScan() int {
	h.t.Helper()
	n, err := h.workerSvc().ExpirePrechecks(context.Background(), h.pool, 50)
	require.NoError(h.t, err)
	return n
}

// B9b by timeout (CI-A-013 (3)): nothing happens before bounty.precheck_timeout_minutes (60); after it, the bounty goes
// to pending_acceptance with ai_precheck_skipped and the 48 h timer, reason precheck_skipped, no posting. A second run
// changes nothing, and a late result of the recorded task is ignored.
func TestFR_BT_5_PrecheckTimeout_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id, sub := h.submitted(100)
	task := ids.NewULID()
	require.True(t, h.recordTask(sub, task))

	// the test database is shared: other tests' bounties may be due too, so the checks look at this bounty only
	h.clk.Advance(59 * time.Minute)
	h.precheckScan()
	assert.Equal(t, string(StatusAIPrecheck), h.snap(id, poster).status, "not yet due")

	h.clk.Advance(time.Minute)
	before := h.pcSnap(id, poster, taker)
	require.GreaterOrEqual(t, h.precheckScan(), 1)
	after := h.pcSnap(id, poster, taker)
	assert.Equal(t, string(StatusPendingAcceptance), after.status)
	assert.Equal(t, before.version+1, after.version)
	assert.Equal(t, before.events+1, after.events)
	assert.Equal(t, before.txns, after.txns, "no posting")
	assert.Equal(t, before.frozen, after.frozen)
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounties WHERE id=$1 AND ai_precheck_skipped`, id))
	assert.True(t, h.dueOf(id).Equal(h.clk.Now().Add(48*time.Hour)))
	reason, actor, _ := h.lastEvent(id)
	assert.Equal(t, "precheck_skipped", reason)
	assert.Equal(t, string(ActorSystem), actor)
	assert.Equal(t, precheckSkipped, h.precheckStatus(sub))
	stored := h.storedResult(sub)
	assert.Equal(t, task, stored["task_id"])
	assert.Equal(t, precheckTimeoutCode, stored["error_code"])

	snap := h.pcSnap(id, poster, taker)
	h.precheckScan() // a second run: snap below must not change
	late := precheckResult(id, sub, 1, true)
	late.TaskID = task
	got, err := h.applyResult(late)
	require.NoError(t, err)
	assert.Equal(t, "", got.Rule, "a late result is ignored")
	assert.Equal(t, snap, h.pcSnap(id, poster, taker))
	requireLedgerInvariants(t, h.pool)
}

// The timeout counts from the current submission: after a return (B7) and a resubmit, the clock starts again; and a
// bounty that left ai_precheck is never touched.
func TestFR_BT_5_PrecheckTimeoutCountsFromCurrentSubmission_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id, sub := h.submitted(100)
	_, _, doneID, doneSub := h.submitted(100)
	got, err := h.applyResult(precheckResult(doneID, doneSub, 1, true))
	require.NoError(t, err)
	require.Equal(t, "B9", got.Rule)

	h.clk.Advance(50 * time.Minute)
	got, err = h.applyResult(precheckResult(id, sub, 1, false))
	require.NoError(t, err)
	require.Equal(t, "B7", got.Rule)
	h.clk.Advance(5 * time.Minute)
	h.resubmit(taker, id)

	h.clk.Advance(30 * time.Minute) // 85 min after the first submission, 30 after the second
	h.precheckScan()
	assert.Equal(t, string(StatusAIPrecheck), h.snap(id, poster).status)
	h.clk.Advance(30 * time.Minute)
	h.precheckScan()
	assert.Equal(t, string(StatusPendingAcceptance), h.snap(id, poster).status)
	assert.Equal(t, precheckFail, h.precheckStatus(sub), "the first submission keeps its outcome")
	requireLedgerInvariants(t, h.pool)
}

// A result and the timeout scan at the same moment, on a pool of 2 connections with 12 contenders (6 results, 6
// scans): every call returns, exactly one moves the bounty (AGENTS.md §8), the other contenders write nothing.
// Repeated over several bounties so both orders occur.
func TestFR_BT_5_PrecheckTimeoutRacesResult_Integration(t *testing.T) {
	h := buildHarnessPool(t, false, 2)
	resultWins := 0
	for n := 0; n < 4; n++ {
		poster, taker, id, sub := h.submitted(100)
		h.clk.Advance(61 * time.Minute)
		before := h.pcSnap(id, poster, taker)

		var wg sync.WaitGroup
		start := make(chan struct{})
		applied := make([]bool, 12)
		errs := make([]error, 12)
		for i := 0; i < 12; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				if i%2 == 0 {
					got, err := h.applyResult(precheckResult(id, sub, 1, true))
					applied[i], errs[i] = got.Rule != "", err
					return
				}
				// the shared test database may hold other due bounties, so the scan's count is not this bounty's
				_, errs[i] = h.workerSvc().ExpirePrechecks(context.Background(), h.pool, 50)
			}(i)
		}
		close(start)
		wg.Wait()

		results := 0
		for i := range errs {
			require.NoError(t, errs[i])
			if applied[i] {
				results++
			}
		}
		require.LessOrEqual(t, results, 1, "at most one result applies")
		after := h.pcSnap(id, poster, taker)
		assert.Equal(t, string(StatusPendingAcceptance), after.status)
		assert.Equal(t, before.version+1, after.version, "the bounty moved exactly once")
		assert.Equal(t, before.events+1, after.events)
		assert.Equal(t, before.txns, after.txns)
		if results == 1 {
			assert.Equal(t, precheckPass, h.precheckStatus(sub), "the result won")
			resultWins++
		} else {
			assert.Equal(t, precheckSkipped, h.precheckStatus(sub), "the scan won")
			reason, _, _ := h.lastEvent(id)
			assert.Equal(t, "precheck_skipped", reason)
		}
	}
	t.Logf("result won %d of 4 races, the scan the others", resultWins)
	requireLedgerInvariants(t, h.pool)
}

// The other order, forced: the scan holds the bounty row when the result arrives. The test holds the submission row,
// so the scan locks the bounty and waits on the submission; the result then waits on the bounty. Releasing the test's
// lock lets the scan apply B9b; the result runs after it, finds the submission decided and writes nothing.
func TestFR_BT_5_PrecheckTimeoutScanHoldsRowFirst_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id, sub := h.submitted(100)
	h.clk.Advance(61 * time.Minute)
	before := h.pcSnap(id, poster, taker)
	ctx := context.Background()

	hold, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	_, err = hold.Exec(ctx, `SELECT 1 FROM bounty_submissions WHERE id=$1 FOR UPDATE`, sub)
	require.NoError(t, err)

	waiting := func() int64 {
		return h.count(`SELECT count(*) FROM pg_locks WHERE NOT granted AND pid <> pg_backend_pid()`)
	}
	base := waiting()
	scanDone := make(chan error, 1)
	go func() { _, err := h.workerSvc().ExpirePrechecks(ctx, h.pool, 50); scanDone <- err }()
	require.Eventually(t, func() bool { return waiting() >= base+1 }, 10*time.Second, 10*time.Millisecond,
		"the scan waits on the submission")
	resultDone := make(chan PrecheckApplied, 1)
	resultErr := make(chan error, 1)
	go func() {
		got, err := h.applyResult(precheckResult(id, sub, 1, true))
		resultDone <- got
		resultErr <- err
	}()
	require.Eventually(t, func() bool { return waiting() >= base+2 }, 10*time.Second, 10*time.Millisecond,
		"the result waits on the bounty")
	require.NoError(t, hold.Rollback(ctx))

	require.NoError(t, <-scanDone)
	require.NoError(t, <-resultErr)
	assert.Equal(t, "", (<-resultDone).Rule, "the result came second and is ignored")
	after := h.pcSnap(id, poster, taker)
	assert.Equal(t, string(StatusPendingAcceptance), after.status)
	assert.Equal(t, before.version+1, after.version)
	assert.Equal(t, before.events+1, after.events)
	assert.Equal(t, precheckSkipped, h.precheckStatus(sub))
	requireLedgerInvariants(t, h.pool)
}

// Two workers scanning at once move each due bounty exactly once.
func TestFR_BT_5_PrecheckTimeoutTwoWorkers_Integration(t *testing.T) {
	h := buildHarnessPool(t, false, 2)
	var bountyIDs []string
	for n := 0; n < 5; n++ {
		_, _, id, _ := h.submitted(10)
		bountyIDs = append(bountyIDs, id)
	}
	h.clk.Advance(61 * time.Minute)

	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = h.workerSvc().ExpirePrechecks(context.Background(), h.pool, 2)
		}(i)
	}
	wg.Wait()
	for i := range errs {
		require.NoError(t, errs[i])
	}
	// a scan skips a row another scan holds (SKIP LOCKED); a final run picks up any row every scan skipped
	h.precheckScan()
	for _, id := range bountyIDs {
		assert.Equal(t, string(StatusPendingAcceptance), h.count2status(id))
		assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND reason='precheck_skipped'`, id),
			"moved exactly once")
	}
	requireLedgerInvariants(t, h.pool)
}
