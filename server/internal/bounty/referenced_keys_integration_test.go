//go:build integration

package bounty

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// CI-O-012 (3): ReferencedMaterialKeys says which keys a bounty submission refers to, for the clean-up job of unused
// uploads. Keys stored by real submissions (in any item, in any position) are found; a key never submitted, a prefix
// of a stored key and a different case are not; items whose material_keys is absent, null or not an array refer to
// nothing and do not break the query; the whole list costs one statement and an empty list none.
func TestReferencedMaterialKeys_Integration(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	u := ids.NewULID() // keys of this test only: other tests reuse fixed keys in the same database
	k1, k2, k3 := "evidence/"+u+"/a.png", "evidence/"+u+"/b.pdf", "evidence/"+u+"/c.jpg"
	unused := "evidence/" + u + "/never.png"

	_, taker, id := h.inProgress(10)
	w := h.submit(taker, newKey(), id, map[string]any{"evidence": []any{
		map[string]any{"stance": "refute", "body": "一", "source_url": "https://example.com/1"},
		map[string]any{"stance": "support", "body": "二", "material_keys": []string{k1, k2}},
	}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	_, taker2, id2 := h.inProgress(10)
	w = h.submit(taker2, newKey(), id2, map[string]any{"evidence": []any{
		map[string]any{"stance": "support", "body": "三", "material_keys": []string{k3}},
	}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	// odd shapes another writer could leave: they must not break the scan
	_, err := h.pool.Exec(ctx, `UPDATE bounty_submissions SET evidence_refs = evidence_refs || $2::jsonb WHERE bounty_id = $1`, id2,
		`[{"stance":"refute","body":"x","material_keys":null},{"stance":"refute","body":"y","material_keys":"`+unused+`"},{"stance":"refute","body":"z"}]`)
	require.NoError(t, err)

	asked := []string{k1, k2, k3, unused, strings.TrimSuffix(k1, ".png"), strings.ToUpper(k2)}
	for i := 0; i < 44; i++ { // a batch of 50
		asked = append(asked, "evidence/"+u+"/other-"+ids.NewULID())
	}
	var got map[string]bool
	n := testenv.Statements(t, func(ctx context.Context) {
		got, err = ReferencedMaterialKeys(ctx, h.pool, asked)
	})
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{k1: true, k2: true, k3: true}, got)
	assert.EqualValues(t, 1, n, "one statement for the whole list")

	n = testenv.Statements(t, func(ctx context.Context) {
		got, err = ReferencedMaterialKeys(ctx, h.pool, nil)
	})
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.EqualValues(t, 0, n)

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	got, err = ReferencedMaterialKeys(cctx, h.pool, asked)
	assert.Error(t, err, "a failed query is an error, never an empty answer")
	assert.Nil(t, got)
}
