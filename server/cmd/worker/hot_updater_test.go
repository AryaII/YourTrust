package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim"
)

// TestNfrCons_HotEventsMatchTopics: the events hot-score-updater acts on are exactly the ones events/topics.yaml lists
// for that group.
func TestNfrCons_HotEventsMatchTopics(t *testing.T) {
	require.ElementsMatch(t, topicGroupEvents(t, topicClaimEvents, claim.GroupHotScoreUpdater), claim.HotEvents())
}
