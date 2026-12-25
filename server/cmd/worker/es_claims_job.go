package main

// Agent B: the es-indexer-claims consumer group of events/topics.yaml (NFR-ES) and the one-off command
// `worker reindex-claims` that rebuilds the index from PostgreSQL. Registered from init.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// Names from events/topics.yaml.
const (
	groupESIndexerClaims = "es-indexer-claims"
	topicClaimEvents     = "claim.events"
	cmdReindexClaims     = "reindex-claims"
)

// esIndexedEvents are the events of claim.events the group consumes (events/topics.yaml). Every one of them leads to
// the same action: read the claim row and write its document. The other events of the topic are skipped.
var esIndexedEvents = map[string]bool{
	"claim.created": true, "claim.status_changed": true, "claim.folded": true, "claim.restored": true,
	"evidence.submitted": true,
}

func init() {
	register(Job{Name: groupESIndexerClaims, Run: runESIndexerClaims})
	registerCommand(cmdReindexClaims, runReindexClaims)
}

func runESIndexerClaims(ctx context.Context, d Deps) error {
	if d.Cfg.ESURL == "" {
		d.Log.Warn("es-indexer-claims: YT_ES_URL empty, job not started")
		return nil
	}
	es, err := claim.NewESClient(d.Cfg.ESURL)
	if err != nil {
		return err
	}
	n := ns.NS(d.Cfg.NS)
	f := kafka.NewReader(d.Cfg.KafkaBrokers, n.Topic(topicClaimEvents), n.Group(groupESIndexerClaims))
	defer func() { _ = f.Close() }()
	log := d.Log.With("job", groupESIndexerClaims)
	h := &esClaimIndexer{Index: claim.ESIndex{ES: es, Alias: claim.ClaimsAlias(n)}, DB: d.Pool, Log: log}
	c := &kafka.Consumer{Group: groupESIndexerClaims, Fetcher: f, Handle: h.Handle, Log: log, DLQ: d.DLQ}
	return c.Run(ctx)
}

// esClaimIndexer is the handler of group es-indexer-claims.
//
// It does not copy fields out of the event: it reads the claim row from PostgreSQL and writes the whole document
// with claims.version as the external version. So the order of events does not matter, a redelivered event rewrites
// the same document (ES answers version conflict, counted as stale, not an error), and an older write can never
// replace a newer one, also not one from a rebuild running at the same time. Because the write is idempotent by
// version, the handler keeps no processed_events row (architecture §8: an overwrite that is idempotent by itself needs
// no dedupe table), and it has no database transaction to put one in.
//
// ES down: the error is transient, the consumer retries (1 s, 5 s, 30 s, then every 30 s) and does not commit, so the
// partition waits and nothing is lost; searches meanwhile use PostgreSQL. A malformed event, an unknown claim, or an
// ES answer that can never succeed (claim.ESPermanent: a 4xx such as a mapping refusal) is permanent: logged at ERROR
// and skipped; make es-reindex repairs the index afterwards.
type esClaimIndexer struct {
	Index   claim.ESIndex
	DB      claimdb.DBTX
	Log     *slog.Logger
	ensured atomic.Bool // the alias is known to exist
}

// indexEnvelope is the part of the domain envelope the indexer reads.
type indexEnvelope struct {
	EventID       uuid.UUID `json:"event_id"`
	EventType     string    `json:"event_type"`
	AggregateType string    `json:"aggregate_type"`
	AggregateID   string    `json:"aggregate_id"`
}

// Handle implements kafka.Handler.
func (h *esClaimIndexer) Handle(ctx context.Context, r kafka.Record) error {
	var env indexEnvelope
	if err := json.Unmarshal(r.Value, &env); err != nil {
		return kafka.Permanent(errors.New("es-indexer-claims: envelope is not JSON"))
	}
	if env.EventID == uuid.Nil || env.EventType == "" {
		return kafka.Permanent(errors.New("es-indexer-claims: envelope without event_id or event_type"))
	}
	if !esIndexedEvents[env.EventType] {
		return nil
	}
	if env.AggregateType != "claim" || !ids.ValidULID(env.AggregateID) {
		return kafka.Permanent(fmt.Errorf("es-indexer-claims: %s without a claim aggregate", env.EventType))
	}
	doc, err := claim.IndexDocByID(ctx, h.DB, env.AggregateID)
	if errors.Is(err, pgx.ErrNoRows) {
		return kafka.Permanent(fmt.Errorf("es-indexer-claims: claim %s not found", env.AggregateID))
	}
	if err != nil {
		return fmt.Errorf("es-indexer-claims: read claim: %w", err)
	}
	if !h.ensured.Load() {
		if err := h.Index.EnsureAlias(ctx); err != nil {
			return fmt.Errorf("es-indexer-claims: ensure alias: %w", err)
		}
		h.ensured.Store(true)
	}
	res, err := h.Index.Index(ctx, []claim.IndexDoc{doc})
	if claim.ESPermanent(err) {
		// a document the mapping refuses, a malformed request: retrying cannot help and would block the partition.
		// Logged at ERROR by the consumer; fix the code or mapping, then make es-reindex.
		return kafka.Permanent(fmt.Errorf("es-indexer-claims: claim %s: %w", doc.ID, err))
	}
	if err != nil {
		h.ensured.Store(false) // the alias may have been dropped (ns-drop, a failed manual change): check again next try
		return fmt.Errorf("es-indexer-claims: %w", err)
	}
	h.Log.DebugContext(ctx, "claim indexed", "event_type", env.EventType, "claim_id", doc.ID, "version", doc.Version,
		"stale", res.Stale > 0)
	return nil
}

// runReindexClaims is `worker reindex-claims` (make es-reindex): rebuild the claims index from PostgreSQL and move
// the alias to it. It prints one JSON line with the result; it fails when the counts differ afterwards.
func runReindexClaims(ctx context.Context, d Deps) error {
	if d.Cfg.ESURL == "" {
		return errors.New("reindex-claims: YT_ES_URL is empty")
	}
	es, err := claim.NewESClient(d.Cfg.ESURL)
	if err != nil {
		return err
	}
	x := claim.ESIndex{ES: es, Alias: claim.ClaimsAlias(ns.NS(d.Cfg.NS))}
	st, err := x.Rebuild(ctx, d.Pool, clock.Real{}.Now())
	if err != nil {
		return err
	}
	d.Log.Info("claims index rebuilt", "alias", x.Alias, "index", st.Index, "loaded", st.Loaded, "caught_up", st.CaughtUp,
		"removed", st.Removed, "pg_claims", st.PGClaims, "es_claims", st.ESClaims)
	if st.PGClaims != st.ESClaims {
		return fmt.Errorf("reindex-claims: %d claims in PostgreSQL, %d documents in %s (claims created during the run are "+
			"indexed by es-indexer-claims; run again if the difference stays)", st.PGClaims, st.ESClaims, x.Alias)
	}
	return nil
}
