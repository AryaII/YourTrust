package claim

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
)

type countingJob struct {
	calls [][]string
	err   error
}

func (j *countingJob) Recompute(_ context.Context, claimIDs []string) (HotRun, error) {
	j.calls = append(j.calls, claimIDs)
	return HotRun{}, j.err
}

func hotRecord(v string) kafka.Record { return kafka.Record{Topic: "claim.events", Value: []byte(v)} }

func hotEvent(eventType, aggType, aggID string) kafka.Record {
	return hotRecord(`{"event_id":"0b6f8d3e-2f4c-4c39-9d43-8a0f5f1e2a77","event_type":"` + eventType +
		`","aggregate_type":"` + aggType + `","aggregate_id":"` + aggID + `","payload":{}}`)
}

// TestNfrCons_HotUpdaterRecomputesTouchedClaim: each participation event of events/topics.yaml recomputes exactly
// the claim it names; the other events of claim.events are skipped without a recompute.
func TestNfrCons_HotUpdaterRecomputesTouchedClaim(t *testing.T) {
	id := ids.NewULID()
	for _, typ := range []string{"vote.cast", "comment.created", "evidence.submitted", "claim.folded", "claim.restored"} {
		j := &countingJob{}
		h := &HotUpdater{Job: j}
		require.NoError(t, h.Handle(context.Background(), hotEvent(typ, "claim", id)), typ)
		require.Equal(t, [][]string{{id}}, j.calls, typ)
	}
	for _, typ := range []string{"claim.created", "claim.source_bound", "claim.status_changed", "review.panel_opened"} {
		j := &countingJob{}
		require.NoError(t, (&HotUpdater{Job: j}).Handle(context.Background(), hotEvent(typ, "claim", id)), typ)
		require.Empty(t, j.calls, typ+": not a hot-score-updater event")
	}
}

// TestNfrCons_HotUpdaterBadRecordIsPermanent: a record that can never be applied is permanent (logged and skipped by
// the consumer, so it does not block the partition) and recomputes nothing.
func TestNfrCons_HotUpdaterBadRecordIsPermanent(t *testing.T) {
	for name, r := range map[string]kafka.Record{
		"not json":        hotRecord(`{`),
		"no event_id":     hotRecord(`{"event_type":"vote.cast","aggregate_type":"claim","aggregate_id":"` + ids.NewULID() + `"}`),
		"no event_type":   hotRecord(`{"event_id":"x","aggregate_type":"claim","aggregate_id":"` + ids.NewULID() + `"}`),
		"other aggregate": hotEvent("vote.cast", "bounty", ids.NewULID()),
		"bad claim id":    hotEvent("vote.cast", "claim", "not-a-ulid"),
	} {
		j := &countingJob{}
		err := (&HotUpdater{Job: j}).Handle(context.Background(), r)
		require.Error(t, err, name)
		require.True(t, kafka.IsPermanent(err), name)
		require.Empty(t, j.calls, name)
	}
}

// TestNfrCons_HotUpdaterDatabaseErrorIsRetried: a failed recompute (PostgreSQL down) is transient, so the consumer
// retries and does not commit the offset: the event is not lost.
func TestNfrCons_HotUpdaterDatabaseErrorIsRetried(t *testing.T) {
	j := &countingJob{err: errors.New("hot: begin: connection refused")}
	err := (&HotUpdater{Job: j}).Handle(context.Background(), hotEvent("vote.cast", "claim", ids.NewULID()))
	require.Error(t, err)
	require.False(t, kafka.IsPermanent(err))
}
