package claim

// hot_updater.go: the handler of consumer group hot-score-updater (events/topics.yaml, architecture §6 热度榜): every
// participation event of claim.events recomputes that claim's hot_score and rebuilds the ZSET, so the hot list follows
// a vote within seconds (PRD 9 一致性: 热度最终一致 ≤ 5 秒, NFR-CONS part (b)) instead of waiting for the minute job.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
)

// GroupHotScoreUpdater is the consumer group name of events/topics.yaml.
const GroupHotScoreUpdater = "hot-score-updater"

// hotEvents are the events of claim.events the group consumes (events/topics.yaml); the others are skipped.
var hotEvents = map[string]bool{
	"evidence.submitted": true, "vote.cast": true, "comment.created": true, "claim.folded": true, "claim.restored": true,
}

// HotEvents lists the consumed event types (cmd/worker checks them against events/topics.yaml).
func HotEvents() []string {
	out := make([]string, 0, len(hotEvents))
	for e := range hotEvents {
		out = append(out, e)
	}
	return out
}

// HotRecomputer is what the handler needs from HotJob (a test may count the calls).
type HotRecomputer interface {
	Recompute(ctx context.Context, claimIDs []string) (HotRun, error)
}

// HotUpdater is the hot-score-updater handler.
//
// It copies nothing out of the event: it recomputes the claim from the PostgreSQL rows (HotJob.Recompute with the one
// id), so the order of events does not matter and a redelivered event writes the same values (the second run finds
// them equal and updates no row). Being idempotent by itself, it keeps no processed_events row (architecture §8, as
// es-indexer-claims). A database error is transient (the consumer retries and does not commit); a Redis failure is
// not an error at all (Recompute logs it, PostgreSQL is updated, getHotClaims falls back, E35). A malformed event is
// permanent: logged and skipped, the minute job covers that claim within hot.recompute_seconds anyway.
//
// An event that occurred more than MaxAge ago is skipped without a recompute: the minute job (every
// hot.recompute_seconds ≤ 60 s, and once when the worker starts) has read that row from PostgreSQL since. So a new
// consumer group, which starts at the first offset, or a consumer catching up after an outage replays the backlog at
// the cost of parsing it, not one recompute per old event, and the live events behind it are not delayed.
type HotUpdater struct {
	Job    HotRecomputer
	Clock  clock.Clock   // nil = no age check
	MaxAge time.Duration // 0 = HotEventMaxAge
	Log    *slog.Logger
}

// HotEventMaxAge is the default MaxAge: two periods of the minute job at its upper bound (60 s).
const HotEventMaxAge = 2 * time.Minute

// hotEnvelope is the part of the domain envelope the handler reads.
type hotEnvelope struct {
	EventID       string    `json:"event_id"`
	EventType     string    `json:"event_type"`
	AggregateType string    `json:"aggregate_type"`
	AggregateID   string    `json:"aggregate_id"`
	OccurredAt    time.Time `json:"occurred_at"`
}

// Handle implements kafka.Handler.
func (h *HotUpdater) Handle(ctx context.Context, r kafka.Record) error {
	var env hotEnvelope
	if err := json.Unmarshal(r.Value, &env); err != nil {
		return kafka.Permanent(errors.New("hot-score-updater: envelope is not JSON"))
	}
	if env.EventID == "" || env.EventType == "" {
		return kafka.Permanent(errors.New("hot-score-updater: envelope without event_id or event_type"))
	}
	if !hotEvents[env.EventType] {
		return nil
	}
	maxAge := h.MaxAge
	if maxAge <= 0 {
		maxAge = HotEventMaxAge
	}
	if h.Clock != nil && !env.OccurredAt.IsZero() && h.Clock.Now().Sub(env.OccurredAt) > maxAge {
		return nil // covered by a minute-job run since (see HotUpdater)
	}
	if env.AggregateType != "claim" || !ids.ValidULID(env.AggregateID) {
		return kafka.Permanent(fmt.Errorf("hot-score-updater: %s without a claim aggregate", env.EventType))
	}
	run, err := h.Job.Recompute(ctx, []string{env.AggregateID})
	if err != nil {
		return fmt.Errorf("hot-score-updater: %w", err)
	}
	if h.Log != nil {
		h.Log.DebugContext(ctx, "hot score recomputed", "event_type", env.EventType, "claim_id", env.AggregateID,
			"updated", run.Updated, "redis", run.Redis)
	}
	return nil
}
