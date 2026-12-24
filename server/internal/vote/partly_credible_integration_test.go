//go:build integration

package vote

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// Three credibility levels (CI-O-003, migration 0009): castVote kind=credibility takes credible, partly_credible or
// not_credible, each replacing the others in the one row of kind credibility.

// TestFR_CL_4_PartlyCredible_Integration: the three values replace each other in one row; partly_credible_count and
// my_votes.credibility follow at once; participant_count counts the person once; the like row is untouched; the same
// value again writes no event; vote.cast says kind credibility and never the value; ClaimStats matches the contract.
func TestFR_CL_4_PartlyCredible_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	c, u := h.claim(false), h.user()

	require.Equal(t, wantVotes(oapi.MyVotes{Credibility: cred("partly_credible")}), myVotes(t, h.cast(u, c, "", partly)))
	require.Equal(t, wantStats(oapi.ClaimStats{PartlyCredibleCount: intp(1), ParticipantCount: 1}), h.stats(c))

	require.Equal(t, wantVotes(oapi.MyVotes{Credibility: cred("credible")}), myVotes(t, h.cast(u, c, "", credible)),
		"credible replaces partly_credible")
	require.Equal(t, wantStats(oapi.ClaimStats{CredibleCount: 1, ParticipantCount: 1}), h.stats(c))
	require.Equal(t, wantVotes(oapi.MyVotes{Credibility: cred("partly_credible")}), myVotes(t, h.cast(u, c, "", partly)),
		"partly_credible replaces credible")
	require.Equal(t, wantVotes(oapi.MyVotes{Credibility: cred("not_credible")}), myVotes(t, h.cast(u, c, "", notCredible)),
		"not_credible replaces partly_credible")
	require.Equal(t, wantStats(oapi.ClaimStats{NotCredibleCount: 1, ParticipantCount: 1}), h.stats(c))
	require.Equal(t, wantVotes(oapi.MyVotes{Credibility: cred("partly_credible")}), myVotes(t, h.cast(u, c, "", partly)),
		"and back")
	require.Equal(t, 1, h.votes(c), "one row of kind credibility, whatever the value")

	// the same value again with a new key: 200, same answer, no event
	require.Equal(t, wantVotes(oapi.MyVotes{Credibility: cred("partly_credible")}), myVotes(t, h.cast(u, c, "", partly)))

	// the like row is independent of the credibility value
	require.Equal(t, wantVotes(oapi.MyVotes{Like: true, Credibility: cred("partly_credible")}), myVotes(t, h.cast(u, c, "", like)))
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 1, PartlyCredibleCount: intp(1), ParticipantCount: 1}), h.stats(c),
		"two votes of one person: one participant")

	// two more users, one per other level: each count is its own, the three add up to the credibility votes
	myVotes(t, h.cast(h.user(), c, "", credible))
	myVotes(t, h.cast(h.user(), c, "", notCredible))
	s := h.stats(c)
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 1, CredibleCount: 1, PartlyCredibleCount: intp(1), NotCredibleCount: 1,
		ParticipantCount: 3}), s)
	raw, err := json.Marshal(s)
	require.NoError(t, err)
	schemaCheck(t, "ClaimStats", raw)
	require.Contains(t, string(raw), `"partly_credible_count":1`)

	// removeLike leaves the partly_credible vote alone
	require.Equal(t, wantVotes(oapi.MyVotes{Credibility: cred("partly_credible")}), myVotes(t, h.unlike(u, c)))

	changed := map[string]any{"claim_id": c, "user_id": u, "kind": "credibility", "removed": false}
	evs := h.events(c)
	require.Len(t, evs, 9, "5 credibility changes + u's like + two other users + removeLike; the repeated partly is none")
	require.Equal(t, []map[string]any{changed, changed, changed, changed, changed}, evs[:5],
		"partly, credible, partly, not, partly: each change is an event")
	require.Equal(t, "like", evs[5]["kind"], "the event after the five changes is the like: the repeat wrote nothing")
	for _, e := range evs {
		require.NotContains(t, e, "value", "a vote's value is never published")
	}
}

// TestFR_CL_4_EmptyStatsHavePartlyCount_Integration: a claim without votes answers partly_credible_count 0, never a
// missing field, so a client never has to tell "none" from "older server".
func TestFR_CL_4_EmptyStatsHavePartlyCount_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	raw, err := json.Marshal(h.stats(h.claim(false)))
	require.NoError(t, err)
	require.Contains(t, string(raw), `"partly_credible_count":0`)
}

// TestFR_CL_4_PartlyCredibleIdempotency_Integration: a partly_credible vote replayed with its key returns the stored
// answer and writes nothing; the same key with a credible body is 422 IDEMPOTENCY_KEY_REUSED and the vote stays.
func TestFR_CL_4_PartlyCredibleIdempotency_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	c, u := h.claim(false), h.user()
	key := "partly-" + ids.NewULID()
	want := wantVotes(oapi.MyVotes{Credibility: cred("partly_credible")})
	require.Equal(t, want, myVotes(t, h.cast(u, c, key, partly)))
	w := h.cast(u, c, key, partly)
	require.Equal(t, "true", w.Header().Get("Idempotent-Replayed"))
	require.Equal(t, want, myVotes(t, w))
	w = h.cast(u, c, key, credible)
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	require.Equal(t, "IDEMPOTENCY_KEY_REUSED", errOf(t, w).Code)
	require.Equal(t, wantStats(oapi.ClaimStats{PartlyCredibleCount: intp(1), ParticipantCount: 1}), h.stats(c))
	require.Len(t, h.events(c), 1)
}

// TestFR_CL_4_E33_ConcurrentThreeLevels_Integration: 99 parallel castVote calls of one user that rotate through the
// three credibility values all answer 200 and leave one row of kind credibility, counted once (E33 for the new value).
func TestFR_CL_4_E33_ConcurrentThreeLevels_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	c, u := h.claim(false), h.user()
	bodies := []string{credible, partly, notCredible}
	codes := parallel(99, func(i int) int { return h.cast(u, c, "", bodies[i%3]).Code })
	for i, code := range codes {
		require.Equal(t, http.StatusOK, code, "call %d", i)
	}
	require.Equal(t, 1, h.votes(c))
	s := h.stats(c)
	require.Equal(t, 1, s.CredibleCount+*s.PartlyCredibleCount+s.NotCredibleCount, "exactly one of the three levels")
	require.Equal(t, 1, s.ParticipantCount)
}

// TestFR_CL_4_E34_PartlyCredibleFolded_Integration: a partly_credible vote on a folded claim is 409 CLAIM_FOLDED and
// writes nothing, as the other values are.
func TestFR_CL_4_E34_PartlyCredibleFolded_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	c := h.claim(true)
	w := h.cast(h.user(), c, "", partly)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Equal(t, "CLAIM_FOLDED", errOf(t, w).Code)
	require.Equal(t, 0, h.votes(c))
}

// TestFR_CL_4_PartlyCredibleHotActivity_Integration (CI-B-009, CI-O-003): a first partly_credible vote is a new vote
// row (Total, Recent); a change between the three values is participation (LastAt moves) but no new row.
func TestFR_CL_4_PartlyCredibleHotActivity_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	c, u := h.claim(false), h.user()
	myVotes(t, h.cast(u, c, "", partly))
	a := h.activity(time.Now().Add(-time.Hour), c)
	require.Equal(t, ClaimActivity{Total: 1, Recent: 1, LastAt: a.LastAt}, a, "a first partly_credible vote is a new vote")

	since := a.LastAt.Add(time.Microsecond) // just after the first write (see TestFR_CL_4_DislikeHotActivity_Integration)
	for _, b := range []string{credible, partly, notCredible} {
		myVotes(t, h.cast(u, c, "", b))
	}
	n := h.activity(since, c)
	require.Equal(t, int64(1), n.Total, "still one row")
	require.Equal(t, int64(0), n.Recent, "a change is no new vote")
	require.True(t, n.LastAt.After(a.LastAt), "but it is participation: the latest activity moved")
}

// TestFR_CL_4_PartlyCredibleForgetsClaimPage_Integration (NFR-CACHE): a partly_credible vote and a change to or from
// it each drop the cached claim page after the commit; a refused one (creator, folded claim) drops nothing.
func TestFR_CL_4_PartlyCredibleForgetsClaimPage_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	spy := &pagesSpy{}
	rdb, n := testenv.Redis(t)
	log := logging.NewTo(io.Discard, "api-server", "debug")
	h.e = httpx.NewEngine(log)
	httpx.Mount(h.e, []httpx.Module{Module(Deps{
		Pool: h.pool, Redis: rdb, NS: n, Clock: clock.Real{}, Gates: authtest.Gates(h.accts), Log: log, Claims: claimsAdapter{}, Pages: spy,
	})})
	creator := h.user()
	c, u := testenv.NewClaim(t, h.pool, creator, false).ID, h.user()

	myVotes(t, h.cast(u, c, "", partly))
	myVotes(t, h.cast(u, c, "", credible))
	myVotes(t, h.cast(u, c, "", partly))
	require.Equal(t, []string{c, c, c}, spy.ids)

	require.Equal(t, http.StatusForbidden, h.cast(creator, c, "", partly).Code)
	require.Equal(t, http.StatusConflict, h.cast(u, h.claim(true), "", partly).Code)
	require.Equal(t, 3, spy.count(), "a refused partly_credible vote drops no page")

	mine, err := Reader{}.Mine(context.Background(), h.pool, c, u)
	require.NoError(t, err)
	require.Equal(t, cred("partly_credible"), mine.Credibility)
}
