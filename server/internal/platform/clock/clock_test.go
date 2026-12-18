package clock

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestFake(t *testing.T) {
	start := time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	f := NewFake(start)
	f.Advance(48 * time.Hour)
	require.Equal(t, start.Add(48*time.Hour), f.Now())
	var c Clock = Real{}
	require.Equal(t, time.UTC, c.Now().Location())
}
