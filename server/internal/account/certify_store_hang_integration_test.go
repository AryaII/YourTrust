//go:build integration

package account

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
)

// switchCertMaterials is fakeCertMaterials whose store can be made to hang or fail while the harness runs: after
// hangNow, every call sends on entered and waits until release is closed or the request's context ends.
type switchCertMaterials struct {
	mu       sync.Mutex
	down     bool
	hang     chan struct{}
	entered  chan struct{}
	verified chan struct{} // when set, one value each time VerifyCertification returns
}

func (s *switchCertMaterials) hangNow(n int) (release, entered chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hang, s.entered = make(chan struct{}), make(chan struct{}, n)
	return s.hang, s.entered
}

func (s *switchCertMaterials) setDown(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = down
}

func (s *switchCertMaterials) VerifyCertification(ctx context.Context, userID string, keys []string) error {
	s.mu.Lock()
	down, hang, entered, verified := s.down, s.hang, s.entered, s.verified
	s.mu.Unlock()
	if verified != nil {
		defer func() { verified <- struct{}{} }()
	}
	if hang != nil { // wait outside the lock, as a slow network call would
		entered <- struct{}{}
		select {
		case <-hang:
		case <-ctx.Done():
			return fmt.Errorf("object store: %w", ErrMaterialsUnavailable)
		}
	}
	return fakeCertMaterials{down: down}.VerifyCertification(ctx, userID, keys)
}

func (h *harness) getMeCtx(ctx context.Context, tok string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/me", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, r)
	return w
}

// TestFR_AC_2_CertificationStoreHangPool_Integration (CI-B-032 (a)): createCertification asks the object store
// outside any transaction. With a pool of 2 connections and a store that does not answer, two requests wait in the
// store; meanwhile three replays of an earlier request and three getMe, each with a 5 s deadline, still finish,
// because the waiting requests hold no pool connection (and a replay never asks the store). Once the store answers,
// the waiting ones get their 201. Before the fix the store was asked inside the idempotency transaction: the two
// waiting requests held both connections and the others failed at their deadline.
func TestFR_AC_2_CertificationStoreHangPool_Integration(t *testing.T) {
	store := &switchCertMaterials{}
	h := newHarness(t, opts{maxConns: 2, certMats: store})
	me, tok := h.settingsUser()
	doneKey := idemKey()
	doneBody := map[string]any{"type": "media", "material_keys": []string{certKey(me)}}
	require.Equal(t, http.StatusCreated, h.postCert(tok, doneKey, doneBody).Code)

	release, entered := store.hangNow(2)
	slowCtx, cancelSlow := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelSlow()
	var slowWG sync.WaitGroup
	slowCodes := make([]int, 2)
	for i, typ := range []string{"real_name", "domain"} {
		body := map[string]any{"type": typ, "material_keys": []string{certKey(me)}}
		if typ == "domain" {
			body["domain"] = "finance"
		}
		slowWG.Add(1)
		go func(i int, body map[string]any) {
			defer slowWG.Done()
			slowCodes[i] = h.postCertCtx(slowCtx, tok, idemKey(), body).Code
		}(i, body)
	}
	for range slowCodes { // both are now waiting in the store
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("the requests never reached the object store")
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
			var w *httptest.ResponseRecorder
			if i%2 == 0 {
				w = h.postCertCtx(fastCtx, tok, doneKey, doneBody) // a replay: Lookup answers it
			} else {
				w = h.getMeCtx(fastCtx, tok)
			}
			mu.Lock()
			fastCodes[w.Code]++
			took = append(took, time.Since(start))
			mu.Unlock()
		}(i)
	}
	fastWG.Wait()
	sort.Slice(took, func(a, b int) bool { return took[a] < took[b] })
	t.Logf("replays and getMe while the store hangs: codes %v, median %v, max %v", fastCodes, took[len(took)/2], took[len(took)-1])

	close(release)
	slowWG.Wait()
	require.Equal(t, map[int]int{http.StatusCreated: 3, http.StatusOK: 3}, fastCodes, "requests starved behind the store")
	assert.Equal(t, []int{http.StatusCreated, http.StatusCreated}, slowCodes, "the waiting requests finish once the store answers")
	assert.Equal(t, 3, h.certCount(me))
}

// TestFR_AC_2_CertificationRetryRacesFirst_Integration (CI-B-032 (a)): a retry that raced its own first request.
// Lookup runs before the first request commits ("not seen"); the object store is down by then, so the material check
// refuses. That refusal is decided inside idempotency.Run, which waits on the first request's key (or finds it done)
// and replays its stored 201, as before the change, instead of a 400 that would tell the client nothing was stored.
// The first request commits only after the store has answered the retry, so the retry's Lookup came first.
func TestFR_AC_2_CertificationRetryRacesFirst_Integration(t *testing.T) {
	ctx := context.Background()
	store := &switchCertMaterials{}
	h := newHarness(t, opts{certMats: store})
	me, tok := h.settingsUser()
	body := map[string]any{"type": "media", "material_keys": []string{certKey(me)}}
	key := idemKey()
	raw := `{"material_keys":["` + body["material_keys"].([]string)[0] + `"],"type":"media"}`
	hash, err := idempotency.RequestHash(http.MethodPost, "/api/v1/certifications", []byte(raw))
	require.NoError(t, err)

	first, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = first.Rollback(ctx) }()
	_, err = first.Exec(ctx, `INSERT INTO idempotency_keys (id, user_id, key, request_hash, state, expires_at)
		VALUES ($1, $2, $3, $4, 'in_progress', now() + interval '1 day')`, ids.NewULID(), me, key, hash)
	require.NoError(t, err)

	store.setDown(true)
	verified := make(chan struct{}, 1)
	store.mu.Lock()
	store.verified = verified
	store.mu.Unlock()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- h.postCert(tok, key, body) }()
	select { // the retry has passed Lookup ("not seen") and the store has refused it; it now enters Run
	case <-verified:
	case <-time.After(10 * time.Second):
		t.Fatal("the retry never asked the object store")
	}
	stored := `{"id":"` + ids.NewULID() + `","type":"media","status":"pending"}`
	_, err = first.Exec(ctx, `UPDATE idempotency_keys SET state = 'done', response_status = 201, response_body = $3::jsonb
		WHERE user_id = $1 AND key = $2`, me, key, stored)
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
	assert.Zero(t, h.certCount(me))
}
