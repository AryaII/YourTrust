package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFR_BT_5_PrecheckInputToken: getPrecheckInput sits behind the same X-Internal-Token check as the evidence route
// (constant-time compare, 401 UNAUTHORIZED, every request refused when AI_SERVICE_TOKEN is empty). With the right
// token a malformed id is 404 NOT_FOUND (the contract lists only 401 and 404), decided before any database read.
func TestFR_BT_5_PrecheckInputToken(t *testing.T) {
	path := "/internal/ai/precheck-input/not-a-ulid"
	ptr := func(s string) *string { return &s }
	e, logs := internalTestEngine(t, internalTestToken)
	for _, tok := range []*string{nil, ptr(""), ptr(strings.Repeat("x", len(internalTestToken))), ptr(internalTestToken + "x")} {
		w := internalGet(e, path, tok)
		require.Equal(t, http.StatusUnauthorized, w.Code)
		require.Equal(t, "UNAUTHORIZED", internalErrorSchema(t, w.Body.Bytes()))
	}
	w := internalGet(e, path, ptr(internalTestToken))
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	require.Equal(t, "NOT_FOUND", internalErrorSchema(t, w.Body.Bytes()))
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.NotContains(t, logs.String(), internalTestToken, "the token is never logged")

	unset, _ := internalTestEngine(t, "")
	for _, tok := range []*string{nil, ptr("")} {
		require.Equal(t, http.StatusUnauthorized, internalGet(unset, "/internal/ai/precheck-input/01J0000000000000000000000A", tok).Code)
	}
}
