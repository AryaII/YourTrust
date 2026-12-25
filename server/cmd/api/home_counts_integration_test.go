//go:build integration

package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_PL_1_SummaryCounts_Integration (CI-C-010 (2)(3)): lookupClaims on the production wiring answers
// sources_count, recent_participants and recent_evidence on the exact claims and on the related candidates, as every
// other operation that returns a ClaimSummary does.
func TestFR_PL_1_SummaryCounts_Integration(t *testing.T) {
	l := newLookupEnv(t, nil)
	ctx := context.Background()
	m := marker()
	title := "网传某地井水含重金属超标 " + m
	id := l.claim(title, 1, false)
	page := "https://news.example.com/counts/" + m
	l.bind(id, page)
	voter, author := testenv.NewUser(t, l.pool, "human"), testenv.NewUser(t, l.pool, "human")
	_, err := l.pool.Exec(ctx, `INSERT INTO votes (id, claim_id, user_id, kind, value) VALUES ($1, $2, $3, 'like', 'like')`,
		ids.NewULID(), id, voter)
	require.NoError(t, err)
	_, err = l.pool.Exec(ctx, `INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url) VALUES ($1, $2, $3, 'support', '证据', 'https://example.com/e')`,
		ids.NewULID(), id, author)
	require.NoError(t, err)

	want := func(label string, s oapi.ClaimSummary) {
		t.Helper()
		require.NotNil(t, s.SourcesCount, label)
		require.NotNil(t, s.RecentParticipants, label)
		require.NotNil(t, s.RecentEvidence, label)
		require.Equal(t, []int{1, 2, 1}, []int{*s.SourcesCount, *s.RecentParticipants, *s.RecentEvidence}, label)
	}
	r := l.lookup(map[string]any{"url": page})
	require.Equal(t, oapi.LookupResponseResultTypeExact, r.ResultType)
	require.Len(t, r.Exact, 1)
	want("exact", r.Exact[0])

	r = l.lookup(map[string]any{"title": title})
	require.Equal(t, oapi.LookupResponseResultTypeRelated, r.ResultType)
	found := false
	for _, c := range r.Candidates {
		if c.Claim.Id == id {
			want("related", c.Claim)
			found = true
		}
	}
	require.True(t, found)
}
