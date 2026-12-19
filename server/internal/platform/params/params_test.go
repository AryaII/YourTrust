package params

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseInt(t *testing.T) {
	for raw, want := range map[string]int64{"1": 1, "10000": 10000, " 30 ": 30, "-2": -2} {
		n, err := parseInt([]byte(raw))
		require.NoError(t, err, raw)
		require.Equal(t, want, n)
	}
	for _, raw := range []string{"1.5", `"10"`, "null", "[1]", "", "1e3"} {
		_, err := parseInt([]byte(raw))
		require.Error(t, err, raw)
	}
}
