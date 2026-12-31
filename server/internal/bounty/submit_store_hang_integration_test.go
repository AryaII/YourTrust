//go:build integration

package bounty

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// sourceOnlySubmission carries no material: the object store is never asked for it.
func sourceOnlySubmission() map[string]any {
	return map[string]any{"evidence": []any{
		map[string]any{"stance": "refute", "body": "原始报道写的是 2019 年", "source_url": "https://example.com/news/1"},
	}}
}

// CI-B-032 (a): the object store is asked outside any transaction. With a pool of 2 connections and a store that
// does not answer, two submissions with materials wait in the store; while they wait, submissions without materials
// still finish, because the waiting ones hold no pool connection. Once the store answers, the waiting ones finish
// too. Before the fix the store was asked inside the idempotency transaction: the two waiting submissions held both
// connections and every other request starved until its deadline.
func TestFR_BT_4_SubmitStoreHangPool_Integration(t *testing.T) {
	h := buildHarnessPool(t, true, 2)
	type job struct{ taker, id string }
	var slow, fast []job
	for i := 0; i < 2; i++ {
		_, taker, id := h.inProgress(10)
		slow = append(slow, job{taker, id})
	}
	for i := 0; i < 6; i++ {
		_, taker, id := h.inProgress(10)
		fast = append(fast, job{taker, id})
	}

	hang := make(chan struct{})
	h.mats.mu.Lock()
	h.mats.hang, h.mats.entered = hang, make(chan struct{}, len(slow))
	h.mats.mu.Unlock()

	slowCtx, cancelSlow := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelSlow()
	var slowWG sync.WaitGroup
	slowCodes := make([]int, len(slow))
	for i, j := range slow {
		slowWG.Add(1)
		go func(i int, j job) {
			defer slowWG.Done()
			slowCodes[i] = h.call(slowCtx, http.MethodPost, submitPath(j.id), j.taker, newKey(), validSubmission()).Code
		}(i, j)
	}
	for range slow { // both are now waiting in the store
		select {
		case <-h.mats.entered:
		case <-time.After(10 * time.Second):
			t.Fatal("the submissions with materials never reached the object store")
		}
	}

	fastCtx, cancelFast := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelFast()
	var fastWG sync.WaitGroup
	var mu sync.Mutex
	fastCodes := map[int]int{}
	var took []time.Duration
	for _, j := range fast {
		fastWG.Add(1)
		go func(j job) {
			defer fastWG.Done()
			start := time.Now()
			w := h.call(fastCtx, http.MethodPost, submitPath(j.id), j.taker, newKey(), sourceOnlySubmission())
			mu.Lock()
			fastCodes[w.Code]++
			took = append(took, time.Since(start))
			mu.Unlock()
		}(j)
	}
	fastWG.Wait()
	sort.Slice(took, func(a, b int) bool { return took[a] < took[b] })
	t.Logf("submits without materials while the store hangs: codes %v, median %v, max %v", fastCodes, took[len(took)/2], took[len(took)-1])

	close(hang)
	slowWG.Wait()
	require.Equal(t, map[int]int{http.StatusOK: len(fast)}, fastCodes, "submissions without materials starved behind the store")
	assert.Equal(t, []int{http.StatusOK, http.StatusOK}, slowCodes, "the submissions with materials finish once the store answers")
	for _, j := range append(slow, fast...) {
		assert.Equal(t, "ai_precheck", h.count2status(j.id))
	}
}

// CI-B-032 (a), review finding 1: a retry that raced its own first request. Lookup runs before the first request
// commits ("not seen"), the bounty has already moved to ai_precheck, so the unlocked check refuses; that refusal must
// still be decided by idempotency.Run, which waits for the first request and replays its answer, as before the
// change. The refusal is not counted in state_transition_failures_total. With Redis, the in-flight mark of the first
// request gives 409 REQUEST_IN_PROGRESS (retryable), not a final-looking ILLEGAL_STATE_TRANSITION.
func TestFR_BT_4_SubmitRetryRacesFirst_Integration(t *testing.T) {
	ctx := context.Background()
	from, to := string(StatusAIPrecheck), string(triggerTarget[TrigSubmit])

	h := buildHarness(t, false)
	_, taker, id := h.inProgress(10)
	// the first request has moved the bounty (here under another key, committed) ...
	require.Equal(t, http.StatusOK, h.submit(taker, newKey(), id, sourceOnlySubmission()).Code)
	// ... and its own key row is still uncommitted: Lookup cannot see it
	key := newKey()
	raw, err := json.Marshal(sourceOnlySubmission())
	require.NoError(t, err)
	hash, err := idempotency.RequestHash(http.MethodPost, submitPath(id), raw)
	require.NoError(t, err)
	first, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = first.Rollback(ctx) }()
	_, err = first.Exec(ctx, `INSERT INTO idempotency_keys (id, user_id, key, request_hash, state, expires_at)
		VALUES ($1, $2, $3, $4, 'in_progress', now() + interval '1 day')`, ids.NewULID(), taker, key, hash)
	require.NoError(t, err)

	before := failures(from, to)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- h.submit(taker, key, id, sourceOnlySubmission()) }()
	time.Sleep(300 * time.Millisecond) // the retry passes Lookup and the unlocked check, then waits in Run
	stored := `{"bounty_id":"` + id + `","status":"ai_precheck","version":3}`
	_, err = first.Exec(ctx, `UPDATE idempotency_keys SET state='done', response_status=200, response_body=$2::jsonb
		WHERE user_id=$1 AND key=$3`, taker, stored, key)
	require.NoError(t, err)
	require.NoError(t, first.Commit(ctx))
	w := <-done
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "true", w.Header().Get(idempotency.HeaderReplayed))
	assert.JSONEq(t, stored, w.Body.String())
	assert.Equal(t, before, failures(from, to), "a replay is not a refused transition")

	// a genuine refusal (another key) is still answered 409 and counted once
	w = h.submit(taker, newKey(), id, sourceOnlySubmission())
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), errCode(t, w))
	assert.Equal(t, before+1, failures(from, to))

	// with Redis: the first request's in-flight mark → 409 REQUEST_IN_PROGRESS
	hr := newHarness(t)
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("no Redis: the in-flight half is not testable")
	}
	_, taker2, id2 := hr.inProgress(10)
	require.Equal(t, http.StatusOK, hr.submit(taker2, newKey(), id2, sourceOnlySubmission()).Code)
	key2 := newKey()
	require.NoError(t, rdb.Set(ctx, n.RedisKey("idem", taker2, key2), "first", 30*time.Second).Err())
	w = hr.submit(taker2, key2, id2, sourceOnlySubmission())
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, string(oapi.REQUESTINPROGRESS), errCode(t, w))
}

// CI-B-032 (a), review finding 3: concurrent first attempts with one key all pass Lookup and may all verify their
// materials, but Run writes exactly one submission. Without Redis the others wait on the key and replay it (200);
// with Redis they get the replay or 409 REQUEST_IN_PROGRESS.
func TestFR_BT_4_SubmitSameKeyConcurrent_Integration(t *testing.T) {
	for _, withRedis := range []bool{false, true} {
		h := buildHarness(t, withRedis)
		_, taker, id := h.inProgress(10)
		key := newKey()
		var wg sync.WaitGroup
		var mu sync.Mutex
		codes := map[int]int{}
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				w := h.submit(taker, key, id, validSubmission())
				mu.Lock()
				codes[w.Code]++
				mu.Unlock()
			}()
		}
		wg.Wait()
		assert.Equal(t, 8, codes[http.StatusOK]+codes[http.StatusConflict], "redis=%v: %v", withRedis, codes)
		assert.GreaterOrEqual(t, codes[http.StatusOK], 1)
		if !withRedis {
			assert.Equal(t, map[int]int{http.StatusOK: 8}, codes, "without Redis every copy is replayed")
		}
		assert.Equal(t, int64(1), h.count(`SELECT count(*) FROM bounty_submissions WHERE bounty_id=$1`, id), "redis=%v", withRedis)
	}
}

// CI-B-032 (a): idempotency.Lookup answers before the object store is asked. A key bound to another body gets 422
// IDEMPOTENCY_KEY_REUSED and the store is not called, even though the second body carries materials.
func TestFR_BT_4_SubmitKeyReusedSkipsStore_Integration(t *testing.T) {
	h := newHarness(t)
	_, taker, id := h.inProgress(10)
	key := newKey()
	require.Equal(t, http.StatusOK, h.submit(taker, key, id, sourceOnlySubmission()).Code)
	calls := len(h.mats.calls)
	w := h.submit(taker, key, id, validSubmission())
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	assert.Equal(t, "IDEMPOTENCY_KEY_REUSED", errCode(t, w))
	assert.Len(t, h.mats.calls, calls, "no object-store call for a reused key")
}
