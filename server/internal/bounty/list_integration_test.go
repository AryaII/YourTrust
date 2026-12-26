//go:build integration

package bounty

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// list calls listBounties as user ("" = guest). The harness Directory only knows this harness's claims, so the
// domain filter "health" isolates the test from bounties other tests left in the shared database.
func (h *harness) list(user, query string) *httptest.ResponseRecorder {
	return h.call(context.Background(), http.MethodGet, "/api/v1/bounties?domain=health"+query, user, "", nil)
}

func (h *harness) listIDs(user, query string) (oapi.BountyPage, []string) {
	h.t.Helper()
	w := h.list(user, query)
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	p := decode[oapi.BountyPage](h.t, w)
	out := []string{}
	for _, it := range p.Items {
		out = append(out, it.Id)
	}
	return p, out
}

// hall publishes four bounties one minute apart: b1 open, b2 cancelled, b3 in_progress, b4 open.
func (h *harness) hall() (b1, b2, b3, b4 string) {
	h.t.Helper()
	_, b1 = h.publishOn(h.newClaim(false))
	h.clk.Advance(time.Minute)
	var p2 string
	p2, b2 = h.publishOn(h.newClaim(false))
	require.Equal(h.t, http.StatusOK, h.cancel(p2, newKey(), b2).Code)
	h.clk.Advance(time.Minute)
	_, b3 = h.publishOn(h.newClaim(false))
	h.takeOn(b3)
	h.clk.Advance(time.Minute)
	_, b4 = h.publishOn(h.newClaim(false))
	return
}

// CI-C-004 (2)(5): newest first; no status parameter means every status; a guest sees the cards.
func TestFR_BT_1_ListBountiesNewestFirstAllStatuses_Integration(t *testing.T) {
	h := newHarness(t)
	b1, b2, b3, b4 := h.hall()

	p, got := h.listIDs("", "")
	assert.Equal(t, []string{b4, b3, b2, b1}, got)
	require.NotNil(t, p.Total)
	assert.Equal(t, 4, *p.Total)
	assert.False(t, p.HasMore)
	assert.Equal(t, 1, p.Page)
	assert.Equal(t, 20, p.PageSize)
	statuses := []oapi.BountySummaryStatus{}
	for _, it := range p.Items {
		statuses = append(statuses, it.Status)
	}
	assert.Equal(t, []oapi.BountySummaryStatus{"open", "in_progress", "cancelled", "open"}, statuses)

	// card fields: claim reference, poster nickname, money and times as stored
	it := p.Items[0]
	c := h.dir.claims[it.Claim.Id]
	assert.Equal(t, oapi.ClaimRef{Id: c.ID, Title: c.Title, Domain: oapi.Domain(c.Domain)}, it.Claim)
	assert.Equal(t, nickOf(it.Poster.Id), it.Poster.Nickname)
	assert.Equal(t, oapi.Points(10), it.Reward)
	assert.Equal(t, oapi.BountySummaryModeHuman, it.Mode)
	assert.Equal(t, h.clk.Now(), it.CreatedAt)
	assert.Equal(t, h.clk.Now().Add(48*time.Hour), it.Deadline)

	// a logged-in caller sees the same list
	_, got = h.listIDs(h.user(), "")
	assert.Equal(t, []string{b4, b3, b2, b1}, got)

	// a status filter keeps the order
	_, got = h.listIDs("", "&status=open")
	assert.Equal(t, []string{b4, b1}, got)
	_, got = h.listIDs("", "&status=cancelled")
	assert.Equal(t, []string{b2}, got)
	p, got = h.listIDs("", "&status=completed")
	assert.Empty(t, got)
	assert.NotNil(t, p.Items) // [] not null
	assert.Equal(t, 0, *p.Total)
}

// Pages are stable: bounties with the same created_at are ordered by id descending, and paging walks the list
// without gaps or repeats.
func TestFR_BT_1_ListBountiesStablePaging_Integration(t *testing.T) {
	h := newHarness(t)
	b1, b2, b3, b4 := h.hall()
	// b1 and b3 get the same created_at as b2
	_, err := h.pool.Exec(context.Background(),
		`UPDATE bounties SET created_at = (SELECT created_at FROM bounties WHERE id = $1) WHERE id IN ($2, $3)`, b2, b1, b3)
	require.NoError(t, err)
	same := []string{b1, b2, b3}
	for i := range same { // id descending among equals
		for j := i + 1; j < len(same); j++ {
			if same[j] > same[i] {
				same[i], same[j] = same[j], same[i]
			}
		}
	}
	want := append([]string{b4}, same...)

	_, all := h.listIDs("", "")
	assert.Equal(t, want, all)

	p1, got1 := h.listIDs("", "&page=1&page_size=2")
	p2, got2 := h.listIDs("", "&page=2&page_size=2")
	p3, got3 := h.listIDs("", "&page=3&page_size=2")
	assert.Equal(t, want[:2], got1)
	assert.Equal(t, want[2:], got2)
	assert.Empty(t, got3)
	assert.True(t, p1.HasMore)
	assert.False(t, p2.HasMore)
	assert.False(t, p3.HasMore)
	assert.Equal(t, 4, *p1.Total)
	for i := 0; i < 3; i++ { // the same request twice gives the same page
		_, again := h.listIDs("", "&page=1&page_size=2")
		assert.Equal(t, got1, again)
	}
}

// The order key is created_at, not the id: ULIDs follow real time, so make created_at disagree with id order (the
// oldest id gets the newest created_at, the newest id the oldest) and the list must follow created_at.
func TestFR_BT_1_ListBountiesOrderIsCreatedAtNotID_Integration(t *testing.T) {
	h := newHarness(t)
	b1, b2, b3, b4 := h.hall() // ids ascend b1 < b2 < b3 < b4
	require.Less(t, b1, b4)
	_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET created_at = $2 WHERE id = $1`, b1, h.clk.Now().Add(time.Hour))
	require.NoError(t, err)
	_, err = h.pool.Exec(context.Background(), `UPDATE bounties SET created_at = $2 WHERE id = $1`, b4, h.clk.Now().Add(-time.Hour))
	require.NoError(t, err)

	_, got := h.listIDs("", "")
	assert.Equal(t, []string{b1, b3, b2, b4}, got)
	_, got = h.listIDs("", "&status=open")
	assert.Equal(t, []string{b1, b4}, got)
}

// Malformed query parameters: 400 VALIDATION_FAILED naming each field; a sent but invalid token is 401 even on
// this guest-callable read (CI-044).
func TestFR_BT_1_ListBountiesValidation_Integration(t *testing.T) {
	h := newHarness(t)
	for _, tc := range []struct{ query, field string }{
		{"/api/v1/bounties?status=done", "status"},
		{"/api/v1/bounties?status=", "status"},
		{"/api/v1/bounties?domain=sports", "domain"},
		{"/api/v1/bounties?page=0", "page"},
		{"/api/v1/bounties?page=x", "page"},
		{"/api/v1/bounties?page=10001", "page"},
		{"/api/v1/bounties?page_size=0", "page_size"},
		{"/api/v1/bounties?page_size=51", "page_size"},
		{"/api/v1/bounties?mode=robot", "mode"},
		{"/api/v1/bounties?mode=", "mode"},
		{"/api/v1/bounties?mode=HUMAN", "mode"},
		{"/api/v1/bounties?sort=oldest", "sort"},
		{"/api/v1/bounties?sort=", "sort"},
		{"/api/v1/bounties?mine=all", "mine"},
		{"/api/v1/bounties?mine=", "mine"},
	} {
		w := h.call(context.Background(), http.MethodGet, tc.query, "", "", nil)
		require.Equal(t, http.StatusBadRequest, w.Code, tc.query)
		assert.Equal(t, string(oapi.VALIDATIONFAILED), errCode(t, w), tc.query)
		assert.Equal(t, []string{tc.field}, errFields(t, w), tc.query)
	}
	w := h.call(context.Background(), http.MethodGet, "/api/v1/bounties?status=x&page_size=99", "", "", nil)
	assert.ElementsMatch(t, []string{"status", "page_size"}, errFields(t, w))

	w = h.call(context.Background(), http.MethodGet, "/api/v1/bounties", "not-a-token", "", nil)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, string(oapi.UNAUTHENTICATED), errCode(t, w))

	// a domain without claims: empty page, total 0
	w = h.call(context.Background(), http.MethodGet, "/api/v1/bounties?domain=finance", "", "", nil)
	require.Equal(t, http.StatusOK, w.Code)
	p := decode[oapi.BountyPage](t, w)
	assert.Empty(t, p.Items)
	assert.Equal(t, 0, *p.Total)
}

// The list holds one connection for its transaction and the Directory runs on it: with a pool of 2 connections, 12
// concurrent lists all answer 200 (AGENTS.md §8).
func TestFR_BT_1_ListBountiesPoolBound_Integration(t *testing.T) {
	h := buildHarnessPool(t, true, 2)
	h.hall()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	codes := make([]int, 12)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = h.call(ctx, http.MethodGet, "/api/v1/bounties?domain=health", "", "", nil).Code
		}(i)
	}
	wg.Wait()
	for i, c := range codes {
		assert.Equal(t, http.StatusOK, c, "request %d", i)
	}
}
