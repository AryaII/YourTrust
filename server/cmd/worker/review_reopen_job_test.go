package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFR_RV_5_ReopenScanRegistered: the worker runs the C5/C6 reopen scan.
func TestFR_RV_5_ReopenScanRegistered(t *testing.T) {
	names := map[string]bool{}
	for _, j := range jobs {
		names[j.Name] = true
	}
	require.True(t, names[jobReviewReopen], "job %s registered", jobReviewReopen)
}
