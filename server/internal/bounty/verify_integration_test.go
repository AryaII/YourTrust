//go:build integration

package bounty

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// FR-BT-11, the bounty module's half: UTrust AI as the taker of a mode=ai bounty (docs/state-machines.md §1 "AI
// bounties", B3b, B8b). The ai-task-dispatcher records each verify task on the bounty (RecordVerifyTask, CI-A-028);
// the ai-result-handler of cmd/worker parses ai.verify_completed and ai.task_failed and calls ApplyVerifyResult and
// FailVerifyTask. Here they are called directly, each in its own transaction.

const okProcess = `{"steps":6,"searches":3,"sources_read":4,"sources_used":2,
	"sources_dropped":[{"url":"https://a.example/x","reason":"not_grounded"},{"url":"https://b.example/y","reason":"unreachable"}],
	"stopped_by":"finished","duration_ms":41000}`

// publishedAIAPI publishes a mode=ai bounty through the API (B1 without hold) and returns its id.
func (h *harness) publishedAIAPI(poster string, reward int64) string {
	h.t.Helper()
	body := h.req(h.newClaim(false), reward)
	body["mode"] = "ai"
	w := h.publish(poster, body)
	require.Equal(h.t, http.StatusCreated, w.Code, w.Body.String())
	return decode[oapi.BountyDetail](h.t, w).Bounty.Id
}

// recordVerifyTask calls RecordVerifyTask in its own transaction.
func (h *harness) recordVerifyTask(bountyID, task string) bool {
	h.t.Helper()
	var ok bool
	require.NoError(h.t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		var err error
		ok, err = RecordVerifyTask(context.Background(), tx, bountyID, task)
		return err
	}))
	return ok
}

// dispatch records a new verify task on bountyID, as the dispatcher does with ai.verify_requested, and returns it.
func (h *harness) dispatch(bountyID string) string {
	h.t.Helper()
	task := ids.NewULID()
	require.True(h.t, h.recordVerifyTask(bountyID, task), "the task is recorded on %s", bountyID)
	return task
}

// verifyOK dispatches a new task on bountyID and returns an ok result of it.
func (h *harness) verifyOK(bountyID, ai string) VerifyResult {
	h.t.Helper()
	r := verifyResult(bountyID, ai)
	r.TaskID = h.dispatch(bountyID)
	return r
}

// verifyResult is an ok result with two valid items, of a task that was never recorded.
func verifyResult(bountyID, ai string) VerifyResult {
	return VerifyResult{TaskID: ids.NewULID(), BountyID: bountyID, AIUserID: ai, Process: json.RawMessage(okProcess),
		Evidence: []VerifyEvidence{
			{Stance: "refute", Body: "市交通委 12 月 3 日公告：票价不变。", SourceURL: "https://jtw.example.gov.cn/notice/1203"},
			{Stance: "refute", Body: "地铁集团官方账号同日辟谣。", SourceURL: "https://metro.example.com/news/88"},
		}}
}

func (h *harness) applyVerify(r VerifyResult) (VerifyApplied, error) {
	ctx := context.Background()
	cfg, err := h.svc.VerifyConfig(ctx)
	if err != nil {
		return VerifyApplied{}, err
	}
	var out VerifyApplied
	err = db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		var err error
		out, err = h.svc.ApplyVerifyResult(ctx, tx, cfg, r, h.clk.Now())
		return err
	})
	return out, err
}

func (h *harness) failVerify(taskID string) (VerifyApplied, error) {
	ctx := context.Background()
	var out VerifyApplied
	err := db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		var err error
		out, err = h.svc.FailVerifyTask(ctx, tx, taskID, h.clk.Now())
		return err
	})
	return out, err
}

// writes counts every row a verify result can write for bounty id: events, submissions, outbox rows, ledger txns.
func (h *harness) writes(id string) [4]int64 {
	h.t.Helper()
	return [4]int64{
		h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1`, id),
		h.count(`SELECT count(*) FROM bounty_submissions WHERE bounty_id=$1`, id),
		h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id=$1`, id),
		h.count(`SELECT count(*) FROM ledger_txns WHERE biz_key LIKE $1`, "bounty:"+id+":%"),
	}
}

func (h *harness) statusOf(id string) string {
	h.t.Helper()
	var s string
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT status FROM bounties WHERE id=$1`, id).Scan(&s))
	return s
}

// verifyTaskOf is bounties.ai_verify_task_id of id, "" when NULL.
func (h *harness) verifyTaskOf(id string) string {
	h.t.Helper()
	var task *string
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT ai_verify_task_id FROM bounties WHERE id=$1`, id).Scan(&task))
	if task == nil {
		return ""
	}
	return *task
}

// ok result on an open AI bounty: B2 and B5 in one transaction as the AI user, process stored, no money moves, the
// task cleared and no task id in bounty_events.note; the poster sees the submission with ai_process on getBounty.
func TestFR_BT_11_VerifyOK_TakesAndSubmits_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 1000)
	id := h.publishedAIAPI(poster, 100)
	before := h.writes(id)

	r := h.verifyOK(id, ai)
	assert.Equal(t, r.TaskID, h.verifyTaskOf(id))
	got, err := h.applyVerify(r)
	require.NoError(t, err)
	assert.Equal(t, "B2+B5", got.Rule)
	assert.Empty(t, got.Ignored)
	require.NotEmpty(t, got.SubmissionID)

	assert.Equal(t, "ai_precheck", h.statusOf(id))
	assert.Empty(t, h.verifyTaskOf(id), "the applied task is cleared")
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounties WHERE id=$1 AND taker_id=$2 AND submission_count=1`, id, ai))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND from_status='open'
		AND to_status='in_progress' AND reason='taken' AND actor_type='user' AND actor_id=$2 AND note IS NULL`, id, ai))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND from_status='in_progress'
		AND to_status='ai_precheck' AND reason='submitted' AND actor_id=$2 AND note IS NULL`, id, ai))
	assert.Equal(t, int64(2), h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id=$1 AND event_type=$2`, id, EventStatusChanged))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id=$1 AND event_type=$2
		AND payload->'payload'->>'submission_id'=$3 AND (payload->'payload'->>'seq')::int=1`, id, EventSubmitted, got.SubmissionID))
	assert.Equal(t, before[3], h.writes(id)[3], "no money moves on B2 or B5")
	assert.Equal(t, int64(899), h.balance(poster, ledger.KindAvailable))
	assert.Equal(t, int64(100), h.balance(poster, ledger.KindFrozen))

	var stored map[string]any
	var raw []byte
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT ai_process FROM bounty_submissions WHERE id=$1`, got.SubmissionID).Scan(&raw))
	require.NoError(t, json.Unmarshal(raw, &stored))
	assert.Equal(t, float64(6), stored["steps"])
	assert.Equal(t, "finished", stored["stopped_by"])
	assert.Len(t, stored["sources_dropped"], 2)

	w := h.get(poster, id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	d := decode[oapi.BountyDetail](t, w)
	require.Len(t, d.Submissions, 1)
	s := d.Submissions[0]
	require.NotNil(t, s.AiProcess)
	assert.Equal(t, 6, s.AiProcess.Steps)
	assert.Equal(t, 3, s.AiProcess.Searches)
	assert.Equal(t, 4, s.AiProcess.SourcesRead)
	assert.Equal(t, 2, s.AiProcess.SourcesUsed)
	assert.Equal(t, 41000, s.AiProcess.DurationMs)
	assert.Equal(t, oapi.AiProcessStoppedByFinished, s.AiProcess.StoppedBy)
	require.Len(t, s.AiProcess.SourcesDropped, 2)
	assert.Equal(t, oapi.NotGrounded, s.AiProcess.SourcesDropped[0].Reason)
	assert.Equal(t, "https://a.example/x", s.AiProcess.SourcesDropped[0].Url)
	assert.Nil(t, s.AiProcess.SourcesDroppedTotal, "absent in the event, absent on the page (CI-C-018)")
	assert.NotContains(t, stored, "sources_dropped_total")
	require.Len(t, s.Evidence, 2)
	assert.Equal(t, oapi.Refute, s.Evidence[0].Stance)
	require.NotNil(t, s.Evidence[1].SourceUrl)
	assert.Equal(t, "https://metro.example.com/news/88", *s.Evidence[1].SourceUrl)
	assert.Equal(t, oapi.SubmissionPrecheckStatusPending, s.PrecheckStatus)
	requireLedgerInvariants(t, h.pool)
}

// CI-C-018: an optional sources_dropped_total of at least the length of the list is accepted, stored and returned by
// getBounty (the count before ai-service cut the list to 20).
func TestFR_BT_11_SourcesDroppedTotal_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 1000)
	for _, total := range []int{2, 37} {
		id := h.publishedAIAPI(poster, 100)
		r := h.verifyOK(id, ai)
		r.Process = json.RawMessage(strings.Replace(okProcess, `"stopped_by"`,
			`"sources_dropped_total":`+strconv.Itoa(total)+`,"stopped_by"`, 1))
		got, err := h.applyVerify(r)
		require.NoError(t, err)
		require.Equal(t, "B2+B5", got.Rule, "total %d", total)

		w := h.get(poster, id)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		d := decode[oapi.BountyDetail](t, w)
		require.Len(t, d.Submissions, 1)
		p := d.Submissions[0].AiProcess
		require.NotNil(t, p)
		require.NotNil(t, p.SourcesDroppedTotal)
		assert.Equal(t, total, *p.SourcesDroppedTotal)
		assert.Len(t, p.SourcesDropped, 2)
	}
}

// A human submission has ai_process null on getBounty.
func TestFR_BT_11_HumanSubmissionHasNoProcess_Integration(t *testing.T) {
	h := newHarness(t)
	poster, _, id, _ := h.submitted(100)
	d := decode[oapi.BountyDetail](t, h.get(poster, id))
	require.Len(t, d.Submissions, 1)
	assert.Nil(t, d.Submissions[0].AiProcess)
	assert.Contains(t, h.get(poster, id).Body.String(), `"ai_process":null`)
}

// RecordVerifyTask (CI-A-028 (1)): only on a mode=ai bounty in open or in_progress; each attempt overwrites the
// previous task; a malformed id or a task already recorded on another bounty is an error.
func TestFR_BT_11_RecordVerifyTask_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 1000)
	human := h.published(poster, 100)
	id := h.publishedAIAPI(poster, 100)
	other := h.publishedAIAPI(poster, 100)

	assert.False(t, h.recordVerifyTask(human, ids.NewULID()), "never on a mode=human bounty")
	assert.Empty(t, h.verifyTaskOf(human))
	assert.False(t, h.recordVerifyTask(ids.NewULID(), ids.NewULID()), "unknown bounty")

	first := h.dispatch(id)
	second := h.dispatch(id)
	assert.Equal(t, second, h.verifyTaskOf(id), "the new attempt overwrites the task")

	err := db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		_, err := RecordVerifyTask(context.Background(), tx, other, second)
		return err
	})
	assert.Error(t, err, "one task, one bounty (uq_bounties_ai_verify_task)")
	for _, c := range [][2]string{{"x", first}, {id, "x"}} {
		err := db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
			_, err := RecordVerifyTask(context.Background(), tx, c[0], c[1])
			return err
		})
		assert.Error(t, err, "malformed id %v", c)
	}
	assert.Equal(t, second, h.verifyTaskOf(id))

	// in ai_precheck the bounty does not wait for the verifier: nothing is recorded.
	_, err = h.applyVerify(VerifyResult{TaskID: second, BountyID: id, AIUserID: ai, Evidence: verifyResult(id, ai).Evidence})
	require.NoError(t, err)
	assert.Equal(t, "ai_precheck", h.statusOf(id))
	assert.False(t, h.recordVerifyTask(id, ids.NewULID()))
	assert.Empty(t, h.verifyTaskOf(id))
}

// Only the current task is applied (CI-A-028 (1)(6)): after a new attempt is recorded, the result and the failure of
// the previous task are ignored (not_current) and nothing is written; the current task's result applies.
func TestFR_BT_11_SupersededTaskIgnored_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 1000)
	id := h.publishedAIAPI(poster, 100)
	old := h.verifyOK(id, ai)
	current := h.verifyOK(id, ai)
	before := h.writes(id)

	got, err := h.applyVerify(old)
	require.NoError(t, err)
	assert.Equal(t, VerifyApplied{Ignored: VerifyNotCurrent}, got)
	got, err = h.failVerify(old.TaskID)
	require.NoError(t, err)
	assert.Equal(t, VerifyApplied{Ignored: VerifyNotCurrent}, got, "a failure of an older attempt never refunds")
	got, err = h.failVerify(ids.NewULID())
	require.NoError(t, err)
	assert.Equal(t, VerifyNotCurrent, got.Ignored, "a task never recorded (or a pre-check task)")
	assert.Equal(t, before, h.writes(id))
	assert.Equal(t, "open", h.statusOf(id))
	assert.Equal(t, current.TaskID, h.verifyTaskOf(id))

	got, err = h.applyVerify(current)
	require.NoError(t, err)
	assert.Equal(t, "B2+B5", got.Rule)
}

// Idempotent on the column: the same result again (a redelivery with another event_id) finds no bounty and changes
// nothing; neither does a failure of the same task.
func TestFR_BT_11_VerifyReplay_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 1000)
	id := h.publishedAIAPI(poster, 100)
	r := h.verifyOK(id, ai)
	_, err := h.applyVerify(r)
	require.NoError(t, err)
	after := h.writes(id)

	got, err := h.applyVerify(r)
	require.NoError(t, err)
	assert.Equal(t, VerifyApplied{Ignored: VerifyNotCurrent}, got)
	got, err = h.failVerify(r.TaskID)
	require.NoError(t, err)
	assert.Equal(t, VerifyNotCurrent, got.Ignored, "a failure of a task that already delivered never refunds")
	assert.Equal(t, after, h.writes(id))
	assert.Equal(t, "ai_precheck", h.statusOf(id))
}

// B3b from open: status=failed (or the verify task's ai.task_failed) refunds the reward; the fee is kept; nothing was
// held, so there is no P-RELEASE. Replaying the same failure, or a late ok result of the same task, changes nothing.
func TestFR_BT_11_B3b_FailedWhileOpen_Integration(t *testing.T) {
	h := newHarness(t)
	poster := h.user()
	h.fund(poster, 1000)
	id := h.publishedAIAPI(poster, 100)
	task := h.dispatch(id)

	got, err := h.failVerify(task)
	require.NoError(t, err)
	assert.Equal(t, VerifyApplied{Rule: "B3b", BountyID: id}, got)
	assert.Equal(t, "refunded", h.statusOf(id))
	assert.Empty(t, h.verifyTaskOf(id))
	assert.Equal(t, int64(999), h.balance(poster, ledger.KindAvailable), "reward back, fee kept")
	assert.Zero(t, h.balance(poster, ledger.KindFrozen))
	assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":refund"))
	assert.Zero(t, h.txnCount("bounty:"+id+":release"))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND from_status='open'
		AND to_status='refunded' AND reason='ai_failed' AND actor_type='system' AND actor_id IS NULL AND note IS NULL`, id))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id=$1 AND event_type=$2
		AND payload->'payload'->>'reason'='ai_failed' AND payload->'payload'->>'to_status'='refunded'`, id, EventStatusChanged))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounties WHERE id=$1 AND hold_state='none'`, id))

	after := h.writes(id)
	got, err = h.failVerify(task)
	require.NoError(t, err)
	assert.Equal(t, VerifyNotCurrent, got.Ignored)
	late := verifyResult(id, h.aiUser())
	late.TaskID = task
	got, err = h.applyVerify(late)
	require.NoError(t, err)
	assert.Equal(t, VerifyNotCurrent, got.Ignored, "a late ok result never revives a refunded bounty")
	assert.False(t, h.recordVerifyTask(id, ids.NewULID()), "no new attempt on a refunded bounty")
	assert.Equal(t, after, h.writes(id))
	assert.Equal(t, int64(999), h.balance(poster, ledger.KindAvailable))
	requireLedgerInvariants(t, h.pool)
}

// The pre-check returns the AI's submission (B7): the bounty stays in_progress with the AI as taker, so the
// dispatcher can request the next attempt. A redelivery of the first result before that is ignored (it would submit
// the same evidence again); the next attempt's ok result is B5 alone (seq 2); a failure of the following attempt is
// B3b from in_progress.
func TestFR_BT_11_NextAttemptAndB3bFromInProgress_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 1000)
	id := h.publishedAIAPI(poster, 100)
	r1 := h.verifyOK(id, ai)
	first, err := h.applyVerify(r1)
	require.NoError(t, err)

	pr, err := h.applyResult(precheckResult(id, first.SubmissionID, 1, false))
	require.NoError(t, err)
	assert.Equal(t, "B7", pr.Rule)
	assert.Equal(t, 2, pr.NextVerifyAttempt, "CI-D-016 (1)")
	assert.Equal(t, "in_progress", h.statusOf(id))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounties WHERE id=$1 AND taker_id=$2 AND pre_check_count=1`, id, ai))

	before := h.writes(id)
	got, err := h.applyVerify(r1)
	require.NoError(t, err)
	assert.Equal(t, VerifyNotCurrent, got.Ignored, "the first result redelivered after B7 does not submit again")
	assert.Equal(t, before, h.writes(id))

	second, err := h.applyVerify(h.verifyOK(id, ai))
	require.NoError(t, err)
	assert.Equal(t, "B5", second.Rule)
	assert.Equal(t, 2, h.seqOf(second.SubmissionID))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND reason='taken'`, id), "one take")

	pr, err = h.applyResult(precheckResult(id, second.SubmissionID, 2, false))
	require.NoError(t, err)
	assert.Equal(t, "B7", pr.Rule)
	assert.Equal(t, 3, pr.NextVerifyAttempt)
	got, err = h.failVerify(h.dispatch(id))
	require.NoError(t, err)
	assert.Equal(t, "B3b", got.Rule)
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND from_status='in_progress'
		AND to_status='refunded' AND reason='ai_failed'`, id))
	assert.Equal(t, int64(999), h.balance(poster, ledger.KindAvailable))
	assert.Zero(t, h.balance(poster, ledger.KindFrozen))
	requireLedgerInvariants(t, h.pool)
}

// B8b: the third return of the AI's submission refunds the bounty (reason ai_failed) instead of reopening it (B8):
// nobody else could take it. The AI is not excluded and no counter is reset.
func TestFR_BT_11_B8b_ThirdReturnRefunds_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 1000)
	id := h.publishedAIAPI(poster, 100)
	var last PrecheckApplied
	for round := 1; round <= 3; round++ {
		v, err := h.applyVerify(h.verifyOK(id, ai))
		require.NoError(t, err)
		require.NotEmpty(t, v.Rule, "round %d", round)
		last, err = h.applyResult(precheckResult(id, v.SubmissionID, round, false))
		require.NoError(t, err)
	}
	assert.Equal(t, "B8b", last.Rule)
	assert.Zero(t, last.NextVerifyAttempt, "no attempt after the third return")
	assert.Equal(t, "refunded", h.statusOf(id))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND from_status='ai_precheck'
		AND to_status='refunded' AND reason='ai_failed' AND actor_type='system'`, id))
	assert.Zero(t, h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND reason='reopened'`, id))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounties WHERE id=$1 AND cardinality(excluded_taker_ids)=0
		AND taker_id=$2 AND hold_state='none'`, id, ai))
	assert.Equal(t, int64(3), h.count(`SELECT count(*) FROM bounty_submissions WHERE bounty_id=$1 AND precheck_status='fail'`, id))
	assert.Equal(t, int64(999), h.balance(poster, ledger.KindAvailable))
	assert.Zero(t, h.balance(poster, ledger.KindFrozen))
	assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":refund"))
	requireLedgerInvariants(t, h.pool)
}

// Illegal transitions: B3b and B8b are mode=ai only, B8 never applies to an AI bounty; nothing is written.
func TestFR_BT_11_AIFailedOnlyForAIBounties_Integration(t *testing.T) {
	h := newHarness(t)
	poster := h.user()
	h.fund(poster, 1000)
	human := h.published(poster, 100)
	ai := h.publishedAIAPI(poster, 100)
	ctx := context.Background()
	for _, c := range []struct {
		id   string
		trig Trigger
	}{{human, TrigAIFailed}} {
		before := h.writes(c.id)
		err := db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
			b, err := lockForTransition(ctx, tx, c.id)
			require.NoError(t, err)
			_, err = h.svc.Apply(ctx, tx, b, c.trig, nil, h.clk.Now())
			return err
		})
		assert.ErrorIs(t, err, yterr.ErrIllegalState, "%s on %s", c.trig, c.id)
		assert.Equal(t, before, h.writes(c.id))
	}
	// B8 on an AI bounty in ai_precheck with two returns is refused (B8b replaces it).
	aiUser := h.aiUser()
	for round := 1; round <= 3; round++ {
		v, err := h.applyVerify(h.verifyOK(ai, aiUser))
		require.NoError(t, err)
		if round == 3 {
			break
		}
		_, err = h.applyResult(precheckResult(ai, v.SubmissionID, round, false))
		require.NoError(t, err)
	}
	before := h.writes(ai)
	err := db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		b, err := lockForTransition(ctx, tx, ai)
		require.NoError(t, err)
		require.Equal(t, int16(2), b.PreCheckCount)
		_, err = h.svc.Apply(ctx, tx, b, TrigPrecheckFailedFinal, nil, h.clk.Now())
		return err
	})
	assert.ErrorIs(t, err, yterr.ErrIllegalState)
	assert.Equal(t, before, h.writes(ai))
}

// Results that can never apply: a task on a human bounty, a result naming another bounty than its task's, malformed
// ids, the AI as poster (E59). Errors, nothing written. (A process against the schema is B3b: InvalidProcessIsB3b.)
func TestFR_BT_11_VerifyRejectsInvalid_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 1000)
	human := h.published(poster, 100)
	id := h.publishedAIAPI(poster, 100)
	other := h.publishedAIAPI(poster, 100)
	ctx := context.Background()

	// RecordVerifyTask never writes a task on a human bounty; force one to prove the mode check.
	forced := ids.NewULID()
	_, err := h.pool.Exec(ctx, `UPDATE bounties SET ai_verify_task_id=$2 WHERE id=$1`, human, forced)
	require.NoError(t, err)
	hb := h.writes(human)
	r := verifyResult(human, ai)
	r.TaskID = forced
	_, err = h.applyVerify(r)
	assert.ErrorIs(t, err, ErrVerifyMismatch)
	_, err = h.failVerify(forced)
	assert.ErrorIs(t, err, ErrVerifyMismatch)
	assert.Equal(t, hb, h.writes(human))
	_, err = h.pool.Exec(ctx, `UPDATE bounties SET ai_verify_task_id=NULL WHERE id=$1`, human)
	require.NoError(t, err)

	before := h.writes(id)
	wrong := h.verifyOK(id, ai)
	wrong.BountyID = other
	_, err = h.applyVerify(wrong)
	assert.ErrorIs(t, err, ErrVerifyMismatch, "the event names another bounty than its task's")
	malformed := h.verifyOK(id, ai)
	malformed.BountyID = "x"
	_, err = h.applyVerify(malformed)
	assert.ErrorIs(t, err, ErrVerifyMismatch)
	_, err = h.failVerify("x")
	assert.ErrorIs(t, err, ErrVerifyMismatch)
	_, err = h.applyVerify(h.verifyOK(id, poster))
	assert.ErrorIs(t, err, ErrVerifyMismatch, "E59: the poster is never the taker")
	assert.Equal(t, before, h.writes(id))
	assert.Equal(t, "open", h.statusOf(id))

	// process is optional in the event: without it the submission is stored with ai_process null.
	r = h.verifyOK(id, ai)
	r.Process = nil
	got, err := h.applyVerify(r)
	require.NoError(t, err)
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_submissions WHERE id=$1 AND ai_process IS NULL`, got.SubmissionID))
}

// CI-A-028 (5): a status=ok result with no item, or with an item that breaks the submission rules (E52), is B3b: the
// reward is refunded in the same transaction (reason ai_failed), no take, no submission. From open and from
// in_progress (an attempt after B7).
func TestFR_BT_11_InvalidEvidenceIsB3b_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 100000)
	cases := map[string]func(*VerifyResult){
		"no evidence":       func(r *VerifyResult) { r.Evidence = nil },
		"11 items (E52)":    func(r *VerifyResult) { r.Evidence = append(r.Evidence, make([]VerifyEvidence, 9)...) },
		"no source_url":     func(r *VerifyResult) { r.Evidence[0].SourceURL = "" },
		"ftp source":        func(r *VerifyResult) { r.Evidence[0].SourceURL = "ftp://x.example/a" },
		"bad stance":        func(r *VerifyResult) { r.Evidence[0].Stance = "neutral" },
		"empty body":        func(r *VerifyResult) { r.Evidence[0].Body = "  " },
		"body over 1000":    func(r *VerifyResult) { r.Evidence[0].Body = strings.Repeat("字", 1001) },
		"control character": func(r *VerifyResult) { r.Evidence[0].Body = "a\x07b" },
	}
	for name, mut := range cases {
		id := h.publishedAIAPI(poster, 100)
		r := h.verifyOK(id, ai)
		mut(&r)
		got, err := h.applyVerify(r)
		require.NoError(t, err, name)
		assert.Equal(t, VerifyApplied{Rule: "B3b", BountyID: id}, got, name)
		assert.Equal(t, "refunded", h.statusOf(id), name)
		assert.Empty(t, h.verifyTaskOf(id), name)
		assert.Zero(t, h.count(`SELECT count(*) FROM bounty_submissions WHERE bounty_id=$1`, id), name)
		assert.Zero(t, h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND reason='taken'`, id), name)
		assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND from_status='open'
			AND to_status='refunded' AND reason='ai_failed'`, id), name)
		assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":refund"), name)
	}

	id := h.publishedAIAPI(poster, 100)
	v, err := h.applyVerify(h.verifyOK(id, ai))
	require.NoError(t, err)
	_, err = h.applyResult(precheckResult(id, v.SubmissionID, 1, false))
	require.NoError(t, err)
	r := h.verifyOK(id, ai)
	r.Evidence = nil
	got, err := h.applyVerify(r)
	require.NoError(t, err)
	assert.Equal(t, "B3b", got.Rule)
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND from_status='in_progress'
		AND to_status='refunded' AND reason='ai_failed'`, id))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_submissions WHERE bounty_id=$1`, id), "only the first attempt's")
	requireLedgerInvariants(t, h.pool)
}

// badProcesses are ai.verify_completed processes against the event schema.
var badProcesses = map[string]string{
	"missing steps":     `{"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[],"stopped_by":"finished","duration_ms":1}`,
	"negative":          `{"steps":-1,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[],"stopped_by":"finished","duration_ms":1}`,
	"unknown field":     `{"steps":1,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[],"stopped_by":"finished","duration_ms":1,"page_text":"x"}`,
	"bad stopped_by":    `{"steps":1,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[],"stopped_by":"crash","duration_ms":1}`,
	"bad drop reason":   `{"steps":1,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[{"url":"u","reason":"spam"}],"stopped_by":"finished","duration_ms":1}`,
	"no sources_drop":   `{"steps":1,"searches":1,"sources_read":1,"sources_used":1,"stopped_by":"finished","duration_ms":1}`,
	"21 dropped":        `{"steps":1,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[` + strings.Repeat(`{"url":"u","reason":"duplicate"},`, 20) + `{"url":"u","reason":"duplicate"}],"stopped_by":"finished","duration_ms":1}`,
	"not an object":     `[1]`,
	"fractional number": `{"steps":1.5,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[],"stopped_by":"finished","duration_ms":1}`,
	"total below list":  `{"steps":1,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[{"url":"u","reason":"duplicate"}],"sources_dropped_total":0,"stopped_by":"finished","duration_ms":1}`,
	"total negative":    `{"steps":1,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[],"sources_dropped_total":-1,"stopped_by":"finished","duration_ms":1}`,
	"total fractional":  `{"steps":1,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[],"sources_dropped_total":2.5,"stopped_by":"finished","duration_ms":1}`,
	"total null":        `{"steps":1,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[],"sources_dropped_total":null,"stopped_by":"finished","duration_ms":1}`,
	"total a string":    `{"steps":1,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[],"sources_dropped_total":"3","stopped_by":"finished","duration_ms":1}`,
}

// CI-A-030 (3): a status=ok result whose process breaks the event schema is B3b, like invalid evidence: refunded in
// the same transaction (reason ai_failed), no take, no submission, the task cleared. The same process on a task that
// is not current (redelivered after the refund, or superseded by a newer attempt) is ignored and writes nothing.
func TestFR_BT_11_InvalidProcessIsB3b_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 100000)
	for name, p := range badProcesses {
		id := h.publishedAIAPI(poster, 100)
		r := h.verifyOK(id, ai)
		r.Process = json.RawMessage(p)
		got, err := h.applyVerify(r)
		require.NoError(t, err, name)
		assert.Equal(t, VerifyApplied{Rule: "B3b", BountyID: id}, got, name)
		assert.Equal(t, "refunded", h.statusOf(id), name)
		assert.Empty(t, h.verifyTaskOf(id), name)
		assert.Zero(t, h.count(`SELECT count(*) FROM bounty_submissions WHERE bounty_id=$1`, id), name)
		assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND from_status='open'
			AND to_status='refunded' AND reason='ai_failed'`, id), name)
		assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":refund"), name)

		before := h.writes(id)
		got, err = h.applyVerify(r)
		require.NoError(t, err, name)
		assert.Equal(t, VerifyNotCurrent, got.Ignored, "%s: redelivery", name)
		assert.Equal(t, before, h.writes(id), name)
	}

	// from in_progress (an attempt after B7)
	id := h.publishedAIAPI(poster, 100)
	v, err := h.applyVerify(h.verifyOK(id, ai))
	require.NoError(t, err)
	_, err = h.applyResult(precheckResult(id, v.SubmissionID, 1, false))
	require.NoError(t, err)
	r := h.verifyOK(id, ai)
	r.Process = json.RawMessage(badProcesses["missing steps"])
	got, err := h.applyVerify(r)
	require.NoError(t, err)
	assert.Equal(t, "B3b", got.Rule)
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND from_status='in_progress'
		AND to_status='refunded' AND reason='ai_failed'`, id))

	// a superseded task with a bad process changes nothing
	id = h.publishedAIAPI(poster, 100)
	old := h.verifyOK(id, ai)
	h.dispatch(id)
	old.Process = json.RawMessage(badProcesses["negative"])
	before := h.writes(id)
	got, err = h.applyVerify(old)
	require.NoError(t, err)
	assert.Equal(t, VerifyNotCurrent, got.Ignored)
	assert.Equal(t, before, h.writes(id))
	assert.Equal(t, "open", h.statusOf(id))
	requireLedgerInvariants(t, h.pool)
}

// Guards of B2 and B5 for the AI: after the deadline (B2 needs now < deadline, B5 now ≤ deadline) the result is
// ignored and B3 or B6 refunds at the scan.
func TestFR_BT_11_VerifyGuards_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 10000)

	open := h.publishedAIAPI(poster, 100)
	r := h.verifyOK(open, ai)
	h.clk.Advance(48 * time.Hour) // == deadline
	before := h.writes(open)
	got, err := h.applyVerify(r)
	require.NoError(t, err)
	assert.Equal(t, VerifyDeadlinePassed, got.Ignored)
	assert.Equal(t, before, h.writes(open))
	assert.Equal(t, r.TaskID, h.verifyTaskOf(open), "an ignored result leaves the task as it is")

	// in_progress after B7, the next attempt lands after the deadline: B5 refused, nothing written.
	h2 := newHarness(t)
	p2, ai2 := h2.user(), h2.aiUser()
	h2.fund(p2, 1000)
	id := h2.publishedAIAPI(p2, 100)
	v, err := h2.applyVerify(h2.verifyOK(id, ai2))
	require.NoError(t, err)
	_, err = h2.applyResult(precheckResult(id, v.SubmissionID, 1, false))
	require.NoError(t, err)
	r2 := h2.verifyOK(id, ai2)
	h2.clk.Advance(48*time.Hour + time.Second)
	before = h2.writes(id)
	got, err = h2.applyVerify(r2)
	require.NoError(t, err)
	assert.Equal(t, VerifyDeadlinePassed, got.Ignored)
	assert.Equal(t, before, h2.writes(id))
}

// CI-A-028 (2): E51 does not apply to a kind=ai taker. The AI user with 3 unfinished bounties takes a fourth (a human
// would get 409 TAKER_LIMIT_REACHED).
func TestFR_BT_11_E51NotAppliedToAI_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 10000)
	for i := 0; i < 4; i++ {
		id := h.publishedAIAPI(poster, 10)
		got, err := h.applyVerify(h.verifyOK(id, ai))
		require.NoError(t, err)
		require.Equal(t, "B2+B5", got.Rule, "take %d", i+1)
	}
	assert.Equal(t, int64(4), h.count(`SELECT count(*) FROM bounties WHERE taker_id=$1 AND status='ai_precheck'`, ai))
	requireLedgerInvariants(t, h.pool)
}

// Concurrency: the same ok result delivered 8 times at once and a failure of the same task racing it: exactly one of
// them changes the bounty; the others find the task cleared (not_current).
func TestFR_BT_11_VerifyConcurrent_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 1000)
	id := h.publishedAIAPI(poster, 100)
	r := h.verifyOK(id, ai)

	var wg sync.WaitGroup
	var mu sync.Mutex
	rules := map[string]int{}
	for i := 0; i < 9; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var got VerifyApplied
			var err error
			if i == 8 {
				got, err = h.failVerify(r.TaskID)
			} else {
				got, err = h.applyVerify(r)
			}
			assert.NoError(t, err)
			mu.Lock()
			rules[got.Rule+"|"+got.Ignored]++
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	winners := rules["B2+B5|"] + rules["B3b|"]
	assert.Equal(t, 1, winners, "exactly one winner: %v", rules)
	assert.Equal(t, 8, rules["|"+VerifyNotCurrent], "%v", rules)
	if rules["B2+B5|"] == 1 {
		assert.Equal(t, "ai_precheck", h.statusOf(id))
	} else {
		assert.Equal(t, "refunded", h.statusOf(id))
	}
	assert.LessOrEqual(t, h.count(`SELECT count(*) FROM bounty_submissions WHERE bounty_id=$1`, id), int64(1))
	requireLedgerInvariants(t, h.pool)
}

// AGENTS.md §8: 12 verify results at once on a 2-connection pool all finish (no second connection inside the
// transaction).
func TestFR_BT_11_VerifyPoolBound_Integration(t *testing.T) {
	h := buildHarnessPool(t, true, 2)
	poster := h.user()
	h.fund(poster, 100000)
	var jobs []VerifyResult
	for a := 0; a < 4; a++ {
		ai := h.aiUser()
		for i := 0; i < 3; i++ {
			jobs = append(jobs, h.verifyOK(h.publishedAIAPI(poster, 10), ai))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cfg, err := h.svc.VerifyConfig(ctx)
	require.NoError(t, err)
	var wg sync.WaitGroup
	var mu sync.Mutex
	rules := map[string]int{}
	start := time.Now()
	for _, r := range jobs {
		wg.Add(1)
		go func(r VerifyResult) {
			defer wg.Done()
			var got VerifyApplied
			err := db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
				var err error
				got, err = h.svc.ApplyVerifyResult(ctx, tx, cfg, r, h.clk.Now())
				return err
			})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				rules["error: "+err.Error()]++
				return
			}
			rules[got.Rule]++
		}(r)
	}
	wg.Wait()
	t.Logf("12 verify results on a 2-connection pool took %s", time.Since(start).Round(10*time.Millisecond))
	assert.Equal(t, map[string]int{"B2+B5": 12}, rules)
	requireLedgerInvariants(t, h.pool)
}

// AGENTS.md §8 for the other two write paths: 12 RecordVerifyTask, then 12 FailVerifyTask, at once on a 2-connection
// pool all finish, each on its own bounty: 12 recorded, 12 B3b.
func TestFR_BT_11_RecordAndFailPoolBound_Integration(t *testing.T) {
	h := buildHarnessPool(t, true, 2)
	poster := h.user()
	h.fund(poster, 100000)
	bounties := make([]string, 12)
	tasks := make([]string, 12)
	for i := range bounties {
		bounties[i], tasks[i] = h.publishedAIAPI(poster, 10), ids.NewULID()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := func(fn func(i int, tx pgx.Tx) (string, error)) map[string]int {
		var wg sync.WaitGroup
		var mu sync.Mutex
		out := map[string]int{}
		for i := range bounties {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				var got string
				err := db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
					var err error
					got, err = fn(i, tx)
					return err
				})
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					out["error: "+err.Error()]++
					return
				}
				out[got]++
			}(i)
		}
		wg.Wait()
		return out
	}
	assert.Equal(t, map[string]int{"recorded": 12}, run(func(i int, tx pgx.Tx) (string, error) {
		ok, err := RecordVerifyTask(ctx, tx, bounties[i], tasks[i])
		if !ok {
			return "not recorded", err
		}
		return "recorded", err
	}))
	assert.Equal(t, map[string]int{"B3b": 12}, run(func(i int, tx pgx.Tx) (string, error) {
		got, err := h.svc.FailVerifyTask(ctx, tx, tasks[i], h.clk.Now())
		return got.Rule, err
	}))
	requireLedgerInvariants(t, h.pool)
}
