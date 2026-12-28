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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

func submitPath(id string) string { return "/api/v1/bounties/" + id + "/submit" }

func (h *harness) submit(user, key, id string, body any) *httptest.ResponseRecorder {
	return h.call(context.Background(), http.MethodPost, submitPath(id), user, key, body)
}

// validSubmission is a two-item submission: one with a source link, one with a material only.
func validSubmission() map[string]any {
	return map[string]any{
		"evidence": []any{
			map[string]any{"stance": "refute", "body": "原始报道写的是 2019 年", "source_url": "https://example.com/news/1"},
			map[string]any{"stance": "support", "body": "官方公告截图", "material_keys": []string{"u/01ABC/notice.png"}},
		},
		"note": "两条证据互相印证",
	}
}

// inProgress publishes a mode=human bounty of reward for a new funded poster and lets a new user take it through
// the API. The deadline is 48 h after the harness clock.
func (h *harness) inProgress(reward int64) (poster, taker, id string) {
	h.t.Helper()
	poster, id = h.openBounty(reward)
	taker = h.user()
	h.setRep(taker, "health", 100) // above every min_reputation tier (testenv claims are in "health")
	w := h.take(taker, newKey(), id)
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	return poster, taker, id
}

func (h *harness) deadlineOf(id string) time.Time {
	h.t.Helper()
	var d time.Time
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT deadline FROM bounties WHERE id=$1`, id).Scan(&d))
	return d
}

// subSnap adds the submission side to snapshot: a refused submit writes none of it.
type subSnap struct {
	snapshot
	submissions, submissionCount int64
	takerAvailable               int64
}

func (h *harness) subSnap(id, poster, taker string) subSnap {
	return subSnap{
		snapshot:        h.snap(id, poster),
		submissions:     h.count(`SELECT count(*) FROM bounty_submissions WHERE bounty_id=$1`, id),
		submissionCount: h.count(`SELECT submission_count FROM bounties WHERE id=$1`, id),
		takerAvailable:  h.balance(taker, ledger.KindAvailable),
	}
}

func (h *harness) requireSubmitRefused(w *httptest.ResponseRecorder, status int, code oapi.ErrorCode, id, poster, taker string, before subSnap) {
	h.t.Helper()
	require.Equal(h.t, status, w.Code, w.Body.String())
	assert.Equal(h.t, string(code), errCode(h.t, w))
	assert.Equal(h.t, before, h.subSnap(id, poster, taker), "a refused submit writes nothing")
}

// B5: the taker submits. Status ai_precheck, version+1, one bounty_submissions row (seq 1, the trimmed evidence,
// note, pending), submission_count 1, one bounty_events row, a bounty.status_changed and a bounty.submitted outbox
// row with exactly the schema's properties, and no money moves.
func TestFR_BT_4_Submit_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.inProgress(100)
	before := h.snap(id, poster)

	w := h.submit(taker, newKey(), id, validSubmission())
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, oapi.BountyStatusResult{BountyId: id, Status: oapi.BountyStatusResultStatusAiPrecheck, Version: 3},
		decode[oapi.BountyStatusResult](t, w))

	var subID, subTaker, precheck string
	var seq int16
	var refs []byte
	var note *string
	var created time.Time
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT id, taker_id, seq, evidence_refs, note, precheck_status, created_at
		FROM bounty_submissions WHERE bounty_id=$1`, id).Scan(&subID, &subTaker, &seq, &refs, &note, &precheck, &created))
	assert.Equal(t, taker, subTaker)
	assert.EqualValues(t, 1, seq)
	// the material was verified as the taker, and its metadata stored with it (CI-C-005 (1)); the id is minted here
	var stored []storedEvidence
	require.NoError(t, json.Unmarshal(refs, &stored))
	require.Len(t, stored, 2)
	require.Len(t, stored[1].MaterialMeta, 1)
	m := stored[1].MaterialMeta[0]
	assert.True(t, ids.ValidULID(m.ID))
	assert.Equal(t, storedMaterial{ID: m.ID, Mime: "image/png", Size: int64(100 + len("u/01ABC/notice.png"))}, m)
	assert.Equal(t, []string{taker}, h.mats.calls)
	assert.JSONEq(t, `[{"stance":"refute","body":"原始报道写的是 2019 年","source_url":"https://example.com/news/1"},
		{"stance":"support","body":"官方公告截图","material_keys":["u/01ABC/notice.png"],
		 "material_meta":[{"id":"`+m.ID+`","mime":"image/png","size_bytes":118}]}]`, string(refs))
	require.NotNil(t, note)
	assert.Equal(t, "两条证据互相印证", *note)
	assert.Equal(t, "pending", precheck)
	assert.True(t, created.Equal(h.clk.Now()))
	assert.EqualValues(t, 1, h.count(`SELECT submission_count FROM bounties WHERE id=$1`, id))

	var from, to, actorType, actor, reason string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT from_status, to_status, actor_type, actor_id, reason
		FROM bounty_events WHERE bounty_id=$1 AND reason='submitted'`, id).Scan(&from, &to, &actorType, &actor, &reason))
	assert.Equal(t, []string{"in_progress", "ai_precheck", "user", taker}, []string{from, to, actorType, actor})

	var sc, sub json.RawMessage
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT payload->'payload' FROM outbox_events
		WHERE aggregate_id=$1 AND event_type=$2 AND payload->'payload'->>'to_status'='ai_precheck'`, id, EventStatusChanged).Scan(&sc))
	assert.JSONEq(t, `{"bounty_id":"`+id+`","from_status":"in_progress","to_status":"ai_precheck","reason":"submitted","actor_type":"user","taker_id":"`+taker+`"}`, string(sc))
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT payload->'payload' FROM outbox_events
		WHERE aggregate_id=$1 AND event_type=$2`, id, EventSubmitted).Scan(&sub))
	assert.JSONEq(t, `{"bounty_id":"`+id+`","submission_id":"`+subID+`","seq":1}`, string(sub))
	var topic, producer string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT topic, payload->>'producer' FROM outbox_events
		WHERE aggregate_id=$1 AND event_type=$2`, id, EventSubmitted).Scan(&topic, &producer))
	assert.Equal(t, []string{"bounty.events", "server"}, []string{topic, producer})

	after := h.snap(id, poster)
	assert.Equal(t, before.txns, after.txns, "no posting")
	assert.Equal(t, before.available, after.available)
	assert.Equal(t, before.frozen, after.frozen)
	assert.Equal(t, before.events+1, after.events)
	requireLedgerInvariants(t, h.pool)
}

// E52 through the API: no source and no material, or more than 10 items → 400 VALIDATION_FAILED with the field,
// and nothing is written (status stays in_progress, E52 "状态不变").
func TestFR_BT_4_E52_EvidenceInvalid_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.inProgress(10)
	before := h.subSnap(id, poster, taker)
	eleven := make([]any, 11)
	for i := range eleven {
		eleven[i] = map[string]any{"stance": "support", "body": "说明", "source_url": "https://example.com"}
	}
	for _, c := range []struct {
		body  any
		field string
	}{
		{map[string]any{"evidence": []any{map[string]any{"stance": "support", "body": "只有说明"}}}, "evidence[0].source_url"},
		{map[string]any{"evidence": []any{map[string]any{"stance": "support", "body": "空材料", "material_keys": []string{}}}}, "evidence[0].source_url"},
		{map[string]any{"evidence": eleven}, "evidence"},
		{map[string]any{"evidence": []any{}}, "evidence"},
		{"not json", "body"},
	} {
		w := h.submit(taker, newKey(), id, c.body)
		h.requireSubmitRefused(w, http.StatusBadRequest, oapi.VALIDATIONFAILED, id, poster, taker, before)
		assert.Equal(t, []string{c.field}, errFields(t, w))
	}
	assert.Equal(t, "in_progress", before.status)
}

// E52, materials: a key the object store refuses (not the taker's object, missing, wrong type) or a store that cannot
// answer → 400 VALIDATION_FAILED on that item's material_keys, nothing written; the same submission with a source
// link only still goes through (degrade, architecture 11.3).
func TestFR_BT_4_E52_MaterialRefused_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.inProgress(10)
	before := h.subSnap(id, poster, taker)
	for _, c := range []struct {
		err  error
		rule string
	}{
		{ErrMaterialInvalid, "material_key"},
		{ErrMaterialsUnavailable, "unavailable"},
	} {
		h.mats.err = c.err
		w := h.submit(taker, newKey(), id, validSubmission())
		h.requireSubmitRefused(w, http.StatusBadRequest, oapi.VALIDATIONFAILED, id, poster, taker, before)
		assert.Equal(t, []string{"evidence[1].material_keys"}, errFields(t, w))
		assert.Contains(t, w.Body.String(), `"rule":"`+c.rule+`"`)
	}
	w := h.submit(taker, newKey(), id, map[string]any{"evidence": []any{
		map[string]any{"stance": "refute", "body": "原始报道写的是 2019 年", "source_url": "https://example.com/news/1"},
	}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// The object store is asked only after 404, 403 and 409 have passed: with a store that refuses everything, a
// non-taker still gets 403, an unknown bounty 404, a late submit 409 BOUNTY_DEADLINE_PASSED, a wrong status 409, and
// the store is never called for any of them.
func TestFR_BT_4_MaterialCheckPrecedence_Integration(t *testing.T) {
	h := newHarness(t)
	h.clk.Set(pastBase())
	poster, taker, id := h.inProgress(10)
	_, takerB, late := h.inProgress(10)
	_, takerC, moved := h.inProgress(10)
	_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET status='ai_precheck' WHERE id=$1`, moved)
	require.NoError(t, err)
	h.mats.err = ErrMaterialsUnavailable

	assert.Equal(t, http.StatusForbidden, h.submit(poster, newKey(), id, validSubmission()).Code)
	assert.Equal(t, http.StatusForbidden, h.submit(h.user(), newKey(), id, validSubmission()).Code)
	assert.Equal(t, http.StatusNotFound, h.submit(taker, newKey(), ids.NewULID(), validSubmission()).Code)
	w := h.submit(takerC, newKey(), moved, validSubmission())
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), errCode(t, w))
	h.clk.Set(h.deadlineOf(late).Add(time.Second))
	w = h.submit(takerB, newKey(), late, validSubmission())
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, string(oapi.BOUNTYDEADLINEPASSED), errCode(t, w))
	assert.Empty(t, h.mats.calls, "no object-store call for a request refused earlier")
}

// E53: by server time, a submit at exactly the deadline is accepted (B5: now ≤ deadline) and one a second later is
// refused with 409 BOUNTY_DEADLINE_PASSED, writing nothing; the deadline scan then refunds that bounty (B6).
func TestFR_BT_4_E53_SubmitAfterDeadline_Integration(t *testing.T) {
	h := newHarness(t)
	h.clk.Set(pastBase())
	_, takerA, atDeadline := h.inProgress(10)
	poster, taker, late := h.inProgress(10)

	h.clk.Set(h.deadlineOf(atDeadline))
	w := h.submit(takerA, newKey(), atDeadline, validSubmission())
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	h.clk.Set(h.deadlineOf(late).Add(time.Second))
	before := h.subSnap(late, poster, taker)
	w = h.submit(taker, newKey(), late, validSubmission())
	h.requireSubmitRefused(w, http.StatusConflict, oapi.BOUNTYDEADLINEPASSED, late, poster, taker, before)
	assert.Equal(t, "该悬赏已过截止时间", decode[map[string]any](t, w)["message"])

	_, err := h.svc.ExpireDeadlines(context.Background(), h.pool, 50)
	require.NoError(t, err)
	assert.Equal(t, "refunded", h.snap(late, poster).status)
	assert.Equal(t, "ai_precheck", h.snap(atDeadline, poster).status, "submitted in time: not refunded")
}

// Every caller who is not the taker gets 403 (the poster, another user, anyone on an untaken bounty); no token →
// 401; no Idempotency-Key → 400; unknown or malformed id → 404. Nothing is written.
func TestFR_BT_4_SubmitAccess_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.inProgress(10)
	before := h.subSnap(id, poster, taker)
	for _, u := range []string{poster, h.user()} {
		h.requireSubmitRefused(h.submit(u, newKey(), id, validSubmission()), http.StatusForbidden, oapi.FORBIDDEN, id, poster, taker, before)
	}
	w := h.submit("", newKey(), id, validSubmission())
	assert.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
	w = h.submit(taker, "", id, validSubmission())
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Equal(t, string(oapi.IDEMPOTENCYKEYREQUIRED), errCode(t, w))
	for _, bad := range []string{ids.NewULID(), "not-a-ulid"} {
		w = h.submit(taker, newKey(), bad, validSubmission())
		require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
		assert.Equal(t, string(oapi.NOTFOUND), errCode(t, w))
	}
	assert.Equal(t, before, h.subSnap(id, poster, taker))

	openPoster, open := h.openBounty(10)
	openBefore := h.subSnap(open, openPoster, taker)
	h.requireSubmitRefused(h.submit(taker, newKey(), open, validSubmission()), http.StatusForbidden, oapi.FORBIDDEN, open, openPoster, taker, openBefore)
	h.requireSubmitRefused(h.submit(openPoster, newKey(), open, validSubmission()), http.StatusForbidden, oapi.FORBIDDEN, open, openPoster, taker, openBefore)
}

// Replay: the same key returns the stored 200 and writes nothing more (one submission). A new key then hits
// ai_precheck → 409 ILLEGAL_STATE_TRANSITION.
func TestFR_BT_4_SubmitReplay_Integration(t *testing.T) {
	for _, withRedis := range []bool{true, false} {
		h := buildHarness(t, withRedis)
		poster, taker, id := h.inProgress(10)
		key := newKey()
		first := h.submit(taker, key, id, validSubmission())
		require.Equal(t, http.StatusOK, first.Code, first.Body.String())
		after := h.subSnap(id, poster, taker)
		// a replay returns the stored answer without asking the object store again, even when it is down now
		h.mats.err = ErrMaterialsUnavailable
		calls := len(h.mats.calls)
		for i := 0; i < 3; i++ {
			again := h.submit(taker, key, id, validSubmission())
			require.Equal(t, http.StatusOK, again.Code, again.Body.String())
			assert.JSONEq(t, first.Body.String(), again.Body.String())
			assert.Equal(t, "true", again.Header().Get(idempotency.HeaderReplayed))
		}
		assert.Len(t, h.mats.calls, calls, "replay does not verify materials again")
		assert.Equal(t, after, h.subSnap(id, poster, taker), "replay changes nothing (redis=%v)", withRedis)
		assert.EqualValues(t, 1, after.submissions)
		h.requireSubmitRefused(h.submit(taker, newKey(), id, validSubmission()), http.StatusConflict, oapi.ILLEGALSTATETRANSITION, id, poster, taker, after)
	}
}

// Every status but in_progress → 409 ILLEGAL_STATE_TRANSITION for the taker, nothing written. in_progress with
// submission_count already at bounty.max_submissions (3) → 409 too.
func TestFR_BT_4_SubmitIllegalStates_Integration(t *testing.T) {
	h := newHarness(t)
	for _, st := range []Status{StatusAIPrecheck, StatusPendingAcceptance, StatusRejected, StatusArbitrating} {
		poster, taker, id := h.inProgress(10)
		_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET status=$2 WHERE id=$1`, id, string(st))
		require.NoError(t, err)
		before := h.subSnap(id, poster, taker)
		h.requireSubmitRefused(h.submit(taker, newKey(), id, validSubmission()), http.StatusConflict, oapi.ILLEGALSTATETRANSITION, id, poster, taker, before)
	}
	for _, st := range []Status{StatusCompleted, StatusRefunded} {
		poster, taker, id := h.inProgress(10)
		_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET status=$2, hold_state='released' WHERE id=$1`, id, string(st))
		require.NoError(t, err)
		before := h.subSnap(id, poster, taker)
		h.requireSubmitRefused(h.submit(taker, newKey(), id, validSubmission()), http.StatusConflict, oapi.ILLEGALSTATETRANSITION, id, poster, taker, before)
	}

	poster, taker, id := h.inProgress(10)
	_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET submission_count=3 WHERE id=$1`, id)
	require.NoError(t, err)
	before := h.subSnap(id, poster, taker)
	h.requireSubmitRefused(h.submit(taker, newKey(), id, validSubmission()), http.StatusConflict, oapi.ILLEGALSTATETRANSITION, id, poster, taker, before)
}

// After a pre-check return (B7, driven here by the transition function), the next submission is seq 2 and the
// count follows; the first row stays.
func TestFR_BT_4_ResubmitAfterReturn_Integration(t *testing.T) {
	h := newHarness(t)
	_, taker, id := h.inProgress(10)
	require.Equal(t, http.StatusOK, h.submit(taker, newKey(), id, validSubmission()).Code)
	require.NoError(t, h.applyIn(h.svc, id, TrigPrecheckFailed, nil))
	w := h.submit(taker, newKey(), id, validSubmission())
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, int64(2), h.count(`SELECT submission_count FROM bounties WHERE id=$1`, id))
	assert.Equal(t, int64(2), h.count(`SELECT count(*) FROM bounty_submissions WHERE bounty_id=$1`, id))
	assert.Equal(t, int64(2), h.count(`SELECT max(seq) FROM bounty_submissions WHERE bounty_id=$1`, id))
	assert.Equal(t, int64(2), h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id=$1 AND event_type=$2`, id, EventSubmitted))
}

// 10 concurrent submits by the taker with different keys: exactly one 200, nine 409, one submission row.
func TestFR_BT_4_SubmitConcurrent_Integration(t *testing.T) {
	h := newHarness(t)
	_, taker, id := h.inProgress(10)
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := h.submit(taker, newKey(), id, validSubmission())
			mu.Lock()
			codes[w.Code]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	assert.Equal(t, map[int]int{http.StatusOK: 1, http.StatusConflict: 9}, codes)
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_submissions WHERE bounty_id=$1`, id))
	assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1 AND reason='submitted'`, id))
}

// AGENTS.md §8: 12 concurrent submits on a pool of 2 connections all finish (the limit is read before the
// transaction), while a deadline scan runs on the same pool.
func TestFR_BT_4_SubmitPoolBound_Integration(t *testing.T) {
	h := buildHarnessPool(t, true, 2)
	// Bounties published under a clock 60 days back are long past their deadline under the real clock: the scan
	// below has real work to do while the submits run.
	h.clk.Set(pastBase())
	var due []string
	for i := 0; i < 4; i++ {
		_, id := h.openBounty(10)
		due = append(due, id)
	}
	h.clk.Set(time.Now().UTC().Truncate(time.Second))
	type job struct{ taker, id string }
	var jobs []job
	for i := 0; i < 12; i++ {
		_, taker, id := h.inProgress(10)
		jobs = append(jobs, job{taker, id})
	}
	// The module's params reader is fresh and nothing has read bounty.max_submissions yet: the first submits miss
	// the cache and query the pool, before their transaction opens.

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for _, j := range jobs {
		wg.Add(1)
		go func(j job) {
			defer wg.Done()
			w := h.call(ctx, http.MethodPost, submitPath(j.id), j.taker, newKey(), validSubmission())
			mu.Lock()
			codes[w.Code]++
			mu.Unlock()
		}(j)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := h.svc.ExpireDeadlines(ctx, h.pool, 5)
		assert.NoError(t, err)
	}()
	wg.Wait()
	require.Equal(t, map[int]int{http.StatusOK: 12}, codes, "pool exhausted: requests starved for 30 s")
	for _, id := range due {
		assert.Equal(t, "refunded", h.count2status(id), "the scan ran on the same 2-connection pool")
	}
}
