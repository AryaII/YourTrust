package claim

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestFR_RV_5_ReopenCandidates_MergeHalves: the provisional and final halves of the reopen scan (CI-B-021 (9)) merge
// into the first limit of their union in (due_at, id) order; equal due_at is ordered by id; an empty half and a
// limit above both lengths work.
func TestFR_RV_5_ReopenCandidates_MergeHalves(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := func(minute int, id string) ObservationCursor {
		return ObservationCursor{Due: t0.Add(time.Duration(minute) * time.Minute), ID: id}
	}
	prov := []ObservationCursor{at(1, "01A"), at(3, "01B"), at(3, "01D"), at(9, "01E")}
	fin := []ObservationCursor{at(2, "01F"), at(3, "01C"), at(4, "01G")}

	assert.Equal(t, []ObservationCursor{at(1, "01A"), at(2, "01F"), at(3, "01B"), at(3, "01C"), at(3, "01D")},
		mergeByDue(prov, fin, 5))
	assert.Equal(t, []ObservationCursor{at(1, "01A"), at(2, "01F"), at(3, "01B"), at(3, "01C"), at(3, "01D"),
		at(4, "01G"), at(9, "01E")}, mergeByDue(prov, fin, 100))
	assert.Equal(t, fin[:2], mergeByDue(nil, fin, 2))
	assert.Equal(t, prov, mergeByDue(prov, nil, 10))
	assert.Empty(t, mergeByDue(nil, nil, 10))
	assert.Empty(t, mergeByDue(prov, fin, 0))
	// a claim that changed state between the two statements is in both halves: kept once
	moved := at(2, "01M")
	assert.Equal(t, []ObservationCursor{at(1, "01A"), moved, at(3, "01B")},
		mergeByDue([]ObservationCursor{at(1, "01A"), moved, at(3, "01B")}, []ObservationCursor{moved}, 3))
}
