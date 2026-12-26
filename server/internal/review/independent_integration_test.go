//go:build integration

package review

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// Independent evidence (C1, CI-B-018; the note after docs/state-machines.md §3): the entry condition needs at least
// review.min_evidence (2) distinct authors AND as many distinct sources among the claim's active evidence. Every case
// is checked on both C1 paths, which share one rule (Service.open): the after-commit attempt (AfterEvidence) and the
// scan (ReviewEntryCandidates, then Open under the claim lock).

// item adds an active evidence item by author on claimID: with the link url, or with one material and no link when
// url is "".
func (h *harness) item(claimID, author, url string) string {
	h.t.Helper()
	id := ids.NewULID()
	var src *string
	if url != "" {
		src = &url
	}
	h.exec(`INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url, has_material, created_at, updated_at)
		VALUES ($1, $2, $3, 'support', '测试证据', $4, $5, $6, $6)`, id, claimID, author, src, src == nil, h.clk.Now())
	if src == nil {
		h.exec(`INSERT INTO evidence_materials (id, evidence_id, object_key, mime, size_bytes) VALUES ($1, $2, $3, 'image/png', 1024)`,
			ids.NewULID(), id, "evidence/"+author+"/"+ids.NewULID())
	}
	return id
}

// candidate reports whether the scan's candidate query lists claimID (min_evidence 2; the whole set).
func (h *harness) candidate(claimID string) bool {
	h.t.Helper()
	cfg, err := h.svc.LoadConfig(context.Background())
	require.NoError(h.t, err)
	require.EqualValues(h.t, 2, cfg.MinEvidence)
	got, _, err := claim.ReviewEntryCandidates(context.Background(), h.pool, cfg.MinEvidence, 100000, claim.EntryCursor{})
	require.NoError(h.t, err)
	for _, id := range got {
		if id == claimID {
			return true
		}
	}
	return false
}

// requireNotIndependent: neither C1 path opens a panel; the claim stays no_verdict.
func (h *harness) requireNotIndependent(claimID string) {
	h.t.Helper()
	h.svc.AfterEvidence(context.Background(), claimID)
	assert.Equal(h.t, SkipFewEvidence, h.open(claimID).Skip)
	st, _, _ := h.state(claimID)
	assert.Equal(h.t, "no_verdict", st)
	assert.Zero(h.t, h.count(`SELECT count(*) FROM review_panels WHERE claim_id = $1`, claimID))
}

// requireOpened: the claim is in_review with exactly one open panel.
func (h *harness) requireOpened(claimID string) {
	h.t.Helper()
	st, _, _ := h.state(claimID)
	assert.Equal(h.t, "in_review", st)
	assert.Equal(h.t, 1, h.count(`SELECT count(*) FROM review_panels WHERE claim_id = $1 AND status = 'open'`, claimID))
}

func newIndependentHarness(t *testing.T) *harness {
	h := newHarness(t, 0)
	for range 3 {
		h.reviewer("health", 80)
	}
	return h
}

// TestFR_RV_3_IndependentEvidence_TwoItemsOneAuthor_Integration: two items by one author with two different links
// count once; a second author's item opens the review.
func TestFR_RV_3_IndependentEvidence_TwoItemsOneAuthor_Integration(t *testing.T) {
	h := newIndependentHarness(t)
	c, _ := h.claim()
	a := testenv.NewUser(t, h.pool, "human")
	h.item(c, a, "https://news.example.com/a/1")
	h.item(c, a, "https://gov.example.org/notice/2")
	assert.False(t, h.candidate(c), "one author: not a scan candidate")
	h.requireNotIndependent(c)

	h.item(c, testenv.NewUser(t, h.pool, "human"), "https://gov.example.org/notice/2")
	assert.True(t, h.candidate(c))
	h.svc.AfterEvidence(context.Background(), c)
	h.requireOpened(c)
}

// TestFR_RV_3_IndependentEvidence_TwoItemsOneLink_Integration: two authors citing one link count once; a second
// source opens the review, here through the scan.
func TestFR_RV_3_IndependentEvidence_TwoItemsOneLink_Integration(t *testing.T) {
	h := newIndependentHarness(t)
	c, _ := h.claim()
	h.item(c, testenv.NewUser(t, h.pool, "human"), "https://news.example.com/a/1")
	h.item(c, testenv.NewUser(t, h.pool, "human"), "https://news.example.com/a/1")
	assert.False(t, h.candidate(c), "one source: not a scan candidate")
	h.requireNotIndependent(c)

	h.item(c, testenv.NewUser(t, h.pool, "human"), "https://news.example.com/a/2")
	assert.True(t, h.candidate(c))
	assert.Equal(t, 1, h.scanOne(c).Opened, "the scan opens it")
	h.requireOpened(c)
}

// TestFR_RV_3_IndependentEvidence_LinkDiffersOnlyByNormalisation_Integration: links that differ only in what
// testdata/url_normalize.json removes (scheme and host case, www., default port, utm_* and listed keys, fragment) are
// one source. The scan's SQL compares stored links, so it lists the claim; Open, under the claim lock, applies the
// exact rule and skips it: both paths reach the same answer.
func TestFR_RV_3_IndependentEvidence_LinkDiffersOnlyByNormalisation_Integration(t *testing.T) {
	h := newIndependentHarness(t)
	c, _ := h.claim()
	h.item(c, testenv.NewUser(t, h.pool, "human"), "https://news.example.com/a/1")
	h.item(c, testenv.NewUser(t, h.pool, "human"), "https://WWW.News.Example.com:443/a/1?utm_source=wx&spm=x#comments")
	assert.True(t, h.candidate(c), "stored links differ: the SQL step lists it")
	h.requireNotIndependent(c)
	scan := h.scanOne(c)
	assert.Equal(t, []int{1, 0}, []int{scan.Checked, scan.Opened}, "the scan checks it and opens nothing")
	st, _, _ := h.state(c)
	assert.Equal(t, "no_verdict", st)
}

// scanOne runs one scan of limit 1 positioned on claimID, whose newest evidence was created at the fake clock's now:
// the cursor (now, "ZZ…") lists claims with newest evidence at or before now, claimID first. A scan of the whole
// shared database would open panels on other tests' claims.
func (h *harness) scanOne(claimID string) ScanResult {
	h.t.Helper()
	res, err := h.svc.Scan(context.Background(), 1, claim.EntryCursor{Latest: h.clk.Now(), ID: "ZZZZZZZZZZZZZZZZZZZZZZZZZZ"})
	require.NoError(h.t, err)
	require.Equal(h.t, claimID, res.Next.ID, "the scan took this claim")
	return res
}

// TestFR_RV_3_IndependentEvidence_FoldedItem_Integration: a folded item is neither an author nor a source; restoring
// the count with a new active item opens the review.
func TestFR_RV_3_IndependentEvidence_FoldedItem_Integration(t *testing.T) {
	h := newIndependentHarness(t)
	c, _ := h.claim()
	h.item(c, testenv.NewUser(t, h.pool, "human"), "https://news.example.com/a/1")
	folded := h.item(c, testenv.NewUser(t, h.pool, "human"), "https://gov.example.org/notice/2")
	h.exec(`UPDATE evidences SET status = 'folded' WHERE id = $1`, folded)
	assert.False(t, h.candidate(c))
	h.requireNotIndependent(c)

	h.item(c, testenv.NewUser(t, h.pool, "human"), "https://gov.example.org/notice/3")
	h.svc.AfterEvidence(context.Background(), c)
	h.requireOpened(c)
}

// TestFR_RV_3_IndependentEvidence_MaterialsOnly_Integration: items with materials and no link are each a source of
// their own: two authors open the review; one author with two such items does not.
func TestFR_RV_3_IndependentEvidence_MaterialsOnly_Integration(t *testing.T) {
	h := newIndependentHarness(t)
	one, _ := h.claim()
	a := testenv.NewUser(t, h.pool, "human")
	h.item(one, a, "")
	h.item(one, a, "")
	assert.False(t, h.candidate(one))
	h.requireNotIndependent(one)

	two, _ := h.claim()
	h.item(two, testenv.NewUser(t, h.pool, "human"), "")
	h.item(two, testenv.NewUser(t, h.pool, "human"), "")
	assert.True(t, h.candidate(two))
	h.svc.AfterEvidence(context.Background(), two)
	h.requireOpened(two)
}

// TestFR_RV_3_IndependentEvidence_InReviewStays_Integration: a claim already in_review under the old count (two items
// by one author) keeps its panel: the rule decides new entries only (C1 runs from no_verdict).
func TestFR_RV_3_IndependentEvidence_InReviewStays_Integration(t *testing.T) {
	h := newIndependentHarness(t)
	c, tasks := h.openPanel()
	a := testenv.NewUser(t, h.pool, "human")
	h.exec(`UPDATE evidences SET status = 'folded' WHERE claim_id = $1`, c) // now no independent evidence at all
	h.clk.Advance(time.Second)
	h.item(c, a, "https://news.example.com/a/1")
	h.item(c, a, "https://news.example.com/a/1")
	assert.Equal(t, SkipState, h.open(c).Skip)
	h.svc.AfterEvidence(context.Background(), c)
	h.requireOpened(c)
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM review_panels WHERE claim_id = $1`, c), "no second panel")
	assert.Len(t, tasks, 3)
	assert.Equal(t, 3, h.count(`SELECT count(*) FROM review_votes t JOIN review_panels p ON p.id = t.panel_id
		WHERE p.claim_id = $1 AND t.status <> 'recused'`, c), "the panel keeps its 3 reviewers")
}
