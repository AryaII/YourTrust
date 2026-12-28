package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
)

// The X-Internal-Token check of the internal API (api/internal.openapi.yaml, securitySchemes.internalToken). None of
// these requests reach the database: a refused request stops at the check, an admitted one at the 400 of a bad id.

const internalTestToken = "internal-test-token-0123456789abcdef" // gitleaks:allow

func internalTestEngine(t *testing.T, token string) (*gin.Engine, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	log := logging.NewTo(&logs, "api-server", "debug")
	e := httpx.NewEngine(log)
	mountInternal(e, token, nil, clock.Real{}, log)
	return e, &logs
}

func internalGet(e *gin.Engine, path string, token *string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != nil {
		req.Header.Set(HeaderInternalToken, *token)
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	return w
}

func internalErrorSchema(t *testing.T, body []byte) string {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromFile(filepath.Join("..", "..", "..", "api", "internal.openapi.yaml"))
	require.NoError(t, err)
	var v map[string]any
	require.NoError(t, json.Unmarshal(body, &v))
	require.NoError(t, doc.Components.Schemas["InternalError"].Value.VisitJSON(v), string(body))
	return v["code"].(string)
}

func TestFR_PL_3_InternalToken(t *testing.T) {
	path := "/internal/ai/evidence/not-a-ulid?evidence_hash=" + strings.Repeat("0", 64)
	ptr := func(s string) *string { return &s }
	e, logs := internalTestEngine(t, internalTestToken)

	for _, c := range []struct {
		name  string
		token *string
	}{
		{"no header", nil},
		{"empty header", ptr("")},
		{"wrong token, same length", ptr(strings.Repeat("x", len(internalTestToken)))},
		{"prefix of the token", ptr(internalTestToken[:10])},
		{"token plus a suffix", ptr(internalTestToken + "x")},
		{"a user's bearer token instead", ptr("Bearer " + internalTestToken)},
	} {
		w := internalGet(e, path, c.token)
		require.Equal(t, http.StatusUnauthorized, w.Code, c.name)
		require.Equal(t, "UNAUTHORIZED", internalErrorSchema(t, w.Body.Bytes()), c.name)
	}

	w := internalGet(e, path, ptr(internalTestToken))
	require.Equal(t, http.StatusBadRequest, w.Code, "the right token passes the check; the bad id is the next answer")
	require.Equal(t, "VALIDATION_FAILED", internalErrorSchema(t, w.Body.Bytes()))
	require.NotContains(t, logs.String(), internalTestToken, "the token is never logged")
}

// TestFR_PL_3_InternalTokenUnset: with AI_SERVICE_TOKEN empty every request is refused, including one that sends an
// empty header (an empty secret must not match an empty header).
func TestFR_PL_3_InternalTokenUnset(t *testing.T) {
	e, logs := internalTestEngine(t, "")
	require.Contains(t, logs.String(), "AI_SERVICE_TOKEN is not set")
	empty := ""
	for _, tok := range []*string{nil, &empty} {
		w := internalGet(e, "/internal/ai/evidence/01J0000000000000000000000A?evidence_hash="+strings.Repeat("0", 64), tok)
		require.Equal(t, http.StatusUnauthorized, w.Code)
		require.Equal(t, "UNAUTHORIZED", internalErrorSchema(t, w.Body.Bytes()))
	}
}

// The internal routes are not under /api/v1: the public auth gates and the guest matrix never see them, and only
// GET is mounted (read-only).
func TestFR_PL_3_InternalRouteMounted(t *testing.T) {
	e, _ := internalTestEngine(t, internalTestToken)
	var got []string
	for _, r := range e.Routes() {
		if strings.HasPrefix(r.Path, "/internal/") {
			got = append(got, r.Method+" "+r.Path)
		}
	}
	require.ElementsMatch(t, []string{"GET /internal/ai/evidence/:claim_id", "GET /internal/ai/precheck-input/:submission_id",
		"GET /internal/ai/verify-input/:bounty_id"}, got)
}
