package ids

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNewULIDIsValidAndSorted(t *testing.T) {
	prev := ""
	for i := 0; i < 1000; i++ {
		id := NewULID()
		require.True(t, ValidULID(id), id)
		require.Greater(t, id, prev)
		prev = id
	}
}

func TestValidULID(t *testing.T) {
	require.True(t, ValidULID("01HZ8K3M5Q7R9T1V3X5Z7B9D2F"))
	require.False(t, ValidULID("01hz8k3m5q7r9t1v3x5z7b9d2f"), "lower case")
	require.False(t, ValidULID("01HZ8K3M5Q7R9T1V3X5Z7B9D2I"), "I is not Crockford")
	require.False(t, ValidULID("01HZ8K3M5Q7R9T1V3X5Z7B9D2"), "25 chars")
}
