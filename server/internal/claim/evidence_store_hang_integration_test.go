//go:build integration

package claim

import (
	"context"
	"fmt"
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
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_CL_5_EvidenceStoreHangPool_Integration (CI-B-032 (a)): createEvidence asks the object store outside any
// transaction. With a pool of 2 connections and a store that does not answer, two requests with materials wait in
// the store; meanwhile six requests without materials, each with a 5 s deadline, still get their 201, because the
// waiting ones hold no pool connection. Once the store answers, the waiting ones finish too. Before the fix the store
// was asked inside the idempotency transaction: the two waiting requests held both connections and the others failed
// at their deadline.
func TestFR_CL_5_EvidenceStoreHangPool_Integration(t *testing.T) {
	h := newHarness(t, 2, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	slowKeys := []string{h.mats.put(u, "image/png", 10), h.mats.put(u, "image/png", 10)}
	release, entered := h.mats.setHang(len(slowKeys))

	slowCtx, cancelSlow := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelSlow()
	var slowWG sync.WaitGroup
	slowCodes := make([]int, len(slowKeys))
	for i, k := range slowKeys {
		slowWG.Add(1)
		go func(i int, k string) {
			defer slowWG.Done()
			b := map[string]any{"stance": "refute", "body": fmt.Sprintf("截图 %d", i), "material_keys": []string{k}}
			slowCodes[i] = h.evidenceCtx(slowCtx, u, c, "", b).Code
		}(i, k)
	}
	for range slowKeys { // both are now waiting in the store
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("the requests with materials never reached the object store")
		}
	}

	fastCtx, cancelFast := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelFast()
	var fastWG sync.WaitGroup
	var mu sync.Mutex
	fastCodes := map[int]int{}
	var took []time.Duration
	for i := 0; i < 6; i++ {
		fastWG.Add(1)
		go func(i int) {
			defer fastWG.Done()
			start := time.Now()
			w := h.evidenceCtx(fastCtx, u, c, "", linkEvidence(fmt.Sprintf("只有链接 %d", i)))
			mu.Lock()
			fastCodes[w.Code]++
			took = append(took, time.Since(start))
			mu.Unlock()
		}(i)
	}
	fastWG.Wait()
	sort.Slice(took, func(a, b int) bool { return took[a] < took[b] })
	t.Logf("createEvidence without materials while the store hangs: codes %v, median %v, max %v", fastCodes, took[len(took)/2], took[len(took)-1])

	close(release)
	slowWG.Wait()
	require.Equal(t, map[int]int{http.StatusCreated: 6}, fastCodes, "requests without materials starved behind the store")
	assert.Equal(t, []int{http.StatusCreated, http.StatusCreated}, slowCodes, "the requests with materials finish once the store answers")
	assert.Equal(t, 8, h.count(`SELECT count(*) FROM evidences WHERE claim_id = $1`, c))
}

// TestFR_CL_5_EvidenceRetryRacesFirst_Integration (CI-B-032 (a)): a retry that raced its own first request. Lookup
// runs before the first request commits ("not seen"); the object store is down by then, so the material check
// refuses. That refusal is still decided inside idempotency.Run, which waits on the first request's key (or finds it
// done) and replays its stored 201, as before the change, instead of a 400 that would tell the client its evidence
// was not stored. The first request commits only after the store has answered the retry, so the retry's Lookup is
// certain to have come first.
func TestFR_CL_5_EvidenceRetryRacesFirst_Integration(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, 0, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	body := `{"stance":"refute","body":"截图","material_keys":["` + h.mats.put(u, "image/png", 10) + `"]}`
	key := "k-" + ids.NewULID()
	hash, err := idempotency.RequestHash(http.MethodPost, "/api/v1/claims/"+c+"/evidences", []byte(body))
	require.NoError(t, err)

	// the first request's key row, not committed yet: Lookup cannot see it
	first, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = first.Rollback(ctx) }()
	_, err = first.Exec(ctx, `INSERT INTO idempotency_keys (id, user_id, key, request_hash, state, expires_at)
		VALUES ($1, $2, $3, $4, 'in_progress', now() + interval '1 day')`, ids.NewULID(), u, key, hash)
	require.NoError(t, err)

	h.mats.setDown(true)
	verified := make(chan struct{}, 1)
	h.mats.mu.Lock()
	h.mats.verified = verified
	h.mats.mu.Unlock()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- h.evidence(u, c, key, body) }()
	select { // the retry has passed Lookup ("not seen") and the store has refused it; it now enters Run
	case <-verified:
	case <-time.After(10 * time.Second):
		t.Fatal("the retry never asked the object store")
	}
	stored := `{"id":"` + ids.NewULID() + `","claim_id":"` + c + `","stance":"refute","body":"截图","materials":[]}`
	_, err = first.Exec(ctx, `UPDATE idempotency_keys SET state = 'done', response_status = 201, response_body = $3::jsonb
		WHERE user_id = $1 AND key = $2`, u, key, stored)
	require.NoError(t, err)
	require.NoError(t, first.Commit(ctx))

	select {
	case w := <-done:
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		assert.Equal(t, "true", w.Header().Get(idempotency.HeaderReplayed))
		assert.JSONEq(t, stored, w.Body.String())
	case <-time.After(10 * time.Second):
		t.Fatal("the retry never finished")
	}
}
