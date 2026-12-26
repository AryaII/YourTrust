//go:build integration

package bounty

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

var (
	contractOnce sync.Once
	contractDoc  *openapi3.T
	contractErr  error
)

// requireBountyDetail validates a getBounty body against components.schemas.BountyDetail of api/openapi.yaml and
// decodes it.
func requireBountyDetail(t *testing.T, w *httptest.ResponseRecorder) oapi.BountyDetail {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	contractOnce.Do(func() {
		contractDoc, contractErr = openapi3.NewLoader().LoadFromFile(filepath.Join("..", "..", "..", "api", "openapi.yaml"))
	})
	require.NoError(t, contractErr)
	var v any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
	require.NoError(t, contractDoc.Components.Schemas["BountyDetail"].Value.VisitJSON(v), w.Body.String())
	return decode[oapi.BountyDetail](t, w)
}

func (h *harness) get(user, id string) *httptest.ResponseRecorder {
	return h.call(context.Background(), http.MethodGet, "/api/v1/bounties/"+id, user, "", nil)
}

func (h *harness) detailAs(user, id string) oapi.BountyDetail {
	h.t.Helper()
	return requireBountyDetail(h.t, h.get(user, id))
}

func timelineReasons(d oapi.BountyDetail) []string {
	out := []string{}
	for _, e := range d.Timeline {
		out = append(out, e.Reason)
	}
	return out
}

// Each viewer of a bounty in ai_precheck: the poster sees the submission, the taker sees it too, another user sees
// the card, criteria, taker, timeline and counters but no submission; a guest gets 401 LOGIN_REQUIRED. Every body
// passes the BountyDetail schema.
func TestFR_BT_3_GetBountyViewers_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.inProgress(100)
	h.clk.Advance(time.Minute)
	require.Equal(t, http.StatusOK, h.submit(taker, newKey(), id, validSubmission()).Code)
	other := h.user()

	p := h.detailAs(poster, id)
	assert.Equal(t, oapi.BountyDetailMyRolePoster, p.MyRole)
	assert.Equal(t, id, p.Bounty.Id)
	assert.Equal(t, oapi.BountySummaryStatus("ai_precheck"), p.Bounty.Status)
	assert.Equal(t, oapi.Points(100), p.Bounty.Reward)
	assert.Equal(t, poster, p.Bounty.Poster.Id)
	assert.Equal(t, nickOf(poster), p.Bounty.Poster.Nickname)
	assert.Equal(t, "需要提供原始出处链接和截图", p.AcceptanceCriteria)
	require.NotNil(t, p.Taker)
	assert.Equal(t, taker, p.Taker.Id)
	assert.Equal(t, nickOf(taker), p.Taker.Nickname)
	assert.Equal(t, []string{"published", "taken", "submitted"}, timelineReasons(p))
	assert.Nil(t, p.Timeline[0].FromStatus)
	assert.Equal(t, oapi.BountyTimelineItemActorTypeUser, p.Timeline[2].ActorType)
	assert.Equal(t, oapi.Points(20), p.CompensationHold)
	assert.Equal(t, oapi.BountyDetailHoldState("held"), p.HoldState)
	require.NotNil(t, p.SubmissionCount)
	assert.Equal(t, 1, *p.SubmissionCount)
	assert.Nil(t, p.ArbitrationId)
	assert.Nil(t, p.RejectReason)
	assert.Empty(t, p.AllowedActions, "ai_precheck: nobody acts")
	require.Len(t, p.Submissions, 1)
	s := p.Submissions[0]
	assert.Equal(t, 1, s.Seq)
	assert.Equal(t, oapi.SubmissionPrecheckStatus("pending"), s.PrecheckStatus)
	assert.Equal(t, []string{}, s.PrecheckReasons)
	require.NotNil(t, s.Note)
	assert.Equal(t, "两条证据互相印证", *s.Note)
	require.Len(t, s.Evidence, 2)
	assert.Equal(t, oapi.Refute, oapi.SubmissionEvidenceStance(s.Evidence[0].Stance))
	assert.Equal(t, "原始报道写的是 2019 年", s.Evidence[0].Body)
	require.NotNil(t, s.Evidence[1].MaterialKeys)
	assert.Equal(t, []string{"u/01ABC/notice.png"}, *s.Evidence[1].MaterialKeys)
	// CI-C-005 (1): one MaterialRef per key, in order, with a download link; none on an item without keys
	assert.Nil(t, s.Evidence[0].Materials)
	require.NotNil(t, s.Evidence[1].Materials)
	require.Len(t, *s.Evidence[1].Materials, 1)
	mr := (*s.Evidence[1].Materials)[0]
	assert.True(t, ids.ValidULID(mr.Id))
	assert.Equal(t, oapi.MaterialRef{Id: mr.Id, Mime: "image/png", SizeBytes: 118, DownloadUrl: fakeURL("u/01ABC/notice.png")}, mr)
	assert.True(t, s.CreatedAt.Equal(h.clk.Now()))

	tk := h.detailAs(taker, id)
	assert.Equal(t, oapi.BountyDetailMyRoleTaker, tk.MyRole)
	assert.Equal(t, p.Submissions, tk.Submissions)
	assert.Equal(t, p.Timeline, tk.Timeline)

	o := h.detailAs(other, id)
	assert.Equal(t, oapi.BountyDetailMyRoleOther, o.MyRole)
	assert.Equal(t, []oapi.Submission{}, o.Submissions)
	assert.Nil(t, o.RejectReason)
	assert.Equal(t, p.Bounty, o.Bounty)
	assert.Equal(t, p.Taker, o.Taker)
	assert.Equal(t, p.Timeline, o.Timeline)
	assert.Equal(t, p.AcceptanceCriteria, o.AcceptanceCriteria)
	assert.Empty(t, o.AllowedActions)
	raw := h.get(other, id).Body.String()
	assert.NotContains(t, raw, "原始报道写的是", "no submission text for another user")
	assert.NotContains(t, raw, "download_url", "no material link for another user")
	assert.NotContains(t, raw, "material_meta", "the stored metadata never leaks as such")
	assert.NotContains(t, h.get(poster, id).Body.String(), "material_meta")

	w := h.get("", id)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, string(oapi.LOGINREQUIRED), errCode(t, w))
}

// After a rejection (FR-BT-6, B11) the reason is shown to the poster and the taker only; the taker's actions are
// accept_result and request_arbitration (FR-AR-1); before that the poster's reject disappears once due_at passed.
func TestFR_BT_6_GetBountyRejectReason_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.awaitingAcceptance(100)
	other := h.user()

	assert.Equal(t, []oapi.BountyDetailAllowedActions{oapi.BountyDetailAllowedActionsAccept, oapi.BountyDetailAllowedActionsReject},
		h.detailAs(poster, id).AllowedActions)
	assert.Empty(t, h.detailAs(taker, id).AllowedActions)
	d := h.detailAs(poster, id)
	require.NotNil(t, d.DueAt)
	assert.True(t, d.DueAt.Equal(h.clk.Now().Add(48*time.Hour)))
	assert.False(t, *d.AiPrecheckSkipped)

	require.Equal(t, http.StatusOK, h.reject(poster, newKey(), id, rejectBody()).Code)
	for _, u := range []string{poster, taker} {
		d := h.detailAs(u, id)
		require.NotNil(t, d.RejectReason, u)
		assert.Equal(t, validRejectReason, *d.RejectReason)
	}
	assert.Nil(t, h.detailAs(other, id).RejectReason)
	assert.Equal(t, []oapi.BountyDetailAllowedActions{oapi.BountyDetailAllowedActionsAcceptResult,
		oapi.BountyDetailAllowedActionsRequestArbitration}, h.detailAs(taker, id).AllowedActions)
	assert.Empty(t, h.detailAs(poster, id).AllowedActions)
	assert.Equal(t, []string{"published", "taken", "submitted", "precheck_passed", "rejected"}, timelineReasons(h.detailAs(other, id)))

	// a second bounty: once due_at has passed the poster may still accept but no longer reject
	poster2, _, id2 := h.awaitingAcceptance(100)
	h.clk.Set(*h.dueOf(id2))
	assert.Equal(t, []oapi.BountyDetailAllowedActions{oapi.BountyDetailAllowedActionsAccept}, h.detailAs(poster2, id2).AllowedActions)
}

// allowed_actions follow the clock and the exclusion list: take until the deadline, never for an excluded taker;
// cancel stays for the poster after the deadline (CI-045); submit until the deadline (inclusive).
func TestFR_BT_3_GetBountyAllowedActions_Integration(t *testing.T) {
	h := newHarness(t)
	poster, id := h.openBounty(100)
	other, excluded := h.user(), h.user()
	_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET excluded_taker_ids = ARRAY[$2::char(26)] WHERE id=$1`, id, excluded)
	require.NoError(t, err)

	assert.Equal(t, []oapi.BountyDetailAllowedActions{oapi.BountyDetailAllowedActionsTake}, h.detailAs(other, id).AllowedActions)
	assert.Empty(t, h.detailAs(excluded, id).AllowedActions, "TAKER_EXCLUDED")
	assert.Equal(t, []oapi.BountyDetailAllowedActions{oapi.BountyDetailAllowedActionsCancel}, h.detailAs(poster, id).AllowedActions)
	assert.Nil(t, h.detailAs(other, id).Taker)

	h.clk.Set(h.deadlineOf(id))
	assert.Empty(t, h.detailAs(other, id).AllowedActions, "now = deadline: take is refused")
	assert.Equal(t, []oapi.BountyDetailAllowedActions{oapi.BountyDetailAllowedActionsCancel}, h.detailAs(poster, id).AllowedActions)

	_, taker, id2 := h.inProgress(100)
	assert.Equal(t, []oapi.BountyDetailAllowedActions{oapi.BountyDetailAllowedActionsSubmit}, h.detailAs(taker, id2).AllowedActions)
	h.clk.Set(h.deadlineOf(id2))
	assert.Equal(t, []oapi.BountyDetailAllowedActions{oapi.BountyDetailAllowedActionsSubmit}, h.detailAs(taker, id2).AllowedActions,
		"submit allows now = deadline (E53 is now > deadline)")
	h.clk.Advance(time.Second)
	assert.Empty(t, h.detailAs(taker, id2).AllowedActions)
}

// The taker sees only their own submissions: after a reopen a new taker must not read the earlier taker's work; the
// poster sees all, with the pre-check reasons the result handler stored; the earlier taker is now "other".
func TestFR_BT_3_GetBountySubmissionsByViewer_Integration(t *testing.T) {
	h := newHarness(t)
	poster, first, id := h.inProgress(100)
	// the first taker's submission, as B5 wrote it, failed by the pre-check with reasons; then the bounty went to a
	// second taker (B8 then B2), written directly
	old := ids.NewULID()
	_, err := h.pool.Exec(context.Background(), `INSERT INTO bounty_submissions (id, bounty_id, taker_id, seq, evidence_refs,
		precheck_status, ai_precheck_result, created_at, updated_at) VALUES ($1, $2, $3, 1, '[{"stance":"support","body":"旧接单人的证据","source_url":"https://example.com/old"}]',
		'fail', '{"task_id":"01J00000000000000000000001","result":"fail","reasons":["缺少发布时间"]}', $4, $4)`,
		old, id, first, h.clk.Now())
	require.NoError(t, err)
	second := h.user()
	// B8 resets submission_count (CI-A-013 (2)), so the second taker's first submission is seq 1 as well
	_, err = h.pool.Exec(context.Background(), `UPDATE bounties SET taker_id=$2, submission_count=0,
		excluded_taker_ids=ARRAY[$3::char(26)] WHERE id=$1`, id, second, first)
	require.NoError(t, err)
	h.clk.Advance(time.Minute)
	require.Equal(t, http.StatusOK, h.submit(second, newKey(), id, validSubmission()).Code)

	p := h.detailAs(poster, id)
	require.Len(t, p.Submissions, 2)
	assert.Equal(t, old, p.Submissions[0].Id, "ordered by created_at")
	assert.Equal(t, []string{"缺少发布时间"}, p.Submissions[0].PrecheckReasons)
	assert.Equal(t, oapi.SubmissionPrecheckStatus("fail"), p.Submissions[0].PrecheckStatus)
	assert.Nil(t, p.Submissions[0].Note)
	assert.Equal(t, 1, p.Submissions[1].Seq)

	s := h.detailAs(second, id)
	assert.Equal(t, oapi.BountyDetailMyRoleTaker, s.MyRole)
	require.Len(t, s.Submissions, 1)
	assert.Equal(t, 1, s.Submissions[0].Seq)
	assert.NotContains(t, h.get(second, id).Body.String(), "旧接单人的证据")

	f := h.detailAs(first, id)
	assert.Equal(t, oapi.BountyDetailMyRoleOther, f.MyRole)
	assert.Empty(t, f.Submissions)
	assert.Equal(t, second, f.Taker.Id)
}

// Unknown or malformed id: 404 NOT_FOUND; a guest is refused before the id is looked at.
func TestFR_BT_3_GetBountyNotFound_Integration(t *testing.T) {
	h := newHarness(t)
	u := h.user()
	for _, id := range []string{ids.NewULID(), "not-a-ulid", "01arz3ndektsv4rrffq69g5fav"} {
		w := h.get(u, id)
		require.Equal(t, http.StatusNotFound, w.Code, id)
		assert.Equal(t, string(oapi.NOTFOUND), errCode(t, w))
	}
	require.Equal(t, http.StatusUnauthorized, h.get("", ids.NewULID()).Code)
}

// A mode=ai bounty (no hold): hold_state none, compensation_hold 0, and no take for a human (E60).
func TestFR_BT_3_GetBountyAI_Integration(t *testing.T) {
	h := newHarness(t)
	poster := h.user()
	h.fund(poster, 1000)
	id := h.publishedAI(poster, 100)
	d := h.detailAs(h.user(), id)
	assert.Equal(t, oapi.BountySummaryMode("ai"), d.Bounty.Mode)
	assert.Equal(t, oapi.BountyDetailHoldState("none"), d.HoldState)
	assert.Equal(t, oapi.Points(0), d.CompensationHold)
	assert.Empty(t, d.AllowedActions)
}

// No second pool connection inside the read transaction (AGENTS.md §8): 12 concurrent detail reads by three viewers
// on a pool of 2 connections all answer 200.
func TestFR_BT_3_GetBountyPoolBound_Integration(t *testing.T) {
	h := buildHarnessPool(t, false, 2)
	poster, taker, id := h.awaitingAcceptance(100)
	other := h.user()
	viewers := []string{poster, taker, other}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	codes := make([]int, 12)
	start := make(chan struct{})
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			codes[i] = h.call(ctx, http.MethodGet, "/api/v1/bounties/"+id, viewers[i%3], "", nil).Code
		}(i)
	}
	t0 := time.Now()
	close(start)
	wg.Wait()
	t.Logf("12 getBounty calls on a 2-connection pool took %s", time.Since(t0).Round(10*time.Millisecond))
	for _, c := range codes {
		require.Equal(t, http.StatusOK, c)
	}
}
