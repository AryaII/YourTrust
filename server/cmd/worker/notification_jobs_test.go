package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/notification"
)

// TestFR_AC_5_NotifierGroupsMatchTopics: each notifier group reads the topic events/topics.yaml gives it, and every
// event it makes notifications from is one that file lists for the group; all three jobs are registered.
func TestFR_AC_5_NotifierGroupsMatchTopics(t *testing.T) {
	registered := map[string]bool{}
	for _, j := range jobs {
		registered[j.Name] = true
	}
	for group, topic := range notificationTopics {
		listed := topicGroupEvents(t, topic, group)
		got := notification.EventsOf(group)
		require.NotEmpty(t, got, group)
		require.Subset(t, listed, got, "%s reads only events listed for it in events/topics.yaml", group)
		require.True(t, registered[group], "job %s registered", group)
	}
	require.Len(t, notificationTopics, 3)
}
