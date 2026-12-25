package claim

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFR_CL_4_DislikeOldCacheEntry (CI-O-002, NFR-CACHE): a claim page cached before dislike existed has no
// stats.dislike_count. It is not served (the page is rebuilt from PostgreSQL), so getClaim never answers stats without
// the field. A current entry and a "missing" marker are served as before; broken JSON is not.
func TestFR_CL_4_DislikeOldCacheEntry(t *testing.T) {
	_, ok := decodePage(`{"claim":{},"creator_id":"u","stats":{"like_count":1,"credible_count":0,"not_credible_count":0,"participant_count":1}}`)
	require.False(t, ok, "an entry from before CI-O-002 is rebuilt")

	e, ok := decodePage(`{"claim":{"sources_count":0,"recent_participants":0,"recent_evidence":0},"creator_id":"u","stats":{"like_count":1,"dislike_count":2,"credible_count":0,"partly_credible_count":0,"not_credible_count":0,"participant_count":3}}`)
	require.True(t, ok)
	require.Equal(t, 2, *e.Stats.DislikeCount)

	e, ok = decodePage(`{"missing":true,"claim":{},"stats":{}}`)
	require.True(t, ok, "the penetration marker has no stats and is still served")
	require.True(t, e.Missing)

	_, ok = decodePage(`{`)
	require.False(t, ok)
}

// TestFR_CL_3_PartlyCredibleOldCacheEntry (CI-O-003, NFR-CACHE): a claim page cached before the third credibility
// level has no stats.partly_credible_count. It is rebuilt from PostgreSQL instead of being served without the field
// (or with a guessed 0 while partly_credible votes exist); a current entry is served with its count.
func TestFR_CL_3_PartlyCredibleOldCacheEntry(t *testing.T) {
	_, ok := decodePage(`{"claim":{},"creator_id":"u","stats":{"like_count":1,"dislike_count":0,"credible_count":1,"not_credible_count":0,"participant_count":2}}`)
	require.False(t, ok, "an entry from before CI-O-003 is rebuilt")

	e, ok := decodePage(`{"claim":{"sources_count":0,"recent_participants":0,"recent_evidence":0},"creator_id":"u","stats":{"like_count":0,"dislike_count":0,"credible_count":1,"partly_credible_count":4,"not_credible_count":2,"participant_count":7}}`)
	require.True(t, ok)
	require.Equal(t, 4, *e.Stats.PartlyCredibleCount)
}
