//go:build integration

package bounty

import (
	"context"
	"net/http"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
