//go:build integration

package claim

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// needSummaryRedis skips a test that needs the namespace's Redis (the summary store) when YT_TEST_REDIS_ADDR is unset.
func needSummaryRedis(t *testing.T, h *harness) {
	t.Helper()
	if h.pages.Redis == nil {
		t.Skip("YT_TEST_REDIS_ADDR not set")
	}
}

func (h *harness) results() *SummaryResults {
	return &SummaryResults{Pool: h.pool, Redis: h.pages.Redis, NS: h.pages.NS, Clock: h.clk}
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

// require503 checks E57's answer: 503 AI_UNAVAILABLE with Retry-After and no summary.
func require503(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Equal(t, string(oapi.AIUNAVAILABLE), errorOf(t, w).Code)
	require.Equal(t, "10", w.Header().Get("Retry-After"))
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
	needSummaryRedis(t, h)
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
	needSummaryRedis(t, h)
	creator, voter := h.user(), h.user()
	c := testenv.NewClaim(t, h.pool, creator, true)
	h.vote(c.ID, voter, "credibility", "credible")
	require.Equal(t, http.StatusNotFound, h.summary(voter, c.ID).Code)
	require503(t, h.summary(creator, c.ID))
}

// TestFR_PL_3_E57_RequestOnce_Integration: with no summary of the current evidence the voter gets 503 AI_UNAVAILABLE
// (E57) and exactly one ai.summary_requested is written, carrying the claim's current evidence_hash; reading again
// while it is in flight asks nothing more.
func TestFR_PL_3_E57_RequestOnce_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	needSummaryRedis(t, h)
	creator, voter := h.user(), h.user()
	c := testenv.NewClaim(t, h.pool, creator, false)
	h.addEvidence(c.ID, creator, "support", "官方通报原文", "active")
	h.vote(c.ID, voter, "credibility", "credible")

	require503(t, h.summary(voter, c.ID))
	require503(t, h.summary(voter, c.ID))
	tasks := h.summaryTasks(c.ID)
	require.Len(t, tasks, 1)
	require.Len(t, tasks[0], 3, "payload has exactly task_id, claim_id, evidence_hash (additionalProperties: false)")
	require.True(t, ids.ValidULID(tasks[0]["task_id"].(string)))
	require.Equal(t, c.ID, tasks[0]["claim_id"])
	require.Equal(t, h.currentHash(c.ID), tasks[0]["evidence_hash"])

	var aggType, topic, key string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT payload->>'aggregate_type', topic, partition_key
		FROM outbox_events WHERE aggregate_id = $1 AND event_type = $2`, c.ID, EventSummaryRequested).Scan(&aggType, &topic, &key))
	require.Equal(t, []string{"claim", TopicAITasks, c.ID}, []string{aggType, topic, key})
}

// TestFR_PL_3_ConcurrentReaders_OneTask_Integration: 12 voters reading at once on a pool of 2 connections all get an
// answer (no pool deadlock, AGENTS.md §8) and exactly one task is asked for.
func TestFR_PL_3_ConcurrentReaders_OneTask_Integration(t *testing.T) {
	h := newHarness(t, 2, nil)
	needSummaryRedis(t, h)
	creator := h.user()
	c := testenv.NewClaim(t, h.pool, creator, false)
	h.addEvidence(c.ID, creator, "refute", "辟谣文章", "active")
	voters := make([]string, 12)
	for i := range voters {
		voters[i] = h.user()
		h.vote(c.ID, voters[i], "credibility", "credible")
	}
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
	require.Len(t, h.summaryTasks(c.ID), 1)
}

// TestFR_PL_3_CompletedServed_Integration: the result of the task in flight is stored and served to voters and the
// creator (AiSummary schema, evidence_count of the hashed set). A redelivery, and a failure after it, change nothing:
// one terminal result per task_id (CI-D-001 (5)).
func TestFR_PL_3_CompletedServed_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	needSummaryRedis(t, h)
	creator, voter := h.user(), h.user()
	c := testenv.NewClaim(t, h.pool, creator, false)
	h.addEvidence(c.ID, creator, "support", "一", "active")
	h.addEvidence(c.ID, voter, "refute", "二", "active")
	h.addEvidence(c.ID, voter, "refute", "被折叠的", "folded")
	h.vote(c.ID, voter, "credibility", "credible")
	require503(t, h.summary(voter, c.ID))
	task := h.summaryTasks(c.ID)[0]
	ctx := context.Background()

	res, err := h.results().Completed(ctx, completed(task, "支持方提到一；反对方提到二。"))
	require.NoError(t, err)
	require.Equal(t, ResultApplied, res)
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

	res, err = h.results().Completed(ctx, completed(task, "重放的另一段文字"))
	require.NoError(t, err)
	require.Equal(t, ResultDuplicate, res)
	res, err = h.results().Failed(ctx, task["task_id"].(string), "MODEL_UNAVAILABLE", true)
	require.NoError(t, err)
	require.Equal(t, ResultDuplicate, res)
	w := h.summary(voter, c.ID)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), "支持方提到一")
	require.Len(t, h.summaryTasks(c.ID), 1, "a served summary asks for nothing")
}

// TestFR_PL_3_StaleResults_Integration: a result for a hash that is no longer the claim's is not stored, and the next
// reader asks for the new hash; a result of a task that is not in flight (replaced, or never sent) is ignored.
func TestFR_PL_3_StaleResults_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	needSummaryRedis(t, h)
	creator, voter := h.user(), h.user()
	c := testenv.NewClaim(t, h.pool, creator, false)
	h.vote(c.ID, voter, "credibility", "credible")
	require503(t, h.summary(voter, c.ID))
	old := h.summaryTasks(c.ID)[0]
	require.Equal(t, EvidenceHash(nil), old["evidence_hash"], "no evidence: the hash of the empty string")
	ctx := context.Background()

	h.addEvidence(c.ID, voter, "support", "新证据", "active")
	res, err := h.results().Completed(ctx, completed(old, "旧证据的总结"))
	require.NoError(t, err)
	require.Equal(t, ResultStale, res)
	require503(t, h.summary(voter, c.ID))
	tasks := h.summaryTasks(c.ID)
	require.Len(t, tasks, 2)
	require.Equal(t, h.currentHash(c.ID), tasks[1]["evidence_hash"])
	require.NotEqual(t, old["evidence_hash"], tasks[1]["evidence_hash"])

	res, err = h.results().Completed(ctx, completed(old, "旧证据的总结"))
	require.NoError(t, err)
	require.Equal(t, ResultDuplicate, res, "the old task already had its terminal result (stale)")
	never := completed(tasks[1], "伪造的")
	never.TaskID = ids.NewULID()
	res, err = h.results().Completed(ctx, never)
	require.NoError(t, err)
	require.Equal(t, ResultUnknown, res)
	res, err = h.results().Failed(ctx, ids.NewULID(), "INTERNAL", false)
	require.NoError(t, err)
	require.Equal(t, ResultUnknown, res)

	// An echoed hash that differs from the task's is never stored, even if it equals the current one.
	odd := completed(tasks[1], "错位的")
	odd.EvidenceHash = EvidenceHash([]SnapshotItem{{EvidenceID: "x", Stance: "support", Body: "y"}})
	res, err = h.results().Completed(ctx, odd)
	require.NoError(t, err)
	require.Equal(t, ResultStale, res)
	require503(t, h.summary(voter, c.ID))
}

// TestFR_PL_3_NewEvidenceHidesSummary_Integration: a stored summary is served only while the claim's evidence still
// has its hash. New evidence hides it at once and asks for a new one; folding evidence counts too, while a vote or a
// comment does not change the hash.
func TestFR_PL_3_NewEvidenceHidesSummary_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	needSummaryRedis(t, h)
	creator, voter := h.user(), h.user()
	c := testenv.NewClaim(t, h.pool, creator, false)
	first := h.addEvidence(c.ID, creator, "support", "一", "active")
	h.vote(c.ID, voter, "credibility", "credible")
	require503(t, h.summary(voter, c.ID))
	_, err := h.results().Completed(context.Background(), completed(h.summaryTasks(c.ID)[0], "总结一"))
	require.NoError(t, err)
	h.vote(c.ID, h.user(), "credibility", "not_credible")
	require.Equal(t, http.StatusOK, h.summary(voter, c.ID).Code, "votes do not change the evidence hash")

	_, err = h.pool.Exec(context.Background(), `UPDATE evidences SET status = 'folded' WHERE id = $1`, first)
	require.NoError(t, err)
	require503(t, h.summary(voter, c.ID))
	tasks := h.summaryTasks(c.ID)
	require.Len(t, tasks, 2)
	require.Equal(t, EvidenceHash(nil), tasks[1]["evidence_hash"])
}

// TestFR_PL_3_LateResult_Integration (review finding 2): a result that arrives after its in-flight record expired
// (a backlog longer than SummaryTaskTTL) or after a newer task replaced it is still stored when its hash is the
// current one and no summary of that hash exists; it is ignored when the task already ended (failed before), when a
// summary of the hash is already stored, and when its hash is old.
func TestFR_PL_3_LateResult_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	needSummaryRedis(t, h)
	ctx := context.Background()
	rdb, n := h.pages.Redis, h.pages.NS
	creator, voter := h.user(), h.user()
	c := testenv.NewClaim(t, h.pool, creator, false)
	h.vote(c.ID, voter, "credibility", "credible")

	// Record expired, then a new task for the same hash was sent; the first task's result arrives late.
	require503(t, h.summary(voter, c.ID))
	first := h.summaryTasks(c.ID)[0]
	require.NoError(t, rdb.Del(ctx, SummaryTaskKey(n, c.ID)).Err())
	require503(t, h.summary(voter, c.ID))
	second := h.summaryTasks(c.ID)[1]
	res, err := h.results().Completed(ctx, completed(first, "迟到但仍是当前哈希"))
	require.NoError(t, err)
	require.Equal(t, ResultApplied, res)
	require.Equal(t, http.StatusOK, h.summary(voter, c.ID).Code)
	res, err = h.results().Completed(ctx, completed(first, "重放"))
	require.NoError(t, err)
	require.Equal(t, ResultDuplicate, res, "the late task is ended now")
	res, err = h.results().Completed(ctx, completed(second, "第二个任务"))
	require.NoError(t, err)
	require.Equal(t, ResultApplied, res, "the pending task of the same hash still ends normally")

	// A task that failed, whose record then expired, never gets a summary stored afterwards.
	c2 := testenv.NewClaim(t, h.pool, creator, false)
	h.vote(c2.ID, voter, "credibility", "credible")
	require503(t, h.summary(voter, c2.ID))
	task := h.summaryTasks(c2.ID)[0]
	res, err = h.results().Failed(ctx, task["task_id"].(string), "", true)
	require.NoError(t, err)
	require.Equal(t, ResultFailed, res, "an empty error_code is a valid failure")
	require.NoError(t, rdb.Del(ctx, SummaryTaskKey(n, c2.ID)).Err())
	res, err = h.results().Completed(ctx, completed(task, "失败之后又到的结果"))
	require.NoError(t, err)
	require.Equal(t, ResultDuplicate, res, "one terminal result per task_id")
	res, err = h.results().Failed(ctx, task["task_id"].(string), "INTERNAL", false)
	require.NoError(t, err)
	require.Equal(t, ResultDuplicate, res)

	// Late with an old hash: ignored.
	c3 := testenv.NewClaim(t, h.pool, creator, false)
	h.vote(c3.ID, voter, "credibility", "credible")
	require503(t, h.summary(voter, c3.ID))
	old := h.summaryTasks(c3.ID)[0]
	require.NoError(t, rdb.Del(ctx, SummaryTaskKey(n, c3.ID)).Err())
	h.addEvidence(c3.ID, voter, "support", "新证据", "active")
	res, err = h.results().Completed(ctx, completed(old, "旧哈希"))
	require.NoError(t, err)
	require.Equal(t, ResultUnknown, res)
	require503(t, h.summary(voter, c3.ID))
}

// TestFR_PL_3_TaskFailed_Integration: a failed task ends its record; readers get 503 and the same evidence is not sent
// again until the record expires (SummaryTaskTTL; SummaryFailedTTL for retryable=false). New evidence asks at once.
func TestFR_PL_3_TaskFailed_Integration(t *testing.T) {
	ctx := context.Background()
	for _, retryable := range []bool{true, false} {
		h := newHarness(t, 0, nil)
		needSummaryRedis(t, h)
		creator, voter := h.user(), h.user()
		c := testenv.NewClaim(t, h.pool, creator, false)
		h.vote(c.ID, voter, "credibility", "credible")
		require503(t, h.summary(voter, c.ID))
		task := h.summaryTasks(c.ID)[0]

		res, err := h.results().Failed(ctx, task["task_id"].(string), "MODEL_UNAVAILABLE", retryable)
		require.NoError(t, err)
		require.Equal(t, ResultFailed, res)
		res, err = h.results().Completed(ctx, completed(task, "失败后才到的结果"))
		require.NoError(t, err)
		require.Equal(t, ResultDuplicate, res, "one terminal result per task")
		require503(t, h.summary(voter, c.ID))
		require.Len(t, h.summaryTasks(c.ID), 1, "the same hash is not asked again while the failure is recorded")

		ttl, err := h.pages.Redis.PTTL(ctx, SummaryTaskKey(h.pages.NS, c.ID)).Result()
		require.NoError(t, err)
		if retryable {
			require.LessOrEqual(t, ttl, SummaryTaskTTL+SummaryTaskTTL/10)
		} else {
			require.Greater(t, ttl, SummaryTaskTTL*2, "retryable=false keeps the record about SummaryFailedTTL")
		}

		h.addEvidence(c.ID, creator, "refute", "新证据", "active")
		require503(t, h.summary(voter, c.ID))
		require.Len(t, h.summaryTasks(c.ID), 2, "new evidence: asked at once")
	}
}

// TestFR_PL_3_E57_RedisDown_Integration: without the summary store (no Redis configured, or Redis not answering) a
// voter gets 503 AI_UNAVAILABLE quickly and nothing is asked for; E58 still holds; the claim page works (E57).
func TestFR_PL_3_E57_RedisDown_Integration(t *testing.T) {
	pool := testenv.PG(t)
	down := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 50 * time.Millisecond})
	t.Cleanup(func() { _ = down.Close() })
	creator, voter := testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human")
	stranger := testenv.NewUser(t, pool, "human")
	c := testenv.NewClaim(t, pool, creator, false)
	_, err := pool.Exec(context.Background(), `INSERT INTO votes (id, claim_id, user_id, kind, value) VALUES ($1, $2, $3, 'credibility', 'credible')`,
		ids.NewULID(), c.ID, voter)
	require.NoError(t, err)
	for name, rdb := range map[string]*goredis.Client{"nil": nil, "down": down} {
		log := logging.NewTo(io.Discard, "api-server", "error")
		d := Deps{Pool: pool, Redis: rdb, Clock: clock.Real{}, Gates: authtest.Gates(&authtest.Accounts{}), Log: log,
			Users: account.Directory{}, Votes: votesAdapter{}}
		e := httpx.NewEngine(log)
		httpx.Mount(e, []httpx.Module{Module(d)})
		h := &harness{t: t, pool: pool, e: e}
		start := time.Now()
		require503(t, h.summary(voter, c.ID))
		require.Less(t, time.Since(start), 2*time.Second, name)
		require.Equal(t, http.StatusForbidden, h.summary(stranger, c.ID).Code, name)
		require.True(t, h.detail(voter, c.ID).AiSummaryAvailable, name)
		require.Empty(t, h.summaryTasks(c.ID), name)
	}
}
