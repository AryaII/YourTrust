package claim

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
)

// Tests of the evidence snapshot and evidence_hash (api/internal.openapi.yaml, CI-D-001). FR-PL-3 is agent D's
// feature; these are the server half of it.

var (
	internalOnce sync.Once
	internalDoc  *openapi3.T
	internalErr  error
)

// internalSchemaCheck validates body against components.schemas[name] of api/internal.openapi.yaml. No code is
// generated from that file, so this check is what keeps the hand-written structs and the contract together.
func internalSchemaCheck(t *testing.T, name string, body []byte) {
	t.Helper()
	internalOnce.Do(func() {
		internalDoc, internalErr = openapi3.NewLoader().LoadFromFile(filepath.Join("..", "..", "..", "api", "internal.openapi.yaml"))
	})
	require.NoError(t, internalErr)
	s := internalDoc.Components.Schemas[name]
	require.NotNil(t, s, name)
	var v any
	require.NoError(t, json.Unmarshal(body, &v))
	require.NoError(t, s.Value.VisitJSON(v), "%s: %s", name, body)
}

const (
	idA = "01J0000000000000000000000A"
	idB = "01J0000000000000000000000B"
)

func TestFR_PL_3_EvidenceHashVectors(t *testing.T) {
	// no evidence: SHA-256 of the empty string (the contract's e3b0c442...b855)
	require.Equal(t, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", EvidenceHash(nil))
	require.Equal(t, EvidenceHash(nil), EvidenceHash([]SnapshotItem{}))

	// a fixed vector, computed outside Go (Python hashlib) from the contract's description
	a := SnapshotItem{EvidenceID: idA, Stance: "support", Body: "水质报告显示合格"}
	b := SnapshotItem{EvidenceID: idB, Stance: "refute", Body: "另一条证据"}
	const want = "103f8263d8cd40a17d690b06a7fe0b66b814a41a0eaa2938a43aa5d5e1a0401b"
	require.Equal(t, want, EvidenceHash([]SnapshotItem{a, b}))
	require.Equal(t, want, EvidenceHash([]SnapshotItem{b, a}), "the order of insertion does not matter")

	link := "https" + "://example.com/report"
	withLink := a
	withLink.SourceURL = &link
	require.Equal(t, want, EvidenceHash([]SnapshotItem{withLink, b}), "source_url is not part of the hash")

	body := a
	body.Body = "水质报告显示合格。"
	require.NotEqual(t, want, EvidenceHash([]SnapshotItem{body, b}), "changing a body changes the hash")
	stance := a
	stance.Stance = "refute"
	require.NotEqual(t, want, EvidenceHash([]SnapshotItem{stance, b}), "changing a stance changes the hash")
	require.NotEqual(t, want, EvidenceHash([]SnapshotItem{a}), "removing an item (folding it) changes the hash")

	in := []SnapshotItem{b, a}
	EvidenceHash(in)
	require.Equal(t, idB, in[0].EvidenceID, "the caller's slice is not reordered")
}

// The separators keep fields apart: moving text between stance and body or between records changes the hash.
func TestFR_PL_3_EvidenceHashSeparators(t *testing.T) {
	x := []SnapshotItem{{EvidenceID: idA, Stance: "support", Body: "a"}, {EvidenceID: idB, Stance: "support", Body: "b"}}
	y := []SnapshotItem{{EvidenceID: idA, Stance: "support", Body: "b"}, {EvidenceID: idB, Stance: "support", Body: "a"}}
	require.NotEqual(t, EvidenceHash(x), EvidenceHash(y))
}

func internalEngine() *gin.Engine {
	log := logging.NewTo(io.Discard, "api-server", "error")
	e := gin.New()
	RegisterInternal(e.Group("/internal/ai"), Deps{Clock: clock.Real{}, Log: log}) // no pool: these cases stop before it
	return e
}

func TestFR_PL_3_EvidenceSnapshotBadParameters(t *testing.T) {
	e := internalEngine()
	good := strings.Repeat("a", 64)
	for _, c := range []struct{ name, path string }{
		{"claim id not a ULID", "/internal/ai/evidence/not-a-ulid?evidence_hash=" + good},
		{"claim id lower case", "/internal/ai/evidence/" + strings.ToLower(idA) + "?evidence_hash=" + good},
		{"hash missing", "/internal/ai/evidence/" + idA},
		{"hash empty", "/internal/ai/evidence/" + idA + "?evidence_hash="},
		{"hash upper case", "/internal/ai/evidence/" + idA + "?evidence_hash=" + strings.Repeat("A", 64)},
		{"hash too short", "/internal/ai/evidence/" + idA + "?evidence_hash=" + good[:63]},
		{"hash too long", "/internal/ai/evidence/" + idA + "?evidence_hash=" + good + "a"},
		{"hash twice", "/internal/ai/evidence/" + idA + "?evidence_hash=" + good + "&evidence_hash=" + good},
	} {
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, c.path, nil))
		require.Equal(t, http.StatusBadRequest, w.Code, c.name)
		internalSchemaCheck(t, "InternalError", w.Body.Bytes())
		require.Equal(t, InternalValidationFailed, internalCode(t, w.Body.Bytes()), c.name)
	}
}

func internalCode(t *testing.T, body []byte) string {
	t.Helper()
	var e InternalError
	require.NoError(t, json.Unmarshal(body, &e))
	return e.Code
}
