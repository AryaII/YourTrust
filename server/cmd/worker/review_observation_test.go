package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/review"
)

// TestFR_RV_4_ObservationScanAndSettlerRegistered: the worker runs the C4 scan and the reputation-settler group, and
// events/topics.yaml has that group on claim.events with the one event the handler reads.
func TestFR_RV_4_ObservationScanAndSettlerRegistered(t *testing.T) {
	names := map[string]bool{}
	for _, j := range jobs {
		names[j.Name] = true
	}
	require.True(t, names[jobReviewObservation], "job %s registered", jobReviewObservation)
	require.True(t, names[review.GroupReputationSettler], "job %s registered", review.GroupReputationSettler)
	require.Equal(t, []string{"reputation.settlement_requested"},
		topicGroupEvents(t, topicClaimEvents, review.GroupReputationSettler))
}
