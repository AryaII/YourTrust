//go:build integration

package bounty

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

const testEvidenceHash = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"

// stubVerifyClaims answers with the title the harness directory knows and a fixed hash; it records that it ran on
// the request's transaction (tx != nil), as the cmd/api adapter must.
type stubVerifyClaims struct{ h *harness }

func (s stubVerifyClaims) VerifyClaim(_ context.Context, tx pgx.Tx, claimID string) (VerifyClaim, error) {
	if tx == nil {
		return VerifyClaim{}, errors.New("no transaction")
	}
	s.h.dir.mu.Lock()
	defer s.h.dir.mu.Unlock()
	c, ok := s.h.dir.claims[claimID]
	if !ok {
		return VerifyClaim{}, errors.New("unknown claim")
	}
	return VerifyClaim{Title: c.Title, EvidenceHash: testEvidenceHash}, nil
}

// getVerifyInput (api/internal.openapi.yaml, CI-D-015 (1)(2)): 200 with the bounty's claim, title, acceptance
// criteria as requirements and the claim's evidence hash; previous_items empty on the first attempt, then the items of
// the submission the pre-check returned last (not the one waiting for the pre-check); served in any state; 404 for an
// unknown or malformed id. Every answer passes the contract schema with exactly its fields.
func TestFR_BT_11_VerifyInput_Integration(t *testing.T) {
	h := newHarness(t)
	poster, ai := h.user(), h.aiUser()
	h.fund(poster, 1000)
	id := h.publishedAIAPI(poster, 100)
	e := gin.New()
	RegisterInternal(e.Group("/internal/ai"), InternalDeps{Pool: h.pool, Claims: stubVerifyClaims{h: h}})
	get := func(bid string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/internal/ai/verify-input/"+bid, nil))
		return w
	}
	var claimID, criteria string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT claim_id, acceptance_criteria FROM bounties WHERE id=$1`, id).
		Scan(&claimID, &criteria))
	h.dir.mu.Lock()
	title := h.dir.claims[claimID].Title
	h.dir.mu.Unlock()
	want := func(items []any) string {
		raw, err := json.Marshal(map[string]any{
			"bounty_id": id, "claim_id": claimID, "claim_title": title, "claim_text": nil, "requirements": criteria,
			"evidence_hash": testEvidenceHash, "previous_items": items,
		})
		require.NoError(t, err)
		return string(raw)
	}
	check := func(items []any) {
		t.Helper()
		w := get(id)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.JSONEq(t, want(items), w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		requireVerifyInputBody(t, w.Body.Bytes())
	}

	check([]any{}) // first attempt

	r1 := h.verifyOK(id, ai)
	v1, err := h.applyVerify(r1)
	require.NoError(t, err)
	check([]any{}) // the first submission waits for the pre-check: not returned yet

	_, err = h.applyResult(precheckResult(id, v1.SubmissionID, 1, false))
	require.NoError(t, err)
	first := []any{}
	for _, it := range r1.Evidence {
		first = append(first, map[string]any{"stance": it.Stance, "body": it.Body, "source_url": it.SourceURL})
	}
	check(first)

	r2 := h.verifyOK(id, ai)
	r2.Evidence = r2.Evidence[:1]
	r2.Evidence[0].Body = "第二次尝试：交通委官网原文。"
	v2, err := h.applyVerify(r2)
	require.NoError(t, err)
	check(first) // the second submission waits: still the first one's items
	_, err = h.applyResult(precheckResult(id, v2.SubmissionID, 2, false))
	require.NoError(t, err)
	second := []any{map[string]any{"stance": "refute", "body": "第二次尝试：交通委官网原文。", "source_url": r2.Evidence[0].SourceURL}}
	check(second)
	// clock skew between writers: the later submission stamped earlier is still the last one returned (seq orders)
	_, err = h.pool.Exec(context.Background(), `UPDATE bounty_submissions SET created_at = created_at - interval '1 hour' WHERE id=$1`,
		v2.SubmissionID)
	require.NoError(t, err)
	check(second)

	_, err = h.failVerify(h.dispatch(id))
	require.NoError(t, err)
	require.Equal(t, "refunded", h.statusOf(id))
	require.Equal(t, http.StatusOK, get(id).Code, "served in any state")

	for _, bad := range []string{ids.NewULID(), "not-a-ulid", claimID} {
		w := get(bad)
		require.Equal(t, http.StatusNotFound, w.Code, bad)
		require.JSONEq(t, `{"code":"NOT_FOUND","message":"unknown bounty_id"}`, w.Body.String())
	}
	assert.Equal(t, http.StatusOK, get(h.published(poster, 10)).Code, "a mode=human bounty is served too")
}
