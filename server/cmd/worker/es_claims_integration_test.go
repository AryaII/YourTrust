//go:build integration

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// esDoc reads one document behind alias with plain HTTP (found, external version, status).
func esDoc(t *testing.T, base, alias, id string) (found bool, version int64, status string) {
	t.Helper()
	res, err := http.Get(base + "/" + alias + "/_doc/" + id)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	var d struct {
		Found   bool  `json:"found"`
		Version int64 `json:"_version"`
		Source  struct {
			Status string `json:"status"`
		} `json:"_source"`
	}
	require.NoError(t, json.NewDecoder(res.Body).Decode(&d))
	return d.Found, d.Version, d.Source.Status
}

func esDelete(base, index string) {
	req, _ := http.NewRequest(http.MethodDelete, base+"/"+index, nil)
	if res, err := http.DefaultClient.Do(req); err == nil {
		_ = res.Body.Close()
	}
}

func claimEvent(eventType, claimID string) kafka.Record {
	v, _ := json.Marshal(map[string]any{
		"event_id": uuid.NewString(), "event_type": eventType, "event_version": 1, "occurred_at": "2026-12-23T10:00:00Z",
		"aggregate_type": "claim", "aggregate_id": claimID, "producer": "server", "payload": map[string]any{},
	})
	return kafka.Record{Topic: "claim.events", Key: []byte(claimID), Value: v}
}

// TestNfrEs_IndexerFollowsClaimVersion_Integration: the es-indexer-claims handler creates the alias on first use,
// indexes a new claim, follows a fold (version 2), ignores a redelivered older event (the document stays at the newest
// version), skips events it does not consume, and treats an unknown claim as permanent.
func TestNfrEs_IndexerFollowsClaimVersion_Integration(t *testing.T) {
	base := os.Getenv("YT_TEST_ES_URL")
	if base == "" {
		t.Skip("YT_TEST_ES_URL not set")
	}
	pool := testenv.PG(t)
	ctx := context.Background()
	es, err := claim.NewESClient(base)
	require.NoError(t, err)
	alias := claim.ClaimsAlias(ns.NS(os.Getenv("YT_NS"))) + "_w" + strings.ToLower(ids.NewULID())
	t.Cleanup(func() { esDelete(base, alias+"_v1") })
	h := &esClaimIndexer{Index: claim.ESIndex{ES: es, Alias: alias}, DB: pool, Log: logging.NewTo(io.Discard, "worker", "error")}

	c := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false)
	created := claimEvent("claim.created", c.ID)
	require.NoError(t, h.Handle(ctx, created))
	found, v, st := esDoc(t, base, alias, c.ID)
	require.True(t, found, "alias created on first use and the claim indexed")
	require.EqualValues(t, 1, v)
	require.Equal(t, "normal", st)

	// a fold done by the claim's own state change (it bumps version); the indexer copies the row, not the event
	_, err = pool.Exec(ctx, `UPDATE claims SET status = 'folded', version = version + 1, updated_at = now() WHERE id = $1`, c.ID)
	require.NoError(t, err)
	require.NoError(t, h.Handle(ctx, claimEvent("claim.folded", c.ID)))
	_, v, st = esDoc(t, base, alias, c.ID)
	require.EqualValues(t, 2, v)
	require.Equal(t, "folded", st)

	require.NoError(t, h.Handle(ctx, created), "redelivery: same row, same version, no error")
	require.NoError(t, h.Handle(ctx, claimEvent("evidence.submitted", c.ID)))
	_, v, st = esDoc(t, base, alias, c.ID)
	require.EqualValues(t, 2, v, "never goes back")
	require.Equal(t, "folded", st)

	require.NoError(t, h.Handle(ctx, claimEvent("vote.cast", ids.NewULID())), "not consumed: nothing read")
	err = h.Handle(ctx, claimEvent("claim.created", ids.NewULID()))
	require.True(t, kafka.IsPermanent(err), "unknown claim: skipped, not retried forever")
}

// TestNfrEs_IndexerESDownIsTransient_Integration: with ES unreachable the handler returns a transient error, so the
// consumer retries and does not commit (nothing is lost; architecture §7 "ES 恢复后可以重放").
func TestNfrEs_IndexerESDownIsTransient_Integration(t *testing.T) {
	pool := testenv.PG(t)
	es, err := claim.NewESClient("http://127.0.0.1:1")
	require.NoError(t, err)
	h := &esClaimIndexer{Index: claim.ESIndex{ES: es, Alias: "yt_claims_none"}, DB: pool, Log: logging.NewTo(io.Discard, "worker", "error")}
	c := testenv.NewClaim(t, pool, testenv.NewUser(t, pool, "human"), false)
	err = h.Handle(context.Background(), claimEvent("claim.created", c.ID))
	require.Error(t, err)
	require.False(t, kafka.IsPermanent(err))
}
