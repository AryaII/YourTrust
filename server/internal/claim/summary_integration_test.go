//go:build integration

package claim

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// complete applies p on its own transaction, as the worker does (without the processed_events row).
func (h *harness) complete(p SummaryCompleted) string {
	h.t.Helper()
	var res string
	require.NoError(h.t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		var err error
		res, err = (&SummaryResults{Clock: h.clk}).Completed(context.Background(), tx, p)
		return err
	}))
	return res
}

// fail applies an ai.task_failed of a summary task on its own transaction.
func (h *harness) fail(taskID, code string) string {
	h.t.Helper()
	var res string
	require.NoError(h.t, db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		var err error
		res, err = (&SummaryResults{Clock: h.clk}).Failed(context.Background(), tx, taskID, code)
		return err
	}))
	return res
}

// taskRow returns status and error_code of a task.
func (h *harness) taskRow(taskID any) (status, code string) {
	h.t.Helper()
	var c *string
	require.NoError(h.t, h.pool.QueryRow(context.Background(),
		`SELECT status, error_code FROM ai_summary_tasks WHERE task_id = $1`, taskID).Scan(&status, &c))
	if c != nil {
		code = *c
	}
	return status, code
}

// addEvidence inserts one evidence item directly (createEvidence has its own tests) and returns its id.
func (h *harness) addEvidence(claimID, author, stance, body, status string) string {
	h.t.Helper()
	id := ids.NewULID()
	link := "https://example.com/" + id
	_, err := h.pool.Exec(context.Background(), `INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, id, claimID, author, stance, body, link, status)
	require.NoError(h.t, err)
	return id
}

func (h *harness) summary(token, claimID string) *httptest.ResponseRecorder {
	return h.get(token, "/api/v1/claims/"+claimID+"/ai-summary")
}

// summaryTasks returns the ai.summary_requested payloads of claimID, oldest first.
func (h *harness) summaryTasks(claimID string) []map[string]any {
	var out []map[string]any
	for _, r := range h.outbox(claimID) {
		if r.Type == EventSummaryRequested {
			out = append(out, r.Payload)
		}
	}
	return out
}

func (h *harness) currentHash(claimID string) string {
	snap, err := NewService(Deps{Pool: h.pool, Clock: h.clk}).EvidenceSnapshot(context.Background(), claimID)
	require.NoError(h.t, err)
	return snap.EvidenceHash
}

// require503 checks E57's answer while a summary is being made: 503 AI_UNAVAILABLE, Retry-After 10, no summary.
func require503(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	require503After(t, w, SummaryRetryAfter)
}

// require503After is E57's answer with Retry-After = secs.
func require503After(t *testing.T, w *httptest.ResponseRecorder, secs int) {
	t.Helper()
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Equal(t, string(oapi.AIUNAVAILABLE), errorOf(t, w).Code)
	require.Equal(t, strconv.Itoa(secs), w.Header().Get("Retry-After"))
	require.NotContains(t, w.Body.String(), `"summary"`)
}

func completed(task map[string]any, summary string) SummaryCompleted {
	return SummaryCompleted{TaskID: task["task_id"].(string), ClaimID: task["claim_id"].(string),
		EvidenceHash: task["evidence_hash"].(string), Summary: summary, Model: "qwen-flash", TokensIn: 10, TokensOut: 20}
}

// TestFR_PL_3_E58_VoteRequired_Integration: before a credibility vote the endpoint answers 403
// VOTE_REQUIRED_FOR_SUMMARY with no summary content (E58), and asks for nothing; a like is not a vote for this rule;
// a guest gets 401. ai_summary_available says the same on getClaim.
func TestFR_PL_3_E58_VoteRequired_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	creator, stranger, liker := h.user(), h.user(), h.user()
	c := testenv.NewClaim(t, h.pool, creator, false)
	h.vote(c.ID, liker, "like", "like")

	require.Equal(t, http.StatusUnauthorized, h.summary("", c.ID).Code)
	for name, u := range map[string]string{"no vote": stranger, "like only": liker} {
		w := h.summary(u, c.ID)
		require.Equal(t, http.StatusForbidden, w.Code, name)
		e := errorOf(t, w)
		require.Equal(t, string(oapi.VOTEREQUIREDFORSUMMARY), e.Code, name)
		require.Equal(t, "投票后才能查看 AI 总结", e.Message)
		require.False(t, h.detail(u, c.ID).AiSummaryAvailable, name)
	}
	require.False(t, h.detail("", c.ID).AiSummaryAvailable, "guest")
	require.Empty(t, h.summaryTasks(c.ID), "a 403 asks for nothing")

	voter := h.user()
	h.vote(c.ID, voter, "credibility", "not_credible")
	require.True(t, h.detail(voter, c.ID).AiSummaryAvailable)
	require.True(t, h.detail(creator, c.ID).AiSummaryAvailable, "CI-C-003 (3): the creator may see it")
	require503(t, h.summary(voter, c.ID))
	require503(t, h.summary(creator, c.ID))

	require.Equal(t, http.StatusNotFound, h.summary(voter, ids.NewULID()).Code)
	require.Equal(t, http.StatusNotFound, h.summary(voter, "not-a-ulid").Code)
}

// TestFR_PL_3_FoldedClaim_Integration: a folded claim is visible only to its creator (404 for everyone else, as on
// getClaim); the creator may still read its summary.
func TestFR_PL_3_FoldedClaim_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	creator, voter := h.user(), h.user()
	c := testenv.NewClaim(t, h.pool, creator, true)
	h.vote(c.ID, voter, "credibility", "credible")
	require.Equal(t, http.StatusNotFound, h.summary(voter, c.ID).Code)
	require503(t, h.summary(creator, c.ID))
}

// TestFR_PL_3_E57_RequestOnce_Integration: with no summary of the current evidence the voter gets 503 AI_UNAVAILABLE
// with Retry-After 10 (E57, CI-B-013 (2)), and exactly one ai.summary_requested is written, carrying the claim's
// current evidence_hash, in the same transaction as its pending ai_summary_tasks row; reading again while it is in
// flight asks nothing more.
func TestFR_PL_3_E57_RequestOnce_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	creator, voter := h.user(), h.user()
	c := testenv.NewClaim(t, h.pool, creator, false)
	h.addEvidence(c.ID, creator, "support", "官方通报原文", "active")
	h.vote(c.ID, voter, "credibility", "credible")

	require503(t, h.summary(voter, c.ID))
	h.clk.Advance(SummaryTaskTimeout - time.Second)
	require503(t, h.summary(voter, c.ID))
	tasks := h.summaryTasks(c.ID)
	require.Len(t, tasks, 1)
	require.Len(t, tasks[0], 3, "payload has exactly task_id, claim_id, evidence_hash (additionalProperties: false)")
	require.True(t, ids.ValidULID(tasks[0]["task_id"].(string)))
	require.Equal(t, c.ID, tasks[0]["claim_id"])
	require.Equal(t, h.currentHash(c.ID), tasks[0]["evidence_hash"])
	status, _ := h.taskRow(tasks[0]["task_id"])
	require.Equal(t, taskPending, status)

	var aggType, topic, key string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT payload->>'aggregate_type', topic, partition_key
		FROM outbox_events WHERE aggregate_id = $1 AND event_type = $2`, c.ID, EventSummaryRequested).Scan(&aggType, &topic, &key))
	require.Equal(t, []string{"claim", TopicAITasks, c.ID}, []string{aggType, topic, key})
}

// TestFR_PL_3_ConcurrentReaders_OneTask_Integration: 12 voters reading at once on a pool of 2 connections all get an
// answer (no pool deadlock, AGENTS.md §8) and exactly one task is asked for (uq_ai_summary_tasks_live). The same
// holds when the pending task has timed out: exactly one reader closes it and asks again.
func TestFR_PL_3_ConcurrentReaders_OneTask_Integration(t *testing.T) {
	h := newHarness(t, 2, nil)
	creator := h.user()
	c := testenv.NewClaim(t, h.pool, creator, false)
	h.addEvidence(c.ID, creator, "refute", "辟谣文章", "active")
	voters := make([]string, 12)
	for i := range voters {
		voters[i] = h.user()
		h.vote(c.ID, voters[i], "credibility", "credible")
	}
	readAll := func() {
		var wg sync.WaitGroup
		codes := make([]int, len(voters))
		for i, u := range voters {
			wg.Add(1)
			go func() {
				defer wg.Done()
				codes[i] = h.summary(u, c.ID).Code
			}()
		}
		wg.Wait()
		for _, code := range codes {
			require.Equal(t, http.StatusServiceUnavailable, code)
		}
	}
	readAll()
	require.Len(t, h.summaryTasks(c.ID), 1)

	h.clk.Advance(SummaryTaskTimeout)
	readAll()
	tasks := h.summaryTasks(c.ID)
	require.Len(t, tasks, 2, "the timed-out task is replaced once")
	status, code := h.taskRow(tasks[0]["task_id"])
	require.Equal(t, []string{taskFailed, CodeTimedOut}, []string{status, code})
	status, _ = h.taskRow(tasks[1]["task_id"])
	require.Equal(t, taskPending, status)
}

// TestFR_PL_3_CompletedServed_Integration: the result of the task in flight is stored and served to voters and the
// creator (AiSummary schema, evidence_count of the hashed set, tokens kept). A redelivery, and a failure after it,
// change nothing: one terminal result per task_id (CI-D-001 (5)).
func TestFR_PL_3_CompletedServed_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	creator, voter := h.user(), h.user()
	c := testenv.NewClaim(t, h.pool, creator, false)
	h.addEvidence(c.ID, creator, "support", "一", "active")
	h.addEvidence(c.ID, voter, "refute", "二", "active")
	h.addEvidence(c.ID, voter, "refute", "被折叠的", "folded")
	h.vote(c.ID, voter, "credibility", "credible")
	require503(t, h.summary(voter, c.ID))
	task := h.summaryTasks(c.ID)[0]

	require.Equal(t, ResultApplied, h.complete(completed(task, "支持方提到一；反对方提到二。")))
	for _, u := range []string{voter, creator} {
		w := h.summary(u, c.ID)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		schemaCheck(t, "AiSummary", w.Body.Bytes())
		var s oapi.AiSummary
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &s))
		require.Equal(t, oapi.AiSummary{ClaimId: c.ID, Summary: "支持方提到一；反对方提到二。", Model: "qwen-flash",
			EvidenceCount: 2, GeneratedAt: h.clk.Now().UTC().Truncate(time.Millisecond)}, s)
		require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	}
	var tin, tout int
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT tokens_in, tokens_out FROM ai_summary_tasks
		WHERE task_id = $1`, task["task_id"]).Scan(&tin, &tout))
	require.Equal(t, []int{10, 20}, []int{tin, tout}, "CI-B-013 (5)")

	require.Equal(t, ResultDuplicate, h.complete(completed(task, "重放的另一段文字")))
	require.Equal(t, ResultDuplicate, h.fail(task["task_id"].(string), "MODEL_UNAVAILABLE"))
	h.clk.Advance(SummaryTaskTimeout + SummaryFailedWait)
	w := h.summary(voter, c.ID)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), "支持方提到一")
	require.Len(t, h.summaryTasks(c.ID), 1, "a served summary asks for nothing, however old")
}

// TestFR_PL_3_StaleResults_Integration: a result for a hash that is no longer the claim's is not stored, and the next
// reader asks for the new hash; a result of a task that was never sent, or sent for another claim, is ignored.
func TestFR_PL_3_StaleResults_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	creator, voter := h.user(), h.user()
	c := testenv.NewClaim(t, h.pool, creator, false)
	h.vote(c.ID, voter, "credibility", "credible")
	require503(t, h.summary(voter, c.ID))
	old := h.summaryTasks(c.ID)[0]
	require.Equal(t, EvidenceHash(nil), old["evidence_hash"], "no evidence: the hash of the empty string")

	h.addEvidence(c.ID, voter, "support", "新证据", "active")
	require.Equal(t, ResultStale, h.complete(completed(old, "旧证据的总结")))
	status, code := h.taskRow(old["task_id"])
	require.Equal(t, []string{taskFailed, CodeStale}, []string{status, code})
	require503(t, h.summary(voter, c.ID))
	tasks := h.summaryTasks(c.ID)
	require.Len(t, tasks, 2)
	require.Equal(t, h.currentHash(c.ID), tasks[1]["evidence_hash"])
	require.NotEqual(t, old["evidence_hash"], tasks[1]["evidence_hash"])

	require.Equal(t, ResultDuplicate, h.complete(completed(old, "旧证据的总结")), "the old task already ended (stale)")
	never := completed(tasks[1], "伪造的")
	never.TaskID = ids.NewULID()
	require.Equal(t, ResultUnknown, h.complete(never))
	other := completed(tasks[1], "别的说法")
	other.ClaimID = testenv.NewClaim(t, h.pool, creator, false).ID
	require.Equal(t, ResultUnknown, h.complete(other), "a task of another claim")
	require.Equal(t, ResultUnknown, h.fail(ids.NewULID(), "INTERNAL"))

	// An echoed hash that differs from the task's is never stored, even if it equals the current one.
	odd := completed(tasks[1], "错位的")
	odd.EvidenceHash = EvidenceHash([]SnapshotItem{{EvidenceID: "x", Stance: "support", Body: "y"}})
	require.Equal(t, ResultStale, h.complete(odd))
	require503(t, h.summary(voter, c.ID))
	require.Len(t, h.summaryTasks(c.ID), 3, "a stale end asks again at once")
}

// TestFR_PL_3_NewEvidenceHidesSummary_Integration: a stored summary is served only while the claim's evidence still
// has its hash. New evidence hides it at once and asks for a new one; folding evidence counts too, while a vote or a
// comment does not change the hash. When the evidence returns to a hash that has a summary, it is served again.
func TestFR_PL_3_NewEvidenceHidesSummary_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	creator, voter := h.user(), h.user()
	c := testenv.NewClaim(t, h.pool, creator, false)
	first := h.addEvidence(c.ID, creator, "support", "一", "active")
	h.vote(c.ID, voter, "credibility", "credible")
	require503(t, h.summary(voter, c.ID))
	require.Equal(t, ResultApplied, h.complete(completed(h.summaryTasks(c.ID)[0], "总结一")))
	h.vote(c.ID, h.user(), "credibility", "not_credible")
	require.Equal(t, http.StatusOK, h.summary(voter, c.ID).Code, "votes do not change the evidence hash")

	ctx := context.Background()
	_, err := h.pool.Exec(ctx, `UPDATE evidences SET status = 'folded' WHERE id = $1`, first)
	require.NoError(t, err)
	require503(t, h.summary(voter, c.ID))
	tasks := h.summaryTasks(c.ID)
	require.Len(t, tasks, 2)
	require.Equal(t, EvidenceHash(nil), tasks[1]["evidence_hash"])

	_, err = h.pool.Exec(ctx, `UPDATE evidences SET status = 'active' WHERE id = $1`, first)
	require.NoError(t, err)
	w := h.summary(voter, c.ID)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), "总结一")
}

// TestFR_PL_3_LateResult_Integration: a pending task that gets no result within SummaryTaskTimeout is closed as
// TIMED_OUT by the next reader, who asks again. A late result of the timed-out task is still stored when its hash is
// current and no summary of it exists (a backlog must not drop every result); the newer task is then SUPERSEDED. It
// is ignored when a summary of the hash already exists, when its hash is old, and after ai-service's own failure.
func TestFR_PL_3_LateResult_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	creator, voter := h.user(), h.user()

	// Late but current: stored; the newer pending task of the same hash is superseded.
	c := testenv.NewClaim(t, h.pool, creator, false)
	h.vote(c.ID, voter, "credibility", "credible")
	require503(t, h.summary(voter, c.ID))
	h.clk.Advance(SummaryTaskTimeout)
	require503(t, h.summary(voter, c.ID))
	tasks := h.summaryTasks(c.ID)
	require.Len(t, tasks, 2)
	first, second := tasks[0], tasks[1]
	require.Equal(t, ResultApplied, h.complete(completed(first, "迟到但仍是当前哈希")))
	status, code := h.taskRow(second["task_id"])
	require.Equal(t, []string{taskFailed, CodeSuperseded}, []string{status, code})
	w := h.summary(voter, c.ID)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), "迟到但仍是当前哈希")
	require.Equal(t, ResultDuplicate, h.complete(completed(first, "重放")), "the late task is ended now")
	require.Equal(t, ResultDuplicate, h.complete(completed(second, "第二个任务")), "superseded")

	// The newer task answered first: the late result of the timed-out one is not needed.
	c2 := testenv.NewClaim(t, h.pool, creator, false)
	h.vote(c2.ID, voter, "credibility", "credible")
	require503(t, h.summary(voter, c2.ID))
	h.clk.Advance(SummaryTaskTimeout)
	require503(t, h.summary(voter, c2.ID))
	tasks = h.summaryTasks(c2.ID)
	require.Equal(t, ResultApplied, h.complete(completed(tasks[1], "第二个先到")))
	require.Equal(t, ResultDuplicate, h.complete(completed(tasks[0], "第一个迟到")))
	require.Contains(t, h.summary(voter, c2.ID).Body.String(), "第二个先到")

	// ai-service's failure of a timed-out task is its terminal result; nothing of it is stored afterwards.
	c3 := testenv.NewClaim(t, h.pool, creator, false)
	h.vote(c3.ID, voter, "credibility", "credible")
	require503(t, h.summary(voter, c3.ID))
	h.clk.Advance(SummaryTaskTimeout)
	require503(t, h.summary(voter, c3.ID))
	task := h.summaryTasks(c3.ID)[0]
	require.Equal(t, ResultFailed, h.fail(task["task_id"].(string), ""), "an empty error_code is a valid failure")
	require.Equal(t, ResultDuplicate, h.complete(completed(task, "失败之后又到的结果")), "one terminal result per task_id")
	require.Equal(t, ResultDuplicate, h.fail(task["task_id"].(string), "INTERNAL"))

	// Late with an old hash: stale.
	c4 := testenv.NewClaim(t, h.pool, creator, false)
	h.vote(c4.ID, voter, "credibility", "credible")
	require503(t, h.summary(voter, c4.ID))
	old := h.summaryTasks(c4.ID)[0]
	h.clk.Advance(SummaryTaskTimeout)
	h.addEvidence(c4.ID, voter, "support", "新证据", "active")
	require503(t, h.summary(voter, c4.ID))
	require.Equal(t, ResultStale, h.complete(completed(old, "旧哈希")))
	require503(t, h.summary(voter, c4.ID))
}

// TestFR_PL_3_ConcurrentResults_Integration: the late result of a timed-out task and the result of the newer task of
// the same hash, applied at once on a pool of 2: exactly one is stored, the other is a duplicate.
func TestFR_PL_3_ConcurrentResults_Integration(t *testing.T) {
	h := newHarness(t, 2, nil)
	creator, voter := h.user(), h.user()
	for range 5 {
		c := testenv.NewClaim(t, h.pool, creator, false)
		h.vote(c.ID, voter, "credibility", "credible")
		require503(t, h.summary(voter, c.ID))
		h.clk.Advance(SummaryTaskTimeout)
		require503(t, h.summary(voter, c.ID))
		tasks := h.summaryTasks(c.ID)
		require.Len(t, tasks, 2)
		res := make([]string, 2)
		var wg sync.WaitGroup
		for i, task := range tasks {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res[i] = h.complete(completed(task, "并发"))
			}()
		}
		wg.Wait()
		require.ElementsMatch(t, []string{ResultApplied, ResultDuplicate}, res)
		var done int
		require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT count(*) FROM ai_summary_tasks
			WHERE claim_id = $1 AND status = 'done'`, c.ID).Scan(&done))
		require.Equal(t, 1, done)
	}
}

// TestFR_PL_3_TaskFailed_Integration: a failed task ends; readers get 503 with Retry-After = the seconds left of the
// wait, and the same evidence is not sent again before it: SummaryRetryWait after a retryable code, SummaryFailedWait
// after any other. New evidence asks at once.
func TestFR_PL_3_TaskFailed_Integration(t *testing.T) {
	for code, wait := range map[string]time.Duration{"MODEL_UNAVAILABLE": SummaryRetryWait, "INVALID_OUTPUT": SummaryFailedWait} {
		h := newHarness(t, 0, nil)
		creator, voter := h.user(), h.user()
		c := testenv.NewClaim(t, h.pool, creator, false)
		h.vote(c.ID, voter, "credibility", "credible")
		require503(t, h.summary(voter, c.ID))
		task := h.summaryTasks(c.ID)[0]

		require.Equal(t, ResultFailed, h.fail(task["task_id"].(string), code), code)
		require.Equal(t, ResultDuplicate, h.complete(completed(task, "失败后才到的结果")), "one terminal result per task")
		require503After(t, h.summary(voter, c.ID), int(wait.Seconds()))
		h.clk.Advance(wait - time.Second)
		require503After(t, h.summary(voter, c.ID), 1)
		require.Len(t, h.summaryTasks(c.ID), 1, "%s: the same hash is not asked again during the wait", code)
		h.clk.Advance(time.Second)
		require503(t, h.summary(voter, c.ID))
		require.Len(t, h.summaryTasks(c.ID), 2, "%s: asked again after the wait", code)

		require.Equal(t, ResultFailed, h.fail(h.summaryTasks(c.ID)[1]["task_id"].(string), code))
		h.addEvidence(c.ID, creator, "refute", "新证据", "active")
		require503(t, h.summary(voter, c.ID))
		require.Len(t, h.summaryTasks(c.ID), 3, "%s: new evidence: asked at once", code)
	}
}

// TestFR_PL_3_E57_NoRedisNeeded_Integration: the summary store is PostgreSQL (CI-B-013 (1)), so with no Redis
// configured, or Redis not answering, a voter still gets the request (503) and then the summary; E58 still holds.
func TestFR_PL_3_E57_NoRedisNeeded_Integration(t *testing.T) {
	pool := testenv.PG(t)
	down := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 50 * time.Millisecond})
	t.Cleanup(func() { _ = down.Close() })
	for name, rdb := range map[string]*goredis.Client{"nil": nil, "down": down} {
		creator, voter := testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human")
		stranger := testenv.NewUser(t, pool, "human")
		c := testenv.NewClaim(t, pool, creator, false)
		_, err := pool.Exec(context.Background(), `INSERT INTO votes (id, claim_id, user_id, kind, value) VALUES ($1, $2, $3, 'credibility', 'credible')`,
			ids.NewULID(), c.ID, voter)
		require.NoError(t, err)
		log := logging.NewTo(io.Discard, "api-server", "error")
		clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
		d := Deps{Pool: pool, Redis: rdb, Clock: clk, Gates: authtest.Gates(&authtest.Accounts{}), Log: log,
			Users: account.Directory{}, Votes: votesAdapter{}}
		e := httpx.NewEngine(log)
		httpx.Mount(e, []httpx.Module{Module(d)})
		h := &harness{t: t, pool: pool, e: e, clk: clk}
		start := time.Now()
		require503(t, h.summary(voter, c.ID))
		require.Less(t, time.Since(start), 2*time.Second, name)
		require.Equal(t, http.StatusForbidden, h.summary(stranger, c.ID).Code, name)
		require.True(t, h.detail(voter, c.ID).AiSummaryAvailable, name)
		tasks := h.summaryTasks(c.ID)
		require.Len(t, tasks, 1, name)
		require.Equal(t, ResultApplied, h.complete(completed(tasks[0], "没有 Redis 也能存")), name)
		require.Equal(t, http.StatusOK, h.summary(voter, c.ID).Code, name)
	}
}

// liveRows counts the rows of claimID that have not failed, and the done ones.
func (h *harness) liveRows(claimID string) (live, done int) {
	h.t.Helper()
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT count(*) FILTER (WHERE status <> 'failed'),
		count(*) FILTER (WHERE status = 'done') FROM ai_summary_tasks WHERE claim_id = $1`, claimID).Scan(&live, &done))
	return live, done
}

// TestFR_PL_3_ReaderAndLateResult_Integration (review 3): 12 readers close a timed-out task and ask again while that
// task's late result arrives, on a pool of 2, in 5 rounds. Whatever the order, nobody gets a 500, the late result is
// stored, at most one row of the claim is live, and the summary is served afterwards.
func TestFR_PL_3_ReaderAndLateResult_Integration(t *testing.T) {
	h := newHarness(t, 2, nil)
	creator := h.user()
	voters := make([]string, 12)
	for i := range voters {
		voters[i] = h.user()
	}
	for range 5 {
		c := testenv.NewClaim(t, h.pool, creator, false)
		for _, u := range voters {
			h.vote(c.ID, u, "credibility", "credible")
		}
		require503(t, h.summary(voters[0], c.ID))
		late := h.summaryTasks(c.ID)[0]
		h.clk.Advance(SummaryTaskTimeout)
		var wg sync.WaitGroup
		codes := make([]int, len(voters))
		var res string
		wg.Add(1)
		go func() {
			defer wg.Done()
			res = h.complete(completed(late, "迟到的结果"))
		}()
		for i, u := range voters {
			wg.Add(1)
			go func() {
				defer wg.Done()
				codes[i] = h.summary(u, c.ID).Code
			}()
		}
		wg.Wait()
		require.Equal(t, ResultApplied, res)
		for _, code := range codes {
			require.Contains(t, []int{http.StatusOK, http.StatusServiceUnavailable}, code)
		}
		live, done := h.liveRows(c.ID)
		require.Equal(t, []int{1, 1}, []int{live, done}, "only the done row is live")
		require.LessOrEqual(t, len(h.summaryTasks(c.ID)), 2, "at most one new task")
		require.Equal(t, http.StatusOK, h.summary(voters[0], c.ID).Code)
	}
}

// TestFR_PL_3_FailureSeenAfterLock_Integration (review 4): a failure that commits after a reader saw a timed-out
// pending task but before it took the lock is seen again under the lock: no new task, Retry-After = the wait left.
func TestFR_PL_3_FailureSeenAfterLock_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	creator, voter := h.user(), h.user()
	c := testenv.NewClaim(t, h.pool, creator, false)
	h.vote(c.ID, voter, "credibility", "credible")
	require503(t, h.summary(voter, c.ID))
	task := h.summaryTasks(c.ID)[0]
	h.clk.Advance(SummaryTaskTimeout)
	// The reader has read "pending, timed out"; now the failure commits, then the reader's transaction runs.
	require.Equal(t, ResultFailed, h.fail(task["task_id"].(string), "INVALID_OUTPUT"))
	svc := NewService(Deps{Pool: h.pool, Clock: h.clk})
	wait, err := svc.requestSummary(context.Background(), c.ID, task["evidence_hash"].(string))
	require.NoError(t, err)
	require.Equal(t, SummaryFailedWait, wait)
	require.Len(t, h.summaryTasks(c.ID), 1, "the failure's wait is kept")
}

// TestFR_PL_3_References_Integration (CI-C-008 (9), migration 0010): the entries of references are checked against
// the claim's active evidence in PostgreSQL. All valid: stored and served as sent. An id of another claim, a folded
// evidence item of this claim, a marker without an entry: the entry is dropped and its marker removed from the text.
// No references at all: every marker is removed and the field is omitted. A summary stored before this change
// (refs = '[]') is served as before. Markers only, all dropped: the task ends as INVALID_OUTPUT.
func TestFR_PL_3_References_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	ctx := context.Background()
	creator, voter := h.user(), h.user()
	otherClaim := testenv.NewClaim(t, h.pool, creator, false)
	foreign := h.addEvidence(otherClaim.ID, creator, "support", "别的说法的证据", "active")

	type ref = SummaryReference
	type want struct {
		text string
		refs []ref // nil: the field is omitted
	}
	for name, tc := range map[string]struct {
		text string
		refs func(a, b, folded string) []ref
		want func(a, b string) want
	}{
		"all valid": {"支持方见[1]，反对方见[2]。",
			func(a, b, _ string) []ref { return []ref{{N: 1, EvidenceID: a}, {N: 2, EvidenceID: b}} },
			func(a, b string) want { return want{"支持方见[1]，反对方见[2]。", []ref{{1, a}, {2, b}}} }},
		"another claim's id": {"支持方见[1]，反对方见[2]。",
			func(a, _, _ string) []ref { return []ref{{N: 1, EvidenceID: a}, {N: 2, EvidenceID: foreign}} },
			func(a, _ string) want { return want{"支持方见[1]，反对方见。", []ref{{1, a}}} }},
		"folded evidence": {"支持方见[1]，另见[2]。",
			func(a, _, folded string) []ref { return []ref{{N: 1, EvidenceID: a}, {N: 2, EvidenceID: folded}} },
			func(a, _ string) want { return want{"支持方见[1]，另见。", []ref{{1, a}}} }},
		"marker without entry": {"支持方见[1]，反对方见[2][3]。",
			func(a, b, _ string) []ref { return []ref{{N: 1, EvidenceID: a}, {N: 2, EvidenceID: b}} },
			func(a, b string) want { return want{"支持方见[1]，反对方见[2]。", []ref{{1, a}, {2, b}}} }},
		"no references": {"支持方见[1]，反对方见[2]。",
			func(_, _, _ string) []ref { return nil },
			func(_, _ string) want { return want{"支持方见，反对方见。", nil} }},
	} {
		c := testenv.NewClaim(t, h.pool, creator, false)
		a := h.addEvidence(c.ID, creator, "support", "支持", "active")
		b := h.addEvidence(c.ID, voter, "refute", "反对", "active")
		folded := h.addEvidence(c.ID, voter, "refute", "已折叠", "folded")
		h.vote(c.ID, voter, "credibility", "partly_credible")
		require503(t, h.summary(voter, c.ID))
		task := h.summaryTasks(c.ID)[0]
		p := completed(task, tc.text)
		p.References = tc.refs(a, b, folded)
		require.Equal(t, ResultApplied, h.complete(p), name)

		w := h.summary(voter, c.ID)
		require.Equal(t, http.StatusOK, w.Code, name+": "+w.Body.String())
		schemaCheck(t, "AiSummary", w.Body.Bytes())
		var s oapi.AiSummary
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &s))
		exp := tc.want(a, b)
		require.Equal(t, exp.text, s.Summary, name)
		require.Equal(t, 2, s.EvidenceCount, name)
		if exp.refs == nil {
			require.Nil(t, s.References, name)
			require.NotContains(t, w.Body.String(), `"references"`, name+": omitted when empty")
		} else {
			got := make([]ref, 0)
			for _, r := range *s.References {
				got = append(got, ref{N: r.N, EvidenceID: r.EvidenceId})
			}
			require.Equal(t, exp.refs, got, name)
		}
		var stored string
		require.NoError(t, h.pool.QueryRow(ctx, `SELECT refs::text FROM ai_summary_tasks WHERE task_id = $1`,
			task["task_id"]).Scan(&stored))
		wantStored := "[]"
		if exp.refs != nil {
			raw, err := json.Marshal(exp.refs)
			require.NoError(t, err)
			wantStored = string(raw)
		}
		require.JSONEq(t, wantStored, stored, name+": stored as [{n, evidence_id}] ordered by n")
	}

	t.Run("stored before migration 0010", func(t *testing.T) {
		c := testenv.NewClaim(t, h.pool, creator, false)
		h.addEvidence(c.ID, creator, "support", "支持", "active")
		h.vote(c.ID, voter, "credibility", "credible")
		require503(t, h.summary(voter, c.ID))
		task := h.summaryTasks(c.ID)[0]
		// Written as the code before this change wrote it: no refs column in the UPDATE, so the default '[]'.
		_, err := h.pool.Exec(ctx, `UPDATE ai_summary_tasks SET status = 'done', summary = '旧的总结', model = 'm',
			evidence_count = 1, finished_at = $2 WHERE task_id = $1`, task["task_id"], h.clk.Now().UTC())
		require.NoError(t, err)
		w := h.summary(voter, c.ID)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		schemaCheck(t, "AiSummary", w.Body.Bytes())
		require.Contains(t, w.Body.String(), "旧的总结")
		require.NotContains(t, w.Body.String(), `"references"`)
	})

	t.Run("markers only, all dropped", func(t *testing.T) {
		c := testenv.NewClaim(t, h.pool, creator, false)
		h.addEvidence(c.ID, creator, "support", "支持", "active")
		h.vote(c.ID, voter, "credibility", "credible")
		require503(t, h.summary(voter, c.ID))
		task := h.summaryTasks(c.ID)[0]
		p := completed(task, " [1][2] ")
		p.References = []SummaryReference{{N: 1, EvidenceID: foreign}}
		require.Equal(t, ResultFailed, h.complete(p))
		status, code := h.taskRow(task["task_id"])
		require.Equal(t, []string{taskFailed, CodeEmptySummary}, []string{status, code})
		require503After(t, h.summary(voter, c.ID), int(SummaryFailedWait.Seconds()))
	})
}

// TestFR_PL_3_EmptySummary_Integration (review 5, CI-B-014): an empty or blank summary is never served as 200; the
// task ends as INVALID_OUTPUT and the same evidence waits SummaryFailedWait.
func TestFR_PL_3_EmptySummary_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	creator, voter := h.user(), h.user()
	for _, text := range []string{"", " \n\t"} {
		c := testenv.NewClaim(t, h.pool, creator, false)
		h.vote(c.ID, voter, "credibility", "credible")
		require503(t, h.summary(voter, c.ID))
		task := h.summaryTasks(c.ID)[0]
		require.Equal(t, ResultFailed, h.complete(completed(task, text)))
		status, code := h.taskRow(task["task_id"])
		require.Equal(t, []string{taskFailed, "INVALID_OUTPUT"}, []string{status, code})
		require503After(t, h.summary(voter, c.ID), int(SummaryFailedWait.Seconds()))
		require.Equal(t, ResultDuplicate, h.complete(completed(task, "之后的结果")))
	}
}
