//go:build integration

package claim

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// get sends a GET as token ("" = guest).
func (h *harness) get(token, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	return w
}

// detail reads getClaim as token and checks the body against ClaimDetail.
func (h *harness) detail(token, claimID string) oapi.ClaimDetail {
	h.t.Helper()
	w := h.get(token, "/api/v1/claims/"+claimID)
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	schemaCheck(h.t, "ClaimDetail", w.Body.Bytes())
	var d oapi.ClaimDetail
	require.NoError(h.t, json.Unmarshal(w.Body.Bytes(), &d))
	return d
}

// comment posts createComment; key "" = a fresh key, "-" = no header.
func (h *harness) comment(token, claimID, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/claims/"+claimID+"/comments", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	switch key {
	case "":
		req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
	case "-":
	default:
		req.Header.Set("Idempotency-Key", key)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	return w
}

func commentBody(s string) string {
	b, _ := json.Marshal(map[string]string{"body": s})
	return string(b)
}

// vote stores a vote row directly (module vote owns the write path; its tests cover castVote). value "" deletes.
// Like castVote and removeLike, it drops the cached claim page after the write.
func (h *harness) vote(claimID, userID, kind, value string) {
	ctx := context.Background()
	defer h.pages.Forget(ctx, claimID)
	if value == "" {
		_, err := h.pool.Exec(ctx, `DELETE FROM votes WHERE claim_id = $1 AND user_id = $2 AND kind = $3`, claimID, userID, kind)
		require.NoError(h.t, err)
		return
	}
	_, err := h.pool.Exec(ctx, `
INSERT INTO votes (id, claim_id, user_id, kind, value) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT ON CONSTRAINT uq_votes DO UPDATE SET value = EXCLUDED.value`, ids.NewULID(), claimID, userID, kind, value)
	require.NoError(h.t, err)
}

type apiErr struct{ Code, Message string }

func errorOf(t *testing.T, w *httptest.ResponseRecorder) apiErr {
	t.Helper()
	schemaCheck(t, "Error", w.Body.Bytes())
	var e apiErr
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &e))
	return e
}

func cred(v string) *oapi.MyVotesCredibility { c := oapi.MyVotesCredibility(v); return &c }

// TestFR_CL_3_GetClaimGuest_Integration: a guest reads the claim page (FR-AC-8) without stats, my_votes or actions,
// even when the claim has votes (spec 8.1).
func TestFR_CL_3_GetClaimGuest_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	creator := h.user()
	c := testenv.NewClaim(t, h.pool, creator, false)
	h.vote(c.ID, h.user(), "like", "like")
	h.vote(c.ID, h.user(), "credibility", "credible")

	d := h.detail("", c.ID)
	require.Equal(t, c.ID, d.Claim.Id)
	require.Equal(t, c.Title, d.Claim.Title)
	require.Equal(t, creator, d.Creator.Id)
	require.NotEmpty(t, d.Creator.Nickname)
	require.Nil(t, d.Stats, "guests never see stats")
	require.Nil(t, d.MyVotes, "guests have no votes")
	require.False(t, d.AiSummaryAvailable)
	require.Equal(t, &[]string{}, d.AllowedActions, "every write needs a login")
	require.Equal(t, 2, d.Claim.VoteCount, "vote rows counted live")
	require.Equal(t, 0, *d.SourcesCount)
}

// TestFR_CL_3_TwoIndependentBars_Integration (PRD FR-CL-3): an unvoted user sees the vote buttons and no stats;
// stats appear after a credibility vote; like and credibility are counted separately, so changing one never moves
// the other.
func TestFR_CL_3_TwoIndependentBars_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	u, other := h.user(), h.user()
	h.vote(c, other, "like", "like")
	h.vote(c, other, "credibility", "not_credible")

	d := h.detail(u, c)
	require.Nil(t, d.Stats, "not voted yet: buttons first, no stats")
	require.Equal(t, wantVotes(oapi.MyVotes{Like: false, Credibility: nil}), d.MyVotes)
	require.Equal(t, &[]string{ActionVote, ActionComment, ActionAddEvidence, ActionCreateBounty}, d.AllowedActions)

	h.vote(c, u, "like", "like")
	d = h.detail(u, c)
	require.Nil(t, d.Stats, "a like alone does not open the stats (spec 8.1: credibility vote)")
	require.Equal(t, wantVotes(oapi.MyVotes{Like: true}), d.MyVotes)

	h.vote(c, u, "credibility", "credible")
	d = h.detail(u, c)
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 2, CredibleCount: 1, NotCredibleCount: 1, ParticipantCount: 2}), d.Stats)
	require.Equal(t, wantVotes(oapi.MyVotes{Like: true, Credibility: cred("credible")}), d.MyVotes)
	require.Equal(t, 4, d.Claim.VoteCount)

	h.vote(c, u, "credibility", "not_credible")
	d = h.detail(u, c)
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 2, CredibleCount: 0, NotCredibleCount: 2, ParticipantCount: 2}), d.Stats, "changing credibility leaves likes alone")

	h.vote(c, u, "like", "")
	d = h.detail(u, c)
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 1, CredibleCount: 0, NotCredibleCount: 2, ParticipantCount: 2}), d.Stats, "removing the like leaves credibility alone")
	require.Equal(t, wantVotes(oapi.MyVotes{Like: false, Credibility: cred("not_credible")}), d.MyVotes)

	require.NotNil(t, h.detail(other, c).Stats, "another voter sees the same stats")
	require.Nil(t, h.detail("", c).Stats, "guests still see none")
}

// TestFR_CL_3_CreatorSeesStats_Integration (CI-B-004 (7)): the creator may not cast a credibility vote on their own
// claim (CI-B-003 (1)), so the spec 8.1 rule would hide the stats from them for ever; the owner decided that the
// creator sees them without voting. Nobody else gains anything: an unvoted non-creator still sees none.
func TestFR_CL_3_CreatorSeesStats_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	creator, voter, unvoted := h.user(), h.user(), h.user()
	c := testenv.NewClaim(t, h.pool, creator, false).ID

	d := h.detail(creator, c)
	require.Equal(t, wantStats(oapi.ClaimStats{}), d.Stats, "no votes yet: zero bars, not null")
	require.Equal(t, wantVotes(oapi.MyVotes{Like: false, Credibility: nil}), d.MyVotes)

	h.vote(c, voter, "like", "like")
	h.vote(c, voter, "credibility", "not_credible")
	want := wantStats(oapi.ClaimStats{LikeCount: 1, NotCredibleCount: 1, ParticipantCount: 1})
	require.Equal(t, want, h.detail(creator, c).Stats)
	require.Nil(t, h.detail(unvoted, c).Stats, "an unvoted user who is not the creator still sees no stats")
	require.Nil(t, h.detail("", c).Stats, "guests still see none")

	folded := testenv.NewClaim(t, h.pool, creator, true).ID
	require.Equal(t, wantStats(oapi.ClaimStats{}), h.detail(creator, folded).Stats, "the author of a folded claim sees its stats too")
}

// TestFR_CL_3_GetClaimVisibility_Integration: unknown and malformed ids are 404 (the contract has no 400 here); a
// folded claim is shown only to its author (PRD 13 "已折叠：仅作者和后台"), with no actions; others get 404.
func TestFR_CL_3_GetClaimVisibility_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	for _, path := range []string{"/api/v1/claims/" + ids.NewULID(), "/api/v1/claims/not-a-ulid"} {
		w := h.get(u, path)
		require.Equal(t, http.StatusNotFound, w.Code, path)
		e := errorOf(t, w)
		require.Equal(t, "NOT_FOUND", e.Code)
		require.Equal(t, "说法不存在或已被删除", e.Message)
	}

	author := h.user()
	f := testenv.NewClaim(t, h.pool, author, true).ID
	d := h.detail(author, f)
	require.Equal(t, oapi.ClaimSummaryStatusFolded, d.Claim.Status)
	require.Equal(t, &[]string{}, d.AllowedActions, "E34: nothing can be added to a folded claim")
	for _, tok := range []string{"", u} {
		require.Equal(t, http.StatusNotFound, h.get(tok, "/api/v1/claims/"+f).Code, "viewer %q", tok)
		require.Equal(t, http.StatusNotFound, h.get(tok, "/api/v1/claims/"+f+"/comments").Code, "viewer %q", tok)
	}
	require.Equal(t, http.StatusOK, h.get(author, "/api/v1/claims/"+f+"/comments").Code)

	w := h.get("not-a-token", "/api/v1/claims/"+f)
	require.Equal(t, http.StatusUnauthorized, w.Code, "a token that is sent is never ignored (CI-044)")
	require.Equal(t, "UNAUTHENTICATED", errorOf(t, w).Code)
}

// TestFR_CL_3_AllowedActionsByViewer_Integration: the ban is read from the database, not the token; an AI account
// may comment but never vote (architecture 10).
func TestFR_CL_3_AllowedActionsByViewer_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	banned := h.user()
	h.accts.Ban(banned)
	ai := testenv.NewUser(t, h.pool, "ai")

	require.Equal(t, &[]string{}, h.detail(banned, c).AllowedActions)
	require.NotNil(t, h.detail(banned, c).MyVotes, "a banned user still reads the page as themself")
	require.Equal(t, &[]string{ActionComment, ActionAddEvidence, ActionCreateBounty}, h.detail("ai:"+ai, c).AllowedActions)
	w := h.comment("ai:"+ai, c, "", commentBody("AI 账号也可以评论"))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
}

// TestFR_CL_3_CreateComment_Integration: 201 Comment; the row, the comment.created outbox row (no body in it) and the
// live counts of the claim page.
func TestFR_CL_3_CreateComment_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	u := h.user()

	w := h.comment(u, c, "", commentBody("  第一行\r\n第二行\t附注  "))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	schemaCheck(t, "Comment", w.Body.Bytes())
	var cm oapi.Comment
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &cm))
	require.Equal(t, "第一行\n第二行\t附注", cm.Body)
	require.Equal(t, c, cm.ClaimId)
	require.Equal(t, u, cm.User.Id)
	require.NotEmpty(t, cm.User.Nickname)
	require.Equal(t, h.clk.Now(), cm.CreatedAt)

	require.Equal(t, 1, h.count(`SELECT count(*) FROM comments WHERE id = $1 AND claim_id = $2 AND user_id = $3 AND status = 'visible'`, cm.Id, c, u))
	require.Equal(t, 0, h.count(`SELECT count(*) FROM evidences WHERE claim_id = $1`, c), "comments are not evidence (FR-CL-5)")
	ev := h.outbox(c)
	require.Len(t, ev, 1)
	require.Equal(t, "comment.created", ev[0].Type)
	require.Equal(t, map[string]any{"comment_id": cm.Id, "claim_id": c, "user_id": u}, ev[0].Payload)

	d := h.detail("", c)
	require.Equal(t, 1, d.Claim.CommentCount)
	require.Equal(t, 0, d.Claim.EvidenceCount)
}

// TestFR_CL_3_CreateCommentRefused_Integration: what is refused, and that a refusal writes nothing.
func TestFR_CL_3_CreateCommentRefused_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	u, banned := h.user(), h.user()
	h.accts.Ban(banned)
	ok := commentBody("正常的评论")

	for _, tc := range []struct {
		name, token, claim, key, body string
		status                        int
		code                          string
	}{
		{"no token (E14)", "", c, "", ok, 401, "LOGIN_REQUIRED"},
		{"bad token", "nope", c, "", ok, 401, "UNAUTHENTICATED"},
		{"banned", banned, c, "", ok, 403, "ACCOUNT_BANNED"},
		{"no idempotency key", u, c, "-", ok, 400, "IDEMPOTENCY_KEY_REQUIRED"},
		{"malformed claim id (conventions §1)", u, "not-a-ulid", "", ok, 404, "NOT_FOUND"},
		{"unknown claim", u, ids.NewULID(), "", ok, 404, "NOT_FOUND"},
		{"empty", u, c, "", commentBody("   "), 400, "VALIDATION_FAILED"},
		{"501 characters", u, c, "", commentBody(strings.Repeat("字", CommentMax+1)), 400, "VALIDATION_FAILED"},
		{"control character", u, c, "", commentBody("a\u0007b"), 400, "VALIDATION_FAILED"},
		{"not JSON", u, c, "", "{", 400, "VALIDATION_FAILED"},
		{"body not a string", u, c, "", `{"body":5}`, 400, "VALIDATION_FAILED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := h.comment(tc.token, tc.claim, tc.key, tc.body)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Equal(t, tc.code, errorOf(t, w).Code)
		})
	}
	require.Equal(t, 0, h.count(`SELECT count(*) FROM comments WHERE claim_id = $1`, c))
	require.Empty(t, h.outbox(c))

	w := h.comment(u, c, "", commentBody(strings.Repeat("字", CommentMax)))
	require.Equal(t, http.StatusCreated, w.Code, "500 characters is the maximum")
}

// TestFR_CL_3_E34_CommentOnFoldedClaim_Integration: a comment on a folded claim writes nothing. Its author gets 409
// CLAIM_FOLDED "该说法已折叠" (E34, the comment row of the table in vote's TestFR_CL_4_E34_FoldedClaim); anyone else
// gets 404 as from getClaim, so a non-author cannot tell a folded claim from a missing one (CI-B-004 (3)).
func TestFR_CL_3_E34_CommentOnFoldedClaim_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	author, other := h.user(), h.user()
	f := testenv.NewClaim(t, h.pool, author, true).ID
	for _, tc := range []struct {
		user, code, msg string
		status          int
	}{
		{author, "CLAIM_FOLDED", "该说法已折叠", http.StatusConflict},
		{other, "NOT_FOUND", "说法不存在或已被删除", http.StatusNotFound},
	} {
		w := h.comment(tc.user, f, "", commentBody("折叠后不能评论"))
		require.Equal(t, tc.status, w.Code, w.Body.String())
		e := errorOf(t, w)
		require.Equal(t, tc.code, e.Code)
		require.Equal(t, tc.msg, e.Message)
		require.Equal(t, 0, h.count(`SELECT count(*) FROM idempotency_keys WHERE user_id = $1`, tc.user))
	}
	unknown := h.comment(other, ids.NewULID(), "", commentBody("不存在的说法"))
	require.Equal(t, http.StatusNotFound, unknown.Code)
	require.Equal(t, apiErr{Code: "NOT_FOUND", Message: "说法不存在或已被删除"}, errorOf(t, unknown), "same answer as a folded claim")
	require.Equal(t, 0, h.count(`SELECT count(*) FROM comments WHERE claim_id = $1`, f))
	require.Empty(t, h.outbox(f))
}

// TestFR_CL_3_E34_FoldDuringComment_Integration: the claim row is read FOR SHARE, so a fold that holds the row makes
// the comment wait; once the fold commits the comment sees status folded and answers 409 (the author comments).
func TestFR_CL_3_E34_FoldDuringComment_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	u := h.user()
	c := testenv.NewClaim(t, h.pool, u, false).ID
	ctx := context.Background()
	fold, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = fold.Rollback(ctx) }()
	_, err = fold.Exec(ctx, `UPDATE claims SET status = 'folded' WHERE id = $1`, c)
	require.NoError(t, err)

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- h.comment(u, c, "", commentBody("和折叠同时到达的评论")) }()
	select {
	case w := <-done:
		t.Fatalf("the comment did not wait for the fold: %d %s", w.Code, w.Body.String())
	case <-time.After(300 * time.Millisecond):
	}
	require.NoError(t, fold.Commit(ctx))
	w := <-done
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Equal(t, 0, h.count(`SELECT count(*) FROM comments WHERE claim_id = $1`, c))
}

// TestFR_CL_3_CreateCommentIdempotent_Integration: 12 racing requests with one key store one comment; a replay
// returns the stored 201; the same key with another body is 422.
func TestFR_CL_3_CreateCommentIdempotent_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	c, u := testenv.NewClaim(t, h.pool, h.user(), false).ID, h.user()
	key := "k-" + ids.NewULID()
	body := commentBody("重复提交的评论")

	var wg sync.WaitGroup
	codes := make([]int, 12)
	bodies := make([]string, 12)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := h.comment(u, c, key, body)
			codes[i], bodies[i] = w.Code, w.Body.String()
		}(i)
	}
	wg.Wait()
	var first string
	for i, code := range codes {
		require.Contains(t, []int{http.StatusCreated, http.StatusConflict}, code, bodies[i]) // 409 REQUEST_IN_PROGRESS
		if code == http.StatusCreated {
			if first == "" {
				first = bodies[i]
			}
			require.JSONEq(t, first, bodies[i])
		}
	}
	require.NotEmpty(t, first)
	require.Equal(t, 1, h.count(`SELECT count(*) FROM comments WHERE claim_id = $1`, c), "exactly one comment")

	w := h.comment(u, c, key, body)
	require.Equal(t, http.StatusCreated, w.Code)
	require.Equal(t, "true", w.Header().Get("Idempotent-Replayed"))
	require.JSONEq(t, first, w.Body.String())

	w = h.comment(u, c, key, commentBody("另一条评论"))
	require.Equal(t, http.StatusUnprocessableEntity, w.Code)
	require.Equal(t, "IDEMPOTENCY_KEY_REUSED", errorOf(t, w).Code)
	require.Equal(t, 1, h.count(`SELECT count(*) FROM comments WHERE claim_id = $1`, c))
	require.Len(t, h.outbox(c), 1)
}

// TestFR_CL_3_PoolOfTwo_Integration (AGENTS.md §8): with a pool of 2, 12 concurrent comments and 12 concurrent page
// reads by logged-in users all finish (the ban read happens before the read transaction; nicknames and votes are read
// on it). A second connection taken inside a transaction would deadlock here.
func TestFR_CL_3_PoolOfTwo_Integration(t *testing.T) {
	h := newHarness(t, 2, nil)
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	users := make([]string, 12)
	for i := range users {
		users[i] = h.user()
	}
	done := make(chan string, 3*len(users))
	for i, u := range users {
		go func(i int, u string) {
			w := h.comment(u, c, "", commentBody(fmt.Sprintf("连接池测试评论 %d", i)))
			done <- fmt.Sprintf("comment %d", w.Code)
		}(i, u)
		go func(u string) { done <- fmt.Sprintf("detail %d", h.get(u, "/api/v1/claims/"+c).Code) }(u)
		go func(u string) { done <- fmt.Sprintf("list %d", h.get(u, "/api/v1/claims/"+c+"/comments").Code) }(u)
	}
	timeout := time.After(20 * time.Second)
	for range 3 * len(users) {
		select {
		case s := <-done:
			require.Contains(t, []string{"comment 201", "detail 200", "list 200"}, s)
		case <-timeout:
			t.Fatal("deadlock on a pool of 2 connections")
		}
	}
	require.Equal(t, 12, h.count(`SELECT count(*) FROM comments WHERE claim_id = $1`, c))
}

// TestFR_CL_3_ListComments_Integration: newest first with stable paging, folded comments hidden, guests allowed,
// paging parameters checked; evidence never appears in the comment list.
func TestFR_CL_3_ListComments_Integration(t *testing.T) {
	h := newHarness(t, 0, nil)
	c := testenv.NewClaim(t, h.pool, h.user(), false).ID
	u := h.user()
	var made []string
	for i := range 5 {
		h.clk.Advance(time.Second)
		w := h.comment(u, c, "", commentBody(fmt.Sprintf("评论 %d", i)))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var cm oapi.Comment
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &cm))
		made = append(made, cm.Id)
	}
	_, err := h.pool.Exec(context.Background(), `UPDATE comments SET status = 'folded' WHERE id = $1`, made[2])
	require.NoError(t, err)
	_, err = h.pool.Exec(context.Background(), `INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url)
VALUES ($1, $2, $3, 'support', '一条证据', 'https://example.com/e')`, ids.NewULID(), c, u)
	require.NoError(t, err)

	page := func(token, q string) oapi.CommentPage {
		w := h.get(token, "/api/v1/claims/"+c+"/comments"+q)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		schemaCheck(t, "CommentPage", w.Body.Bytes())
		var p oapi.CommentPage
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
		return p
	}
	idsOf := func(p oapi.CommentPage) []string {
		out := []string{}
		for _, it := range p.Items {
			out = append(out, it.Id)
			require.NotEmpty(t, it.User.Nickname)
		}
		return out
	}

	p := page("", "")
	require.Equal(t, []string{made[4], made[3], made[1], made[0]}, idsOf(p), "newest first, the folded one hidden")
	require.Equal(t, 4, *p.Total)
	require.False(t, p.HasMore)
	require.Equal(t, 1, p.Page)
	require.Equal(t, DefaultPageSize, p.PageSize)

	p = page(u, "?page=1&page_size=3")
	require.Equal(t, []string{made[4], made[3], made[1]}, idsOf(p))
	require.True(t, p.HasMore)
	p = page(u, "?page=2&page_size=3")
	require.Equal(t, []string{made[0]}, idsOf(p))
	require.False(t, p.HasMore)
	require.Empty(t, idsOf(page(u, "?page=3&page_size=3")))

	d := h.detail("", c)
	require.Equal(t, 4, d.Claim.CommentCount, "folded comments are not counted")
	require.Equal(t, 1, d.Claim.EvidenceCount)

	for _, q := range []string{"?page=0", "?page=x", "?page_size=0", "?page_size=51", "?page=99999999999999999999", "?page=201&page_size=50"} {
		w := h.get("", "/api/v1/claims/"+c+"/comments"+q)
		require.Equal(t, http.StatusBadRequest, w.Code, q)
		require.Equal(t, "VALIDATION_FAILED", errorOf(t, w).Code, q)
	}
	for _, path := range []string{"/api/v1/claims/" + ids.NewULID() + "/comments", "/api/v1/claims/bad/comments"} {
		require.Equal(t, http.StatusNotFound, h.get("", path).Code, path)
	}
}
