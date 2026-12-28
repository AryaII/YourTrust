//go:build integration

package bounty

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// FR-BT-5, Go half: the results of the AI pre-check drive B7, B8, B9 and B9b (docs/state-machines.md §1). The
// ai-result-handler (cmd/worker) parses the event and calls these functions; here they are called directly.

// submitted brings a new mode=human bounty to ai_precheck through the API and returns its submission id.
func (h *harness) submitted(reward int64) (poster, taker, id, sub string) {
	h.t.Helper()
	poster, taker, id = h.inProgress(reward)
	return poster, taker, id, h.resubmit(taker, id)
}

// resubmit submits again (after a return) and returns the new submission's id.
func (h *harness) resubmit(taker, id string) string {
	h.t.Helper()
	w := h.submit(taker, newKey(), id, validSubmission())
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	var sub string
	require.NoError(h.t, h.pool.QueryRow(context.Background(),
		`SELECT id FROM bounty_submissions WHERE bounty_id=$1 AND taker_id=$2 ORDER BY seq DESC LIMIT 1`, id, taker).Scan(&sub))
	return sub
}

// taskOf is the submission's recorded pre-check task (precheck_task_id), "" when none.
func (h *harness) taskOf(sub string) string {
	h.t.Helper()
	var task *string
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT precheck_task_id FROM bounty_submissions WHERE id=$1`, sub).Scan(&task))
	if task == nil {
		return ""
	}
	return *task
}

// failRounds fails the pre-check of taker's current submission sub round after round: B7 twice (with a resubmit after
// each), then B8. It returns the taker's three submissions in order.
func (h *harness) failRounds(id, taker, sub string) []string {
	h.t.Helper()
	subs := []string{sub}
	for round := 1; round <= 3; round++ {
		got, err := h.applyResult(precheckResult(id, subs[round-1], round, false))
		require.NoError(h.t, err)
		if round < 3 {
			require.Equal(h.t, "B7", got.Rule, "round %d", round)
			h.clk.Advance(time.Minute)
			subs = append(subs, h.resubmit(taker, id))
			continue
		}
		require.Equal(h.t, "B8", got.Rule)
	}
	return subs
}

func (h *harness) seqOf(sub string) int {
	h.t.Helper()
	return int(h.count(`SELECT seq FROM bounty_submissions WHERE id=$1`, sub))
}

func precheckResult(id, sub string, round int, pass bool) PrecheckResult {
	reasons := []string{}
	if !pass {
		reasons = []string{"证据未说明发布时间"}
	}
	return PrecheckResult{TaskID: ids.NewULID(), BountyID: id, SubmissionID: sub, Round: round, Pass: pass,
		Reasons: reasons, Model: "fake-precheck", TokensIn: 120, TokensOut: 30, LatencyMs: 15}
}

// applyResult runs ApplyPrecheckResult in its own transaction, reading the timing first as the worker does.
func (h *harness) applyResult(r PrecheckResult) (PrecheckApplied, error) {
	ctx := context.Background()
	tm, err := h.svc.TimingConfig(ctx)
	if err != nil {
		return PrecheckApplied{}, err
	}
	var out PrecheckApplied
	err = db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		var err error
		out, err = h.svc.ApplyPrecheckResult(ctx, tx, tm, r, h.clk.Now())
		return err
	})
	return out, err
}

func (h *harness) skipPrecheck(f PrecheckFailure) (PrecheckApplied, error) {
	ctx := context.Background()
	tm, err := h.svc.TimingConfig(ctx)
	if err != nil {
		return PrecheckApplied{}, err
	}
	var out PrecheckApplied
	err = db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		var err error
		out, err = h.svc.SkipPrecheck(ctx, tx, tm, f, h.clk.Now())
		return err
	})
	return out, err
}

func (h *harness) recordTask(sub, task string) bool {
	h.t.Helper()
	var ok bool
	require.NoError(h.t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		var err error
		ok, err = RecordPrecheckTask(context.Background(), tx, sub, task, h.clk.Now())
		return err
	}))
	return ok
}

func (h *harness) precheckStatus(sub string) string {
	h.t.Helper()
	var s string
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT precheck_status FROM bounty_submissions WHERE id=$1`, sub).Scan(&s))
	return s
}

func (h *harness) storedResult(sub string) map[string]any {
	h.t.Helper()
	var raw []byte
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT ai_precheck_result FROM bounty_submissions WHERE id=$1`, sub).Scan(&raw))
	m := map[string]any{}
	if raw != nil {
		require.NoError(h.t, json.Unmarshal(raw, &m))
	}
	return m
}

// lastEvent returns reason, actor_type and actor_id of the newest bounty_events row.
func (h *harness) lastEvent(id string) (reason, actor string, actorID *string) {
	h.t.Helper()
	require.NoError(h.t, h.pool.QueryRow(context.Background(),
		`SELECT reason, actor_type, actor_id FROM bounty_events WHERE bounty_id=$1 ORDER BY created_at DESC, id DESC LIMIT 1`, id).
		Scan(&reason, &actor, &actorID))
	return reason, actor, actorID
}

// precheckSnap is everything a pre-check result may write.
type precheckSnap struct {
	snapshot
	preCheckCount, submissionCount int64
	statuses                       string
	takerAvailable                 int64
}

func (h *harness) pcSnap(id, poster, taker string) precheckSnap {
	h.t.Helper()
	var statuses string
	require.NoError(h.t, h.pool.QueryRow(context.Background(),
		`SELECT coalesce(string_agg(precheck_status || ':' || coalesce(ai_precheck_result::text, ''), ',' ORDER BY seq), '')
		 FROM bounty_submissions WHERE bounty_id=$1`, id).Scan(&statuses))
	return precheckSnap{
		snapshot:        h.snap(id, poster),
		preCheckCount:   h.count(`SELECT pre_check_count FROM bounties WHERE id=$1`, id),
		submissionCount: h.count(`SELECT submission_count FROM bounties WHERE id=$1`, id),
		statuses:        statuses,
		takerAvailable:  h.balance(taker, ledger.KindAvailable),
	}
}

// B9: a passed pre-check moves the bounty to pending_acceptance with the 48 h acceptance timer, stores the result on
// the submission, writes the system event and the outbox row, and moves no points.
func TestFR_BT_5_PrecheckPassed_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id, sub := h.submitted(100)
	before := h.pcSnap(id, poster, taker)
	h.clk.Advance(3 * time.Minute)

	r := precheckResult(id, sub, 1, true)
	got, err := h.applyResult(r)
	require.NoError(t, err)
	require.Equal(t, PrecheckApplied{Rule: "B9", BountyID: id}, got)

	after := h.pcSnap(id, poster, taker)
	assert.Equal(t, string(StatusPendingAcceptance), after.status)
	assert.Equal(t, before.version+1, after.version)
	assert.Equal(t, before.events+1, after.events)
	assert.Equal(t, before.outbox+1, after.outbox, "bounty.status_changed")
	assert.Equal(t, before.available, after.available)
	assert.Equal(t, before.frozen, after.frozen, "reward and hold stay frozen")
	assert.Equal(t, before.txns, after.txns, "no posting")
	assert.Equal(t, before.preCheckCount, after.preCheckCount)
	require.NotNil(t, h.dueOf(id))
	assert.True(t, h.dueOf(id).Equal(h.clk.Now().Add(48*time.Hour)), "due_at = now + 48 h")
	assert.Equal(t, int64(0), h.count(`SELECT count(*) FROM bounties WHERE id=$1 AND ai_precheck_skipped`, id))

	reason, actor, actorID := h.lastEvent(id)
	assert.Equal(t, "precheck_passed", reason)
	assert.Equal(t, string(ActorSystem), actor)
	assert.Nil(t, actorID)
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id=$1 AND event_type=$2
		AND payload->'payload'->>'reason'='precheck_passed' AND payload->'payload'->>'to_status'='pending_acceptance'`, id, EventStatusChanged))

	assert.Equal(t, precheckPass, h.precheckStatus(sub))
	stored := h.storedResult(sub)
	assert.Equal(t, r.TaskID, stored["task_id"])
	assert.Equal(t, "pass", stored["result"])
	assert.Equal(t, []any{}, stored["reasons"])
	assert.Equal(t, "fake-precheck", stored["model"])

	// the poster can now accept (FR-BT-6)
	require.Equal(t, http.StatusOK, h.accept(poster, newKey(), id).Code)
	requireLedgerInvariants(t, h.pool)
}

// B7 twice, then B8 on the third failure (E61): returned twice with the reasons stored, then reopened: open, no taker,
// the old taker excluded, the deadline unchanged, the three submissions kept, nothing refunded.
func TestFR_BT_5_E61_ThirdFailureReopens_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id, sub := h.submitted(100)
	deadline := h.deadlineOf(id)
	subs := []string{sub}

	for round := 1; round <= 2; round++ {
		got, err := h.applyResult(precheckResult(id, subs[round-1], round, false))
		require.NoError(t, err)
		require.Equal(t, "B7", got.Rule, "round %d", round)
		assert.Zero(t, got.NextVerifyAttempt, "a human bounty asks no verifier (CI-D-016 (1))")
		assert.Equal(t, string(StatusInProgress), h.snap(id, poster).status)
		assert.Equal(t, int64(round), h.count(`SELECT pre_check_count FROM bounties WHERE id=$1`, id))
		assert.Equal(t, taker, *h.takerOf(id), "B7 keeps the taker")
		assert.Equal(t, precheckFail, h.precheckStatus(subs[round-1]))
		assert.Equal(t, []any{"证据未说明发布时间"}, h.storedResult(subs[round-1])["reasons"])
		reason, actor, _ := h.lastEvent(id)
		assert.Equal(t, "precheck_failed", reason)
		assert.Equal(t, string(ActorSystem), actor)

		// B7 says the taker sees the reasons and may submit again: getBounty shows both
		d := h.detailAs(taker, id)
		require.Len(t, d.Submissions, round)
		assert.Equal(t, []string{"证据未说明发布时间"}, d.Submissions[round-1].PrecheckReasons)
		assert.Contains(t, d.AllowedActions, oapi.BountyDetailAllowedActionsSubmit)

		subs = append(subs, h.resubmit(taker, id))
		require.Equal(t, round+1, h.seqOf(subs[round]))
	}

	before := h.pcSnap(id, poster, taker)
	got, err := h.applyResult(precheckResult(id, subs[2], 3, false))
	require.NoError(t, err)
	require.Equal(t, PrecheckApplied{Rule: "B8", BountyID: id}, got)

	after := h.pcSnap(id, poster, taker)
	assert.Equal(t, string(StatusOpen), after.status)
	assert.Nil(t, h.takerOf(id), "taker cleared")
	var excluded []string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT excluded_taker_ids FROM bounties WHERE id=$1`, id).Scan(&excluded))
	assert.Equal(t, []string{taker}, excluded)
	assert.True(t, h.deadlineOf(id).Equal(deadline), "deadline unchanged")
	assert.Equal(t, int64(0), after.preCheckCount, "B8 resets the counters for the next taker (CI-A-013 (2))")
	assert.Equal(t, int64(0), after.submissionCount)
	assert.Equal(t, int64(3), h.count(`SELECT count(*) FROM bounty_submissions WHERE bounty_id=$1 AND precheck_status='fail'`, id),
		"all three submissions kept")
	assert.Equal(t, before.available, after.available)
	assert.Equal(t, before.frozen, after.frozen)
	assert.Equal(t, before.txns, after.txns, "no posting: the reward stays frozen (E4)")
	assert.Equal(t, string(HoldHeld), after.holdState)
	reason, actor, _ := h.lastEvent(id)
	assert.Equal(t, "reopened", reason)
	assert.Equal(t, string(ActorSystem), actor)
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id=$1 AND event_type=$2
		AND payload->'payload'->>'reason'='reopened' AND payload->'payload'->>'taker_id'=$3`, id, EventStatusChanged, taker),
		"B8's event names the taker it removes (CI-B-028 (3))")
	parties, err := PartiesOf(context.Background(), h.pool, id)
	require.NoError(t, err)
	assert.Equal(t, Parties{BountyID: id, PosterID: poster, TakerID: "", ClaimID: parties.ClaimID}, parties,
		"PartiesOf: no taker after the reopen")
	assert.Equal(t, int64(0), h.count(`SELECT count(*) FROM bounties WHERE taker_id=$1
		AND status IN ('in_progress','ai_precheck','pending_acceptance','rejected','arbitrating')`, taker),
		"the bounty no longer counts toward the old taker's unfinished limit (E51)")

	// getBounty after the reopen: the old taker is a stranger now (no submissions, no take button); the poster still
	// sees all three
	old := h.detailAs(taker, id)
	assert.Equal(t, oapi.BountyDetailMyRoleOther, old.MyRole)
	assert.Empty(t, old.Submissions)
	assert.NotContains(t, old.AllowedActions, oapi.BountyDetailAllowedActionsTake)
	assert.Len(t, h.detailAs(poster, id).Submissions, 3)

	// the old taker may not take it again (TAKER_EXCLUDED, CI-A-001)
	w := h.take(taker, newKey(), id)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Equal(t, string(oapi.TAKEREXCLUDED), errCode(t, w))
	requireLedgerInvariants(t, h.pool)
}

// E4: after the reopen the reward and the compensation hold stay frozen and the bounty can be taken by someone new;
// it ends like any open bounty (here B3 at the deadline: reward and hold back, the fee kept).
func TestFR_BT_5_E4_ReopenedBountyStaysFunded_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id, sub := h.submitted(100)
	// 100 reward + 20 hold frozen; the fee is gone
	require.Equal(t, int64(120), h.balance(poster, ledger.KindFrozen))
	available := h.balance(poster, ledger.KindAvailable)
	for round := 1; round <= 3; round++ {
		got, err := h.applyResult(precheckResult(id, sub, round, false))
		require.NoError(t, err)
		if round < 3 {
			require.Equal(t, "B7", got.Rule)
			sub = h.resubmit(taker, id)
			continue
		}
		require.Equal(t, "B8", got.Rule)
	}
	assert.Equal(t, int64(120), h.balance(poster, ledger.KindFrozen), "reward and hold still frozen")
	assert.Equal(t, available, h.balance(poster, ledger.KindAvailable), "nothing refunded")

	other := h.user()
	h.setRep(other, "health", 100)
	w := h.take(other, newKey(), id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, other, *h.takerOf(id))

	// the deadline passes with the new taker (B6, as the deadline scan applies it): reward and hold back, fee kept
	require.NoError(t, h.applyIn(h.svc, id, TrigDeadlinePassed, nil))
	assert.Equal(t, string(StatusRefunded), h.snap(id, poster).status)
	assert.Zero(t, h.balance(poster, ledger.KindFrozen))
	assert.Equal(t, available+120, h.balance(poster, ledger.KindAvailable))
	requireLedgerInvariants(t, h.pool)
}

// E54: ai.task_failed of the recorded pre-check task skips the pre-check (B9b): pending_acceptance, flagged
// ai_precheck_skipped, 48 h timer; the error code is stored, nothing moves. Every error code and both values of
// retryable do the same.
func TestFR_BT_5_E54_TaskFailedSkipsPrecheck_Integration(t *testing.T) {
	for _, c := range []PrecheckFailure{
		{ErrorCode: "MODEL_UNAVAILABLE", Retryable: true},
		{ErrorCode: "INVALID_OUTPUT", Retryable: false},
	} {
		h := newHarness(t)
		poster, taker, id, sub := h.submitted(100)
		c.TaskID = ids.NewULID()
		require.True(t, h.recordTask(sub, c.TaskID))
		before := h.pcSnap(id, poster, taker)

		got, err := h.skipPrecheck(c)
		require.NoError(t, err)
		require.Equal(t, PrecheckApplied{Rule: "B9b", BountyID: id}, got)
		after := h.pcSnap(id, poster, taker)
		assert.Equal(t, string(StatusPendingAcceptance), after.status)
		assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounties WHERE id=$1 AND ai_precheck_skipped`, id))
		assert.True(t, h.dueOf(id).Equal(h.clk.Now().Add(48*time.Hour)))
		assert.Equal(t, before.frozen, after.frozen)
		assert.Equal(t, before.txns, after.txns)
		assert.Equal(t, before.events+1, after.events)
		reason, actor, _ := h.lastEvent(id)
		assert.Equal(t, "precheck_skipped", reason)
		assert.Equal(t, string(ActorSystem), actor)
		assert.Equal(t, precheckSkipped, h.precheckStatus(sub))
		stored := h.storedResult(sub)
		assert.Equal(t, c.TaskID, stored["task_id"])
		assert.Equal(t, c.ErrorCode, stored["error_code"])
		assert.Equal(t, c.Retryable, stored["retryable"])

		// a late result of the same task (a DLQ replay that succeeded) is ignored
		late := precheckResult(id, sub, 1, false)
		late.TaskID = c.TaskID
		snap := h.pcSnap(id, poster, taker)
		got, err = h.applyResult(late)
		require.NoError(t, err)
		assert.Equal(t, "", got.Rule)
		assert.Equal(t, snap, h.pcSnap(id, poster, taker))
		requireLedgerInvariants(t, h.pool)
	}
}

// A task_failed for a task no submission recorded cannot be applied: ErrPrecheckTaskUnknown, nothing written.
func TestFR_BT_5_E54_UnknownTask_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id, _ := h.submitted(10)
	before := h.pcSnap(id, poster, taker)
	_, err := h.skipPrecheck(PrecheckFailure{TaskID: ids.NewULID(), ErrorCode: "MODEL_UNAVAILABLE", Retryable: true})
	require.ErrorIs(t, err, ErrPrecheckTaskUnknown)
	assert.Equal(t, before, h.pcSnap(id, poster, taker))
}

// RecordPrecheckTask writes once: a second task for the same submission, or a task after the outcome, is not
// recorded.
func TestFR_BT_5_RecordPrecheckTask_Integration(t *testing.T) {
	h := newHarness(t)
	_, _, id, sub := h.submitted(10)
	first, second := ids.NewULID(), ids.NewULID()
	require.True(t, h.recordTask(sub, first))
	require.False(t, h.recordTask(sub, first), "redelivered dispatch")
	require.False(t, h.recordTask(sub, second))
	assert.Equal(t, first, h.taskOf(sub), "precheck_task_id (migration 0007)")
	assert.Empty(t, h.storedResult(sub), "ai_precheck_result stays empty until the outcome")

	// one task belongs to one submission (uq_bounty_submissions_precheck_task)
	_, _, _, otherSub := h.submitted(10)
	err := db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		_, err := RecordPrecheckTask(context.Background(), tx, otherSub, first, h.clk.Now())
		return err
	})
	require.Error(t, err)
	assert.Equal(t, "", h.taskOf(otherSub))

	// a result from another task than the recorded one is ignored; the recorded one applies
	other := precheckResult(id, sub, 1, true)
	other.TaskID = second
	got, err := h.applyResult(other)
	require.NoError(t, err)
	assert.Equal(t, "", got.Rule)
	assert.Equal(t, precheckPending, h.precheckStatus(sub))
	mine := precheckResult(id, sub, 1, true)
	mine.TaskID = first
	got, err = h.applyResult(mine)
	require.NoError(t, err)
	assert.Equal(t, "B9", got.Rule)
	require.False(t, h.recordTask(sub, ids.NewULID()), "after the outcome")
}

// Replays and stale results change nothing (CI-D-001 (5)): the same result twice, an old round's result after the
// next submission, a result after the bounty left ai_precheck by another way (B17 forced refund).
func TestFR_BT_5_DuplicateAndStaleResults_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id, sub1 := h.submitted(100)

	r1 := precheckResult(id, sub1, 1, false)
	got, err := h.applyResult(r1)
	require.NoError(t, err)
	require.Equal(t, "B7", got.Rule)
	before := h.pcSnap(id, poster, taker)
	got, err = h.applyResult(r1) // duplicate
	require.NoError(t, err)
	assert.Equal(t, PrecheckApplied{BountyID: id}, got)
	assert.Equal(t, before, h.pcSnap(id, poster, taker))

	sub2 := h.resubmit(taker, id)
	before = h.pcSnap(id, poster, taker)
	pass1 := precheckResult(id, sub1, 1, true) // round 1 again, now with "pass": stale
	got, err = h.applyResult(pass1)
	require.NoError(t, err)
	assert.Equal(t, "", got.Rule)
	assert.Equal(t, before, h.pcSnap(id, poster, taker))
	assert.Equal(t, precheckFail, h.precheckStatus(sub1))

	// the bounty leaves ai_precheck another way while round 2 waits (here a forced refund, B17): a late result for
	// round 2 is ignored
	require.NoError(t, h.applyIn(h.svc, id, TrigForceRefund, nil))
	require.Equal(t, string(StatusRefunded), h.snap(id, poster).status)
	before = h.pcSnap(id, poster, taker)
	got, err = h.applyResult(precheckResult(id, sub2, 2, true))
	require.NoError(t, err)
	assert.Equal(t, "", got.Rule)
	assert.Equal(t, before, h.pcSnap(id, poster, taker))
	assert.Equal(t, precheckPending, h.precheckStatus(sub2))
	requireLedgerInvariants(t, h.pool)
}

// A result whose ids do not fit together can never apply: ErrPrecheckMismatch, nothing written.
func TestFR_BT_5_ResultMismatch_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id, sub := h.submitted(10)
	_, _, otherID, otherSub := h.submitted(10)
	before := h.pcSnap(id, poster, taker)
	for name, r := range map[string]PrecheckResult{
		"unknown bounty":           precheckResult(ids.NewULID(), sub, 1, true),
		"unknown submission":       precheckResult(id, ids.NewULID(), 1, true),
		"submission of another":    precheckResult(id, otherSub, 1, true),
		"round is not the seq":     precheckResult(id, sub, 2, true),
		"bounty of the submission": precheckResult(otherID, sub, 1, true),
	} {
		_, err := h.applyResult(r)
		require.ErrorIs(t, err, ErrPrecheckMismatch, name)
	}
	assert.Equal(t, before, h.pcSnap(id, poster, taker))
}

// 12 results for one submission at once (duplicates and contradicting ones, as a replay storm would deliver) on a
// pool of 2 connections: every call returns, exactly one applies, the bounty moves once (AGENTS.md §8: no second pool
// connection inside the transaction).
func TestFR_BT_5_ConcurrentResults_Integration(t *testing.T) {
	h := buildHarnessPool(t, false, 2)
	poster, taker, id, sub := h.submitted(100)
	before := h.pcSnap(id, poster, taker)

	var wg sync.WaitGroup
	start := make(chan struct{})
	rules := make([]string, 12)
	errs := make([]error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			got, err := h.applyResult(precheckResult(id, sub, 1, i%2 == 0))
			rules[i], errs[i] = got.Rule, err
		}(i)
	}
	t0 := time.Now()
	close(start)
	wg.Wait()
	t.Logf("12 concurrent results on a 2-connection pool took %s", time.Since(t0).Round(10*time.Millisecond))

	applied := 0
	for i := range rules {
		require.NoError(t, errs[i])
		if rules[i] != "" {
			applied++
		}
	}
	require.Equal(t, 1, applied)
	after := h.pcSnap(id, poster, taker)
	assert.Equal(t, before.version+1, after.version)
	assert.Equal(t, before.events+1, after.events)
	assert.Contains(t, []string{string(StatusPendingAcceptance), string(StatusInProgress)}, after.status)
	requireLedgerInvariants(t, h.pool)
}

// getPrecheckInput (api/internal.openapi.yaml): 200 with the submission as the taker wrote it, the bounty's acceptance
// criteria as requirements, items in order with material_count, in any state; 404 for an unknown or malformed id.
// The answer passes the contract schema with exactly its fields.
func TestFR_BT_5_PrecheckInput_Integration(t *testing.T) {
	h := newHarness(t)
	_, taker, id, sub := h.submitted(10)
	e := gin.New()
	RegisterInternal(e.Group("/internal/ai"), InternalDeps{Pool: h.pool})
	get := func(sid string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/internal/ai/precheck-input/"+sid, nil))
		return w
	}

	var criteria string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT acceptance_criteria FROM bounties WHERE id=$1`, id).Scan(&criteria))
	want, err := json.Marshal(map[string]any{
		"bounty_id": id, "submission_id": sub, "seq": 1, "requirements": criteria, "note": "两条证据互相印证",
		"items": []any{
			map[string]any{"stance": "refute", "body": "原始报道写的是 2019 年", "source_url": "https://example.com/news/1", "material_count": 0},
			map[string]any{"stance": "support", "body": "官方公告截图", "source_url": nil, "material_count": 1},
		},
	})
	require.NoError(t, err)

	w := get(sub)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.JSONEq(t, string(want), w.Body.String())
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	requirePrecheckInputBody(t, w.Body.Bytes())

	// still served after the outcome (a late or repeated task), and for a later round with its own seq
	_, err = h.applyResult(precheckResult(id, sub, 1, false))
	require.NoError(t, err)
	sub2 := h.resubmit(taker, id)
	require.Equal(t, http.StatusOK, get(sub).Code)
	w = get(sub2)
	require.Equal(t, http.StatusOK, w.Code)
	requirePrecheckInputBody(t, w.Body.Bytes())
	assert.Contains(t, w.Body.String(), `"seq":2`)

	for _, bad := range []string{ids.NewULID(), "not-a-ulid", id} {
		w := get(bad)
		require.Equal(t, http.StatusNotFound, w.Code, bad)
		require.JSONEq(t, `{"code":"NOT_FOUND","message":"unknown submission_id"}`, w.Body.String())
	}
}
