package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestFR_RV_1_VoteDeadline_ScanRegistered: the worker runs the voting-deadline scan next to the review entry scan
// (CI-B-017 (4)).
func TestFR_RV_1_VoteDeadline_ScanRegistered(t *testing.T) {
	names := map[string]bool{}
	for _, j := range jobs {
		names[j.Name] = true
	}
	assert.True(t, names["review-deadline-scan"])
	assert.True(t, names["review-entry-scan"])
}
