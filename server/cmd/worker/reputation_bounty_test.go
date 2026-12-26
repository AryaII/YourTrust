package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
)

// TestFR_RV_7_ReputationBountyRegistered: the worker runs the reputation-bounty group, and events/topics.yaml has it
// on bounty.events with the one event the handler reads (CI-B-016 (1)).
func TestFR_RV_7_ReputationBountyRegistered(t *testing.T) {
	var found bool
	for _, j := range jobs {
		found = found || j.Name == account.GroupReputationBounty
	}
	require.True(t, found, "job %s registered", account.GroupReputationBounty)
	require.Equal(t, []string{"bounty.status_changed"}, topicGroupEvents(t, topicBountyEvents, account.GroupReputationBounty))
}
