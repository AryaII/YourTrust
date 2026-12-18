package ns

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Table from docs/conventions.md §13.
func TestNames(t *testing.T) {
	a1, none := NS("a1"), NS("")
	require.Equal(t, "yt_a1", a1.Database("yourtrust"))
	require.Equal(t, "yourtrust", none.Database("yourtrust"))
	require.Equal(t, "yt:a1:hot:claims", a1.RedisKey("hot", "claims"))
	require.Equal(t, "yt:hot:claims", none.RedisKey("hot", "claims"))
	require.Equal(t, "a1.claim.events", a1.Topic("claim.events"))
	require.Equal(t, "claim.events", none.Topic("claim.events"))
	require.Equal(t, "a1.hot-score-updater", a1.Group("hot-score-updater"))
	require.Equal(t, "a1_yt_claims", a1.Index("yt_claims"))
	require.Equal(t, "yt_claims", none.Index("yt_claims"))
	require.Equal(t, "a1-yt-materials", a1.Bucket("yt-materials"))
	require.Equal(t, "yt-materials", none.Bucket("yt-materials"))
}
