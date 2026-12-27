//go:build integration

package bounty

import (
	"context"
	"encoding/json"
	"net/http"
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
// bounties", B3b, B8b). The ai-result-handler of cmd/worker parses ai.verify_completed and ai.task_failed and calls
// ApplyVerifyResult and FailVerify; here they are called directly, each in its own transaction.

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

func verifyOK(bountyID, ai string) VerifyResult {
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

func (h *harness) failVerify(f VerifyFailure) (VerifyApplied, error) {
	ctx := context.Background()
	var out VerifyApplied
	err := db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		var err error
		out, err = h.svc.FailVerify(ctx, tx, f, h.clk.Now())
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

// ok result on an open AI bounty: B2 and B5 in one transaction as the AI user, process stored, no money moves; the
// poster sees the submission with ai_process on getBounty.
func TestFR_BT_11_VerifyOK_TakesAndSubmits_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 1000)
	id := h.publishedAIAPI(poster, 100)
	before := h.writes(id)

	r := verifyOK(id, ai)
	got, err := h.applyVerify(r)
	require.NoError(t, err)
	assert.Equal(t, "B2+B5", got.Rule)
	assert.Empty(t, got.Ignored)
	require.NotEmpty(t, got.SubmissionID)

	assert.Equal(t, "ai_precheck", h.statusOf(id))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounties WHERE id=$1 AND taker_id=$2 AND submission_count=1`, id, ai))
	note := "verify_task:" + r.TaskID
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND from_status='open'
		AND to_status='in_progress' AND reason='taken' AND actor_type='user' AND actor_id=$2 AND note=$3`, id, ai, note))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND from_status='in_progress'
		AND to_status='ai_precheck' AND reason='submitted' AND actor_id=$2 AND note=$3`, id, ai, note))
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
	require.Len(t, s.Evidence, 2)
	assert.Equal(t, oapi.Refute, s.Evidence[0].Stance)
	require.NotNil(t, s.Evidence[1].SourceUrl)
	assert.Equal(t, "https://metro.example.com/news/88", *s.Evidence[1].SourceUrl)
	assert.Equal(t, oapi.SubmissionPrecheckStatusPending, s.PrecheckStatus)
	requireLedgerInvariants(t, h.pool)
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

// Idempotent on task_id: the same result again (a redelivery with another event_id) changes nothing; a result of
// another task while the bounty waits on the pre-check is stale and changes nothing.
func TestFR_BT_11_VerifyReplay_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 1000)
	id := h.publishedAIAPI(poster, 100)
	r := verifyOK(id, ai)
	_, err := h.applyVerify(r)
	require.NoError(t, err)
	after := h.writes(id)

	got, err := h.applyVerify(r)
	require.NoError(t, err)
	assert.Equal(t, VerifyApplied{BountyID: id, Ignored: VerifyDuplicate}, got)
	got, err = h.failVerify(VerifyFailure{TaskID: r.TaskID, BountyID: id})
	require.NoError(t, err)
	assert.Equal(t, VerifyDuplicate, got.Ignored, "a failure of a task that already delivered never refunds")
	got, err = h.applyVerify(verifyOK(id, ai))
	require.NoError(t, err)
	assert.Equal(t, VerifyStale, got.Ignored)
	got, err = h.failVerify(VerifyFailure{TaskID: ids.NewULID(), BountyID: id})
	require.NoError(t, err)
	assert.Equal(t, VerifyStale, got.Ignored, "B3b only from open or in_progress")
	assert.Equal(t, after, h.writes(id))
	assert.Equal(t, "ai_precheck", h.statusOf(id))
}

// B3b from open: status=failed (or the verify task's ai.task_failed) refunds the reward; the fee is kept; nothing was
// held, so there is no P-RELEASE. Replaying the same failure changes nothing.
func TestFR_BT_11_B3b_FailedWhileOpen_Integration(t *testing.T) {
	h := newHarness(t)
	poster := h.user()
	h.fund(poster, 1000)
	id := h.publishedAIAPI(poster, 100)
	task := ids.NewULID()

	got, err := h.failVerify(VerifyFailure{TaskID: task, BountyID: id})
	require.NoError(t, err)
	assert.Equal(t, VerifyApplied{Rule: "B3b", BountyID: id}, got)
	assert.Equal(t, "refunded", h.statusOf(id))
	assert.Equal(t, int64(999), h.balance(poster, ledger.KindAvailable), "reward back, fee kept")
	assert.Zero(t, h.balance(poster, ledger.KindFrozen))
	assert.Equal(t, int64(1), h.txnCount("bounty:"+id+":refund"))
	assert.Zero(t, h.txnCount("bounty:"+id+":release"))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND from_status='open'
		AND to_status='refunded' AND reason='ai_failed' AND actor_type='system' AND actor_id IS NULL AND note=$2`, id, "verify_task:"+task))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id=$1 AND event_type=$2
		AND payload->'payload'->>'reason'='ai_failed' AND payload->'payload'->>'to_status'='refunded'`, id, EventStatusChanged))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounties WHERE id=$1 AND hold_state='none'`, id))

	after := h.writes(id)
	got, err = h.failVerify(VerifyFailure{TaskID: task, BountyID: id})
	require.NoError(t, err)
	assert.Equal(t, VerifyDuplicate, got.Ignored)
	got, err = h.applyVerify(verifyOK(id, h.aiUser()))
	require.NoError(t, err)
	assert.Equal(t, VerifyStale, got.Ignored, "a late ok result never revives a refunded bounty")
	assert.Equal(t, after, h.writes(id))
	assert.Equal(t, int64(999), h.balance(poster, ledger.KindAvailable))
	requireLedgerInvariants(t, h.pool)
}

// The pre-check returns the AI's submission (B7): the bounty stays in_progress with the AI as taker, so the
// dispatcher can request the next attempt. That attempt's ok result is B5 alone (seq 2); a failure of the following
// attempt is B3b from in_progress.
func TestFR_BT_11_NextAttemptAndB3bFromInProgress_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 1000)
	id := h.publishedAIAPI(poster, 100)
	first, err := h.applyVerify(verifyOK(id, ai))
	require.NoError(t, err)

	pr, err := h.applyResult(precheckResult(id, first.SubmissionID, 1, false))
	require.NoError(t, err)
	assert.Equal(t, "B7", pr.Rule)
	assert.Equal(t, "in_progress", h.statusOf(id))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounties WHERE id=$1 AND taker_id=$2 AND pre_check_count=1`, id, ai))

	second, err := h.applyVerify(verifyOK(id, ai))
	require.NoError(t, err)
	assert.Equal(t, "B5", second.Rule)
	assert.Equal(t, 2, h.seqOf(second.SubmissionID))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND reason='taken'`, id), "one take")

	pr, err = h.applyResult(precheckResult(id, second.SubmissionID, 2, false))
	require.NoError(t, err)
	assert.Equal(t, "B7", pr.Rule)
	got, err := h.failVerify(VerifyFailure{TaskID: ids.NewULID(), BountyID: id})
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
		v, err := h.applyVerify(verifyOK(id, ai))
		require.NoError(t, err)
		require.NotEmpty(t, v.Rule, "round %d", round)
		last, err = h.applyResult(precheckResult(id, v.SubmissionID, round, false))
		require.NoError(t, err)
	}
	assert.Equal(t, "B8b", last.Rule)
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
		v, err := h.applyVerify(verifyOK(ai, aiUser))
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

// Results that can never apply: a human bounty, an unknown bounty, malformed ids, evidence or process against the
// schema. Errors, nothing written.
func TestFR_BT_11_VerifyRejectsInvalid_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 1000)
	human := h.published(poster, 100)
	id := h.publishedAIAPI(poster, 100)

	_, err := h.applyVerify(verifyOK(human, ai))
	assert.ErrorIs(t, err, ErrVerifyMismatch)
	_, err = h.failVerify(VerifyFailure{TaskID: ids.NewULID(), BountyID: human})
	assert.ErrorIs(t, err, ErrVerifyMismatch)
	_, err = h.applyVerify(verifyOK(ids.NewULID(), ai))
	assert.ErrorIs(t, err, ErrVerifyMismatch)
	_, err = h.failVerify(VerifyFailure{TaskID: "x", BountyID: id})
	assert.ErrorIs(t, err, ErrVerifyMismatch)
	_, err = h.applyVerify(verifyOK(id, poster))
	assert.ErrorIs(t, err, ErrVerifyMismatch, "E59: the poster is never the taker")

	before := h.writes(id)
	ev := func(mut func(*VerifyEvidence)) VerifyResult {
		r := verifyOK(id, ai)
		mut(&r.Evidence[0])
		return r
	}
	eleven := verifyOK(id, ai)
	for len(eleven.Evidence) < 11 {
		eleven.Evidence = append(eleven.Evidence, eleven.Evidence[0])
	}
	none := verifyOK(id, ai)
	none.Evidence = nil
	for name, r := range map[string]VerifyResult{
		"no evidence":       none,
		"11 items (E52)":    eleven,
		"no source_url":     ev(func(e *VerifyEvidence) { e.SourceURL = "" }),
		"ftp source":        ev(func(e *VerifyEvidence) { e.SourceURL = "ftp://x.example/a" }),
		"bad stance":        ev(func(e *VerifyEvidence) { e.Stance = "neutral" }),
		"empty body":        ev(func(e *VerifyEvidence) { e.Body = "  " }),
		"body over 1000":    ev(func(e *VerifyEvidence) { e.Body = strings.Repeat("字", 1001) }),
		"control character": ev(func(e *VerifyEvidence) { e.Body = "a\x07b" }),
	} {
		_, err := h.applyVerify(r)
		assert.ErrorIs(t, err, ErrVerifyInvalid, name)
	}
	for name, p := range map[string]string{
		"missing steps":     `{"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[],"stopped_by":"finished","duration_ms":1}`,
		"negative":          `{"steps":-1,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[],"stopped_by":"finished","duration_ms":1}`,
		"unknown field":     `{"steps":1,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[],"stopped_by":"finished","duration_ms":1,"page_text":"x"}`,
		"bad stopped_by":    `{"steps":1,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[],"stopped_by":"crash","duration_ms":1}`,
		"bad drop reason":   `{"steps":1,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[{"url":"u","reason":"spam"}],"stopped_by":"finished","duration_ms":1}`,
		"no sources_drop":   `{"steps":1,"searches":1,"sources_read":1,"sources_used":1,"stopped_by":"finished","duration_ms":1}`,
		"21 dropped":        `{"steps":1,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[` + strings.Repeat(`{"url":"u","reason":"duplicate"},`, 20) + `{"url":"u","reason":"duplicate"}],"stopped_by":"finished","duration_ms":1}`,
		"not an object":     `[1]`,
		"fractional number": `{"steps":1.5,"searches":1,"sources_read":1,"sources_used":1,"sources_dropped":[],"stopped_by":"finished","duration_ms":1}`,
	} {
		r := verifyOK(id, ai)
		r.Process = json.RawMessage(p)
		_, err := h.applyVerify(r)
		assert.ErrorIs(t, err, ErrVerifyInvalid, name)
	}
	assert.Equal(t, before, h.writes(id))
	assert.Equal(t, "open", h.statusOf(id))

	// process is optional in the event: without it the submission is stored with ai_process null.
	r := verifyOK(id, ai)
	r.Process = nil
	got, err := h.applyVerify(r)
	require.NoError(t, err)
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_submissions WHERE id=$1 AND ai_process IS NULL`, got.SubmissionID))
}

// Guards of B2 and B5 for the AI: after the deadline (B2 needs now < deadline, B5 now ≤ deadline) the result is
// ignored and B3 or B6 refunds at the scan; E51 counts the AI's unfinished bounties like anyone's (CI-A-028 (2)).
func TestFR_BT_11_VerifyGuards_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 10000)

	open := h.publishedAIAPI(poster, 100)
	h.clk.Advance(48 * time.Hour) // == deadline
	before := h.writes(open)
	got, err := h.applyVerify(verifyOK(open, ai))
	require.NoError(t, err)
	assert.Equal(t, VerifyDeadlinePassed, got.Ignored)
	assert.Equal(t, before, h.writes(open))

	// in_progress after B7, the next attempt lands after the deadline: B5 refused, nothing written.
	h2 := newHarness(t)
	p2, ai2 := h2.user(), h2.aiUser()
	h2.fund(p2, 1000)
	id := h2.publishedAIAPI(p2, 100)
	v, err := h2.applyVerify(verifyOK(id, ai2))
	require.NoError(t, err)
	_, err = h2.applyResult(precheckResult(id, v.SubmissionID, 1, false))
	require.NoError(t, err)
	h2.clk.Advance(48*time.Hour + time.Second)
	before = h2.writes(id)
	got, err = h2.applyVerify(verifyOK(id, ai2))
	require.NoError(t, err)
	assert.Equal(t, VerifyDeadlinePassed, got.Ignored)
	assert.Equal(t, before, h2.writes(id))

	// E51: an AI user with 3 unfinished bounties takes no fourth.
	h3 := newHarness(t)
	p3, ai3 := h3.user(), h3.aiUser()
	h3.fund(p3, 10000)
	for i := 0; i < 3; i++ {
		got, err := h3.applyVerify(verifyOK(h3.publishedAIAPI(p3, 10), ai3))
		require.NoError(t, err)
		require.Equal(t, "B2+B5", got.Rule)
	}
	fourth := h3.publishedAIAPI(p3, 10)
	before = h3.writes(fourth)
	got, err = h3.applyVerify(verifyOK(fourth, ai3))
	require.NoError(t, err)
	assert.Equal(t, VerifyTakerLimit, got.Ignored)
	assert.Equal(t, before, h3.writes(fourth))
	assert.Equal(t, "open", h3.statusOf(fourth))
}

// Concurrency: the same ok result delivered 8 times at once and a failure racing it: exactly one of them changes the
// bounty, under the row lock.
func TestFR_BT_11_VerifyConcurrent_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 1000)
	id := h.publishedAIAPI(poster, 100)
	r := verifyOK(id, ai)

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
				got, err = h.failVerify(VerifyFailure{TaskID: ids.NewULID(), BountyID: id})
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
	if rules["B2+B5|"] == 1 {
		assert.Equal(t, map[string]int{"B2+B5|": 1, "|duplicate": 7, "|stale": 1}, rules)
		assert.Equal(t, "ai_precheck", h.statusOf(id))
	} else {
		assert.Equal(t, map[string]int{"B3b|": 1, "|stale": 8}, rules)
		assert.Equal(t, "refunded", h.statusOf(id))
	}
	assert.LessOrEqual(t, h.count(`SELECT count(*) FROM bounty_submissions WHERE bounty_id=$1`, id), int64(1))
	requireLedgerInvariants(t, h.pool)
}

// AGENTS.md §8: 12 verify results at once on a 2-connection pool all finish (no second connection inside the
// transaction). Four AI users take three bounties each (E51).
func TestFR_BT_11_VerifyPoolBound_Integration(t *testing.T) {
	h := buildHarnessPool(t, true, 2)
	poster := h.user()
	h.fund(poster, 100000)
	var jobs []VerifyResult
	for a := 0; a < 4; a++ {
		ai := h.aiUser()
		for i := 0; i < 3; i++ {
			jobs = append(jobs, verifyOK(h.publishedAIAPI(poster, 10), ai))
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
