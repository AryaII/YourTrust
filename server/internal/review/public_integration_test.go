//go:build integration

package review

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// claimReviews calls listClaimReviews as token ("" = guest) and returns the status and the raw body.
func (h *harness) claimReviews(claimID, token string) (int, []byte) {
	w := h.do(http.MethodGet, "/api/v1/claims/"+claimID+"/reviews", token, "-", "")
	return w.Code, w.Body.Bytes()
}

// reviews calls listClaimReviews as token and requires 200 and a body that matches ClaimReviews.
func (h *harness) reviews(claimID, token string) oapi.ClaimReviews {
	h.t.Helper()
	code, body := h.claimReviews(claimID, token)
	require.Equal(h.t, http.StatusOK, code, string(body))
	schemaCheck(h.t, "ClaimReviews", body)
	var out oapi.ClaimReviews
	require.NoError(h.t, json.Unmarshal(body, &out))
	return out
}

func (h *harness) nickname(userID string) string {
	h.t.Helper()
	var n string
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT nickname FROM users WHERE id = $1`, userID).Scan(&n))
	return n
}

func (h *harness) creatorOf(claimID string) string {
	h.t.Helper()
	var u string
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT creator_id FROM claims WHERE id = $1`, claimID).Scan(&u))
	return u
}

// TestFR_RV_2_OpenPanelIsNeverListed_Integration: while the panel is open, listClaimReviews returns no panel and none
// of its votes, to a guest, to another user, to a reviewer who has voted, to one who has not, and to the creator.
func TestFR_RV_2_OpenPanelIsNeverListed_Integration(t *testing.T) {
	h := newHarness(t, 0)
	c, tasks := h.openPanel()
	voted := h.voteAll(tasks, "refuted", "supported")
	var waiting string
	for r := range tasks {
		if _, ok := voted[r]; !ok {
			waiting = r
		}
	}
	viewers := map[string]string{"guest": "", "other user": testenv.NewUser(t, h.pool, "human"), "creator": h.creatorOf(c),
		"waiting reviewer": waiting}
	for r := range voted {
		viewers["voted reviewer "+r] = r
	}
	for name, tok := range viewers {
		code, body := h.claimReviews(c, tok)
		require.Equal(t, http.StatusOK, code, "%s: %s", name, body)
		assert.JSONEq(t, `{"items":[]}`, string(body), name)
	}
}

// TestFR_RV_2_TwoRoundsNewestFirst_Integration: a C3 panel (result null) and, after new evidence, a C2 panel with R1;
// both are listed, round 2 first, each with its three votes: reviewer id and nickname, decision, the signed reason
// and the vote time; closed_at is the time of the closing vote.
func TestFR_RV_2_TwoRoundsNewestFirst_Integration(t *testing.T) {
	h := newHarness(t, 0)
	c, tasks1 := h.openPanel()
	round1 := h.voteAll(tasks1, "supported", "refuted")
	h.clk.Advance(time.Minute)
	closed1 := h.clk.Now()
	for r, d := range h.voteAll3Map(tasks1, "insufficient") {
		round1[r] = d
	}
	st, _, _ := h.state(c)
	require.Equal(t, "no_verdict", st)

	h.clk.Advance(time.Hour)
	for range 3 { // round 1's reviewers may be drawn again; make sure enough eligible reviewers exist
		h.reviewer("health", 80)
	}
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	res := h.open(c)
	require.NotEmpty(t, res.PanelID, res.Skip)
	tasks2 := h.tasks(c)
	round2 := h.voteAll(tasks2, "supported", "supported", "refuted")
	closed2 := h.clk.Now()

	for _, tok := range []string{"", testenv.NewUser(t, h.pool, "human")} {
		got := h.reviews(c, tok)
		require.Len(t, got.Items, 2)
		p2, p1 := got.Items[0], got.Items[1]
		assert.Equal(t, 2, p2.Round)
		assert.Equal(t, res.PanelID, p2.PanelId)
		require.NotNil(t, p2.Result)
		assert.Equal(t, oapi.ClaimReviewPanelResultSupported, *p2.Result)
		assert.WithinDuration(t, closed2, p2.ClosedAt, time.Millisecond)
		assert.Equal(t, 1, p1.Round)
		assert.Nil(t, p1.Result, "C3: no verdict")
		assert.WithinDuration(t, closed1, p1.ClosedAt, time.Millisecond)
		for _, pc := range []struct {
			p    oapi.ClaimReviewPanel
			want map[string]string
		}{{p2, round2}, {p1, round1}} {
			require.Len(t, pc.p.Votes, 3)
			got := map[string]string{}
			for _, v := range pc.p.Votes {
				got[v.Reviewer.Id] = string(v.Decision)
				assert.Equal(t, h.nickname(v.Reviewer.Id), v.Reviewer.Nickname)
				assert.Equal(t, string(v.Decision)+" 的署名理由：证据一与证据二互相印证", v.Reason)
				assert.False(t, v.VotedAt.IsZero())
				assert.False(t, v.VotedAt.After(pc.p.ClosedAt))
			}
			assert.Equal(t, pc.want, got)
		}
	}
	// The R1 dissenter of round 2 is not part of this answer (ReviewTask shows it to the dissenter only).
	_, body := h.claimReviews(c, "")
	assert.NotContains(t, string(body), "dissent")
}

// voteAll3Map casts the third vote (reviewer ids ascending, as voteAll) and returns reviewer → decision.
func (h *harness) voteAll3Map(tasks map[string]string, decision string) map[string]string {
	h.t.Helper()
	reviewers := make([]string, 0, len(tasks))
	for r := range tasks {
		reviewers = append(reviewers, r)
	}
	sortStrings(reviewers)
	w := h.vote(reviewers[2], tasks[reviewers[2]], decision, "")
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	return map[string]string{reviewers[2]: decision}
}

// TestFR_RV_2_ClosedRoundListedWhileNextIsOpen_Integration: round 1 is closed and round 2 is open: only round 1 is
// listed, to everyone, including the reviewers of round 2 after they voted.
func TestFR_RV_2_ClosedRoundListedWhileNextIsOpen_Integration(t *testing.T) {
	h := newHarness(t, 0)
	c, tasks1 := h.openPanel()
	h.voteAll(tasks1, "supported", "refuted", "insufficient")
	h.clk.Advance(time.Second)
	for range 3 {
		h.reviewer("health", 80)
	}
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	res := h.open(c)
	require.NotEmpty(t, res.PanelID, res.Skip)
	tasks2 := h.tasks(c)
	voted := h.voteAll(tasks2, "refuted", "refuted")
	for _, tok := range append([]string{"", h.creatorOf(c)}, keys(voted)...) {
		got := h.reviews(c, tok)
		require.Len(t, got.Items, 1)
		assert.Equal(t, 1, got.Items[0].Round)
		assert.NotEqual(t, res.PanelID, got.Items[0].PanelId)
		for _, v := range got.Items[0].Votes {
			_, inRound2 := tasks2[v.Reviewer.Id]
			if inRound2 {
				_, sameRound1 := tasks1[v.Reviewer.Id]
				assert.True(t, sameRound1, "a round-2 reviewer appears only with a round-1 vote")
			}
		}
	}
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestFR_RV_2_ReplacedReviewerNotListed_Integration: a reviewer who was replaced without voting (recused) is not
// listed; the replacement's vote is.
func TestFR_RV_2_ReplacedReviewerNotListed_Integration(t *testing.T) {
	h := newHarness(t, 0)
	c, tasks := h.openPanel()
	reviewers := keys(tasks)
	sortStrings(reviewers)
	gone := reviewers[0]
	h.exec(`UPDATE review_votes SET status = 'recused' WHERE id = $1`, tasks[gone])
	sub := h.reviewer("health", 80)
	var panelID string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT panel_id FROM review_votes WHERE id = $1`, tasks[gone]).Scan(&panelID))
	subTask := ids.NewULID()
	h.exec(`INSERT INTO review_votes (id, panel_id, reviewer_id, status, created_at, updated_at)
		VALUES ($1, $2, $3, 'assigned', $4, $4)`, subTask, panelID, sub, h.clk.Now())
	for _, r := range reviewers[1:] {
		require.Equal(t, http.StatusOK, h.vote(r, tasks[r], "refuted", "").Code)
	}
	require.Equal(t, http.StatusOK, h.vote(sub, subTask, "insufficient", "").Code)
	st, _, _ := h.state(c)
	require.Equal(t, "provisional", st, "the replacement's vote closed the panel")

	got := h.reviews(c, "")
	require.Len(t, got.Items, 1)
	require.NotNil(t, got.Items[0].Result)
	assert.Equal(t, oapi.ClaimReviewPanelResultRefuted, *got.Items[0].Result)
	var listed []string
	for _, v := range got.Items[0].Votes {
		listed = append(listed, v.Reviewer.Id)
	}
	assert.ElementsMatch(t, []string{reviewers[1], reviewers[2], sub}, listed)
	assert.NotContains(t, listed, gone)
}

// TestFR_RV_2_FoldedUnknownAndBadRequests_Integration: a folded claim is 404 like getClaim (its creator still sees
// it, as on getClaim); an unknown claim is 404; a claim without any panel is an empty list; a malformed id is 400; a
// bad token is 401 (Optional).
func TestFR_RV_2_FoldedUnknownAndBadRequests_Integration(t *testing.T) {
	h := newHarness(t, 0)
	c, tasks := h.openPanel()
	h.voteAll(tasks, "supported", "supported", "supported")
	creator := h.creatorOf(c)
	h.exec(`UPDATE claims SET status = 'folded' WHERE id = $1`, c)
	for name, tok := range map[string]string{"guest": "", "other user": testenv.NewUser(t, h.pool, "human"),
		"a reviewer of the claim": keys(tasks)[0]} {
		code, body := h.claimReviews(c, tok)
		assert.Equal(t, http.StatusNotFound, code, "%s: %s", name, body)
		assert.NotContains(t, string(body), "署名理由", name)
	}
	assert.Len(t, h.reviews(c, creator).Items, 1, "the creator sees a folded claim, as on getClaim")

	code, _ := h.claimReviews(ids.NewULID(), "")
	assert.Equal(t, http.StatusNotFound, code, "unknown claim")
	fresh, _ := h.claim()
	assert.Empty(t, h.reviews(fresh, "").Items, "no panel yet")
	code, _ = h.claimReviews("not-a-ulid", "")
	assert.Equal(t, http.StatusBadRequest, code)
	code, _ = h.claimReviews(fresh, "Bearer-garbage")
	assert.Equal(t, http.StatusUnauthorized, code)
}

// TestFR_RV_2_PoolOfTwo_TwelveConcurrentReads_Integration (AGENTS.md §8): on a pool of 2 connections, 12 concurrent
// listClaimReviews calls by guests and users all answer 200: the read holds one connection and takes no second one.
func TestFR_RV_2_PoolOfTwo_TwelveConcurrentReads_Integration(t *testing.T) {
	h := newHarness(t, 2)
	c, tasks := h.openPanel()
	h.voteAll(tasks, "refuted", "refuted", "refuted")
	users := []string{"", testenv.NewUser(t, h.pool, "human"), h.creatorOf(c)}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	codes := make(chan int, 12)
	for i := range 12 {
		go func() {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/claims/"+c+"/reviews", nil).WithContext(ctx)
			if tok := users[i%len(users)]; tok != "" {
				req.Header.Set("Authorization", "Bearer "+tok)
			}
			w := httptest.NewRecorder()
			h.e.ServeHTTP(w, req)
			codes <- w.Code
		}()
	}
	for range 12 {
		assert.Equal(t, http.StatusOK, <-codes)
	}
}
