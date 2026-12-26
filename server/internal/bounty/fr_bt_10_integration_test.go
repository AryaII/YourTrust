//go:build integration

package bounty

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// FR-BT-10: the bounty page is split into the poster's view and the taker's view, and each side may only do its own
// actions: a role that calls the other side's action endpoint gets 403 (PRD 3.4 and 13.4 状态与权限).

// fr10Snap is everything a refused action must leave untouched: the bounty row, its events, outbox rows and
// postings, both parties' balances, due_at, the reject reason and the submissions.
type fr10Snap struct {
	accSnap
	submissions, submissionCount int64
}

func (h *harness) fr10Snap(id, poster, taker string) fr10Snap {
	h.t.Helper()
	return fr10Snap{
		accSnap:         h.accSnap(id, poster, taker),
		submissions:     h.count(`SELECT count(*) FROM bounty_submissions WHERE bounty_id=$1`, id),
		submissionCount: h.count(`SELECT submission_count FROM bounties WHERE id=$1`, id),
	}
}

// fr10Endpoint is one party action endpoint and the role that owns it.
type fr10Endpoint struct {
	name  oapi.BountyDetailAllowedActions
	owner oapi.BountyDetailMyRole
	call  func(h *harness, user, id string) *httptest.ResponseRecorder
}

var fr10Endpoints = []fr10Endpoint{
	{oapi.BountyDetailAllowedActionsCancel, oapi.BountyDetailMyRolePoster,
		func(h *harness, u, id string) *httptest.ResponseRecorder { return h.cancel(u, newKey(), id) }},
	{oapi.BountyDetailAllowedActionsAccept, oapi.BountyDetailMyRolePoster,
		func(h *harness, u, id string) *httptest.ResponseRecorder { return h.accept(u, newKey(), id) }},
	{oapi.BountyDetailAllowedActionsReject, oapi.BountyDetailMyRolePoster,
		func(h *harness, u, id string) *httptest.ResponseRecorder {
			return h.reject(u, newKey(), id, rejectBody())
		}},
	{oapi.BountyDetailAllowedActionsSubmit, oapi.BountyDetailMyRoleTaker,
		func(h *harness, u, id string) *httptest.ResponseRecorder {
			return h.submit(u, newKey(), id, validSubmission())
		}},
	{oapi.BountyDetailAllowedActionsAcceptResult, oapi.BountyDetailMyRoleTaker,
		func(h *harness, u, id string) *httptest.ResponseRecorder { return h.acceptResult(u, newKey(), id) }},
}

// Every state a bounty reaches before M7, through the real endpoints and transitions; in each, every caller (the
// poster, the taker when there is one, and another user) calls every action endpoint it does not own: 403 FORBIDDEN
// and nothing written, whatever the state (the role is checked before the state, so the answer does not tell the
// caller which actions the other side has now). In the same states, getBounty never offers a caller an action of
// the other side. The poster calling take is E59 (403 CANNOT_TAKE_OWN_BOUNTY, checked after the open status by the
// contract's order, so only in open). The owner's own call is the control: in the states where it is offered it
// succeeds (open/cancel, in_progress/submit, pending_acceptance/accept and reject, rejected/accept_result), which the
// last block proves for the same bounties.
func TestFR_BT_10_WrongRoleGets403_Integration(t *testing.T) {
	h := newHarness(t)
	type fixture struct {
		state         Status
		poster, taker string // taker "" when the bounty has none
		id            string
	}
	var fx []fixture
	add := func(st Status, poster, taker, id string) {
		require.Equal(t, string(st), h.snap(id, poster).status, "fixture %s", st)
		fx = append(fx, fixture{st, poster, taker, id})
	}
	p, id := h.openBounty(100)
	add(StatusOpen, p, "", id)
	p, tk, id := h.inProgress(100)
	add(StatusInProgress, p, tk, id)
	p, tk, id, _ = h.submitted(100)
	add(StatusAIPrecheck, p, tk, id)
	p, tk, id = h.awaitingAcceptance(100)
	add(StatusPendingAcceptance, p, tk, id)
	p, tk, id = h.rejectedBounty(100)
	add(StatusRejected, p, tk, id)
	p, tk, id = h.awaitingAcceptance(100)
	require.Equal(t, http.StatusOK, h.accept(p, newKey(), id).Code)
	add(StatusCompleted, p, tk, id)
	p, tk, id = h.rejectedBounty(100)
	require.Equal(t, http.StatusOK, h.acceptResult(tk, newKey(), id).Code)
	add(StatusRefunded, p, tk, id)
	p, id = h.openBounty(100)
	require.Equal(t, http.StatusOK, h.cancel(p, newKey(), id).Code)
	add(StatusCancelled, p, "", id)
	stranger := h.user()

	for _, f := range fx {
		callers := map[oapi.BountyDetailMyRole]string{oapi.BountyDetailMyRolePoster: f.poster, oapi.BountyDetailMyRoleOther: stranger}
		if f.taker != "" {
			callers[oapi.BountyDetailMyRoleTaker] = f.taker
		}
		balanceOf := f.taker
		if balanceOf == "" {
			balanceOf = stranger
		}
		for role, user := range callers {
			for _, a := range h.detailAs(user, f.id).AllowedActions {
				assert.Equal(t, actionOwner[a], role, "%s: getBounty offers %s to %s", f.state, a, role)
			}
			for _, ep := range fr10Endpoints {
				if ep.owner == role {
					continue
				}
				t.Run(fmt.Sprintf("%s/%s calls %s", f.state, role, ep.name), func(t *testing.T) {
					before := h.fr10Snap(f.id, f.poster, balanceOf)
					w := ep.call(h, user, f.id)
					require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
					assert.Equal(t, string(oapi.FORBIDDEN), errCode(t, w))
					assert.Equal(t, before, h.fr10Snap(f.id, f.poster, balanceOf), "a refused call writes nothing")
				})
			}
		}
		if f.state == StatusOpen {
			before := h.snap(f.id, f.poster)
			h.requireRefused(h.take(f.poster, newKey(), f.id), http.StatusForbidden, oapi.CANNOTTAKEOWNBOUNTY, f.id, f.poster, before)
		}
	}

	// control: after all the refusals, each owner's own action still goes through where the state offers it
	for _, f := range fx {
		var w *httptest.ResponseRecorder
		switch f.state {
		case StatusOpen:
			w = h.cancel(f.poster, newKey(), f.id)
		case StatusInProgress:
			w = h.submit(f.taker, newKey(), f.id, validSubmission())
		case StatusPendingAcceptance:
			w = h.reject(f.poster, newKey(), f.id, rejectBody())
		case StatusRejected:
			w = h.acceptResult(f.taker, newKey(), f.id)
		default:
			continue
		}
		require.Equal(t, http.StatusOK, w.Code, "%s: %s", f.state, w.Body.String())
	}
	requireLedgerInvariants(t, h.pool)
}

// What each role sees of one rejected bounty (PRD 13.4, BountyDetail): the poster and the taker see the submission
// with its materials and the reject reason, each with its own actions only (the poster none after rejecting, the
// taker accept_result); another user sees the card, the criteria, the taker and the timeline, but no submission, no
// reject reason, no material link and no action. After a reopen (B8) the former taker is another user: it no longer
// sees even its own submissions, and the poster still sees all of them.
func TestFR_BT_10_ViewsByRole_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id := h.rejectedBounty(100)
	stranger := h.user()

	p := h.detailAs(poster, id)
	tk := h.detailAs(taker, id)
	o := h.detailAs(stranger, id)

	assert.Equal(t, oapi.BountyDetailMyRolePoster, p.MyRole)
	assert.Equal(t, oapi.BountyDetailMyRoleTaker, tk.MyRole)
	assert.Equal(t, oapi.BountyDetailMyRoleOther, o.MyRole)

	require.Len(t, p.Submissions, 1)
	assert.Equal(t, p.Submissions, tk.Submissions, "both parties see the submission")
	require.NotNil(t, p.Submissions[0].Evidence[1].Materials, "with its material links")
	for _, d := range []oapi.BountyDetail{p, tk} {
		require.NotNil(t, d.RejectReason)
		assert.Equal(t, validRejectReason, *d.RejectReason)
	}
	assert.Empty(t, p.AllowedActions, "the poster has nothing to do once rejected")
	assert.Equal(t, []oapi.BountyDetailAllowedActions{oapi.BountyDetailAllowedActionsAcceptResult}, tk.AllowedActions)

	assert.Equal(t, []oapi.Submission{}, o.Submissions)
	assert.Nil(t, o.RejectReason)
	assert.Empty(t, o.AllowedActions)
	assert.Equal(t, p.Bounty, o.Bounty)
	assert.Equal(t, p.Taker, o.Taker)
	assert.Equal(t, p.AcceptanceCriteria, o.AcceptanceCriteria)
	assert.Equal(t, p.Timeline, o.Timeline)
	raw := h.get(stranger, id).Body.String()
	assert.NotContains(t, raw, validRejectReason)
	assert.NotContains(t, raw, "原始报道写的是")
	assert.NotContains(t, raw, "download_url")

	// B8: three failed pre-checks reopen the bounty; the former taker becomes another user
	rp, oldTaker, rid, sub := h.submitted(100)
	h.failRounds(rid, oldTaker, sub)
	former := h.detailAs(oldTaker, rid)
	assert.Equal(t, oapi.BountyDetailMyRoleOther, former.MyRole)
	assert.Equal(t, []oapi.Submission{}, former.Submissions, "a former taker no longer sees its submissions")
	assert.Empty(t, former.AllowedActions, "excluded from taking it again")
	assert.Len(t, h.detailAs(rp, rid).Submissions, 3, "the poster still sees all three")
	for _, ep := range fr10Endpoints {
		if ep.owner == oapi.BountyDetailMyRoleTaker {
			w := ep.call(h, oldTaker, rid)
			assert.Equal(t, http.StatusForbidden, w.Code, "former taker calls %s: %s", ep.name, w.Body.String())
		}
	}
}
