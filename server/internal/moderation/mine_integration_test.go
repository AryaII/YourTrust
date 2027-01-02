//go:build integration

package moderation

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type ticketPage struct {
	Items    []view `json:"items"`
	Page     int    `json:"page"`
	PageSize int    `json:"page_size"`
	Total    *int   `json:"total"`
	HasMore  bool   `json:"has_more"`
}

func (h *harness) mine(user, query string) ticketPage {
	h.t.Helper()
	w := h.do(http.MethodGet, "/api/v1/tickets/mine"+query, user, "", "")
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	h.schema("TicketPage", w.Body.Bytes())
	assert.Equal(h.t, "private, no-store", w.Header().Get("Cache-Control"))
	var p ticketPage
	require.NoError(h.t, json.Unmarshal(w.Body.Bytes(), &p))
	return p
}

// TestFR_MD_3_MyTicketsShowStage_Integration: 我的工单 lists the caller's tickets newest first, each with its current
// stage, status, created_at and due_at (contract schema). A report merged into someone else's ticket is listed for
// its reporter too; the reported user does not see the ticket (the reporter is anonymous to them). When the ticket
// moves on (human_review, then resolved and done), the list shows the new stage.
func TestFR_MD_3_MyTicketsShowStage_Integration(t *testing.T) {
	h := newHarness(t, 4)
	a, b, author := h.user(), h.user(), h.user()
	t1 := h.view(h.report(a, "claim", h.target("claim", author), "fake_evidence", ""))
	h.clk.Advance(time.Minute)
	shared := h.target("evidence", author)
	t2 := h.view(h.report(b, "evidence", shared, "privacy_leak", ""))
	h.clk.Advance(time.Minute)
	merged := h.view(h.report(a, "evidence", shared, "other", ""))
	require.Equal(t, t2.ID, merged.ID)

	p := h.mine(a, "")
	require.Len(t, p.Items, 2)
	assert.Equal(t, []string{t2.ID, t1.ID}, []string{p.Items[0].ID, p.Items[1].ID}, "newest ticket first")
	assert.Equal(t, "举报证据：其他违规", p.Items[0].Summary, "a's own category, not b's")
	assert.Equal(t, "submitted", p.Items[0].Stage)
	assert.True(t, p.Items[1].CreatedAt.Equal(t1.CreatedAt))
	assert.True(t, p.Items[1].DueAt.Equal(t1.DueAt))
	require.NotNil(t, p.Total)
	assert.Equal(t, 2, *p.Total)
	assert.False(t, p.HasMore)

	pb := h.mine(b, "")
	require.Len(t, pb.Items, 1)
	assert.Equal(t, "举报证据：泄露隐私", pb.Items[0].Summary)
	assert.Empty(t, h.mine(author, "").Items, "the reported user does not see reports about them")

	_, err := h.pool.Exec(context.Background(), `UPDATE tickets SET status = 'processing', stage = 'human_review', owner_id = $2,
		version = version + 1 WHERE id = $1`, t1.ID, h.user())
	require.NoError(t, err)
	got := h.mine(a, "").Items[1]
	assert.Equal(t, []string{"processing", "human_review"}, []string{got.Status, got.Stage})
	_, err = h.pool.Exec(context.Background(), `UPDATE tickets SET status = 'done', stage = 'resolved', resolved_at = now(),
		resolution = '{"action":"fold","basis":"证据截图与原网页不一致"}', version = version + 1 WHERE id = $1`, t1.ID)
	require.NoError(t, err)
	got = h.mine(a, "").Items[1]
	assert.Equal(t, []string{"done", "resolved"}, []string{got.Status, got.Stage})
	require.NotNil(t, got.Result)
	assert.Equal(t, "fold", *got.Result)
	assert.False(t, got.CanAppeal)
}

// TestFR_MD_3_Paging_Integration: page and page_size page the list with has_more and total; a bad page_size is 400.
func TestFR_MD_3_Paging_Integration(t *testing.T) {
	h := newHarness(t, 4)
	u, author := h.user(), h.user()
	for i := 0; i < 3; i++ {
		h.view(h.report(u, "user", h.target("user", author), "other", ""))
		h.clk.Advance(time.Second)
	}
	p := h.mine(u, "?page=1&page_size=2")
	assert.Len(t, p.Items, 2)
	assert.True(t, p.HasMore)
	require.NotNil(t, p.Total)
	assert.Equal(t, 3, *p.Total)
	p = h.mine(u, "?page=2&page_size=2")
	assert.Len(t, p.Items, 1)
	assert.False(t, p.HasMore)
	w := h.do(http.MethodGet, "/api/v1/tickets/mine?page_size=51", u, "", "")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
}

// TestFR_MD_6_MyTicketsEntry_Integration: 我的工单, the first entry of the moderation centre, needs a login (guest →
// 401 LOGIN_REQUIRED) and stays readable for a banned user, who must still follow their tickets and appeal.
func TestFR_MD_6_MyTicketsEntry_Integration(t *testing.T) {
	h := newHarness(t, 4)
	w := h.do(http.MethodGet, "/api/v1/tickets/mine", "", "", "")
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "LOGIN_REQUIRED")

	u := h.user()
	v := h.view(h.report(u, "user", h.target("user", h.user()), "ad_spam", ""))
	h.accts.Ban(u)
	p := h.mine(u, "")
	require.Len(t, p.Items, 1)
	assert.Equal(t, v.ID, p.Items[0].ID)
}
