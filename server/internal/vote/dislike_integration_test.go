//go:build integration

package vote

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"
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

// Dislike (CI-O-002, migration 0008): castVote kind=like takes value like or dislike, each replacing the other.

// TestFR_CL_4_Dislike_Integration: like and dislike replace each other in the one row of kind like; dislike_count and
// my_votes.dislike follow at once; participant_count stays the number of people with any vote; the credibility vote
// is untouched; the same dislike again writes nothing; removeLike removes a dislike too; vote.cast says kind like and
// never the value.
func TestFR_CL_4_Dislike_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	c, u := h.claim(false), h.user()

	require.Equal(t, wantVotes(oapi.MyVotes{Dislike: boolp(true)}), myVotes(t, h.cast(u, c, "", dislike)))
	require.Equal(t, wantStats(oapi.ClaimStats{DislikeCount: intp(1), ParticipantCount: 1}), h.stats(c))

	require.Equal(t, wantVotes(oapi.MyVotes{Like: true}), myVotes(t, h.cast(u, c, "", like)), "like replaces dislike")
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 1, ParticipantCount: 1}), h.stats(c))
	require.Equal(t, wantVotes(oapi.MyVotes{Dislike: boolp(true)}), myVotes(t, h.cast(u, c, "", dislike)), "and back")
	require.Equal(t, 1, h.votes(c), "one row of kind like, whatever the value")

	// the same dislike again with a new key: 200, same answer, no event
	require.Equal(t, wantVotes(oapi.MyVotes{Dislike: boolp(true)}), myVotes(t, h.cast(u, c, "", dislike)))

	// credibility is independent of the like column
	m := myVotes(t, h.cast(u, c, "", credible))
	require.Equal(t, wantVotes(oapi.MyVotes{Dislike: boolp(true), Credibility: cred("credible")}), m)
	require.Equal(t, wantStats(oapi.ClaimStats{DislikeCount: intp(1), CredibleCount: 1, ParticipantCount: 1}), h.stats(c),
		"two votes of one person: one participant")

	// a second user likes: counts add up, each person once
	u2 := h.user()
	myVotes(t, h.cast(u2, c, "", like))
	s := h.stats(c)
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 1, DislikeCount: intp(1), CredibleCount: 1, ParticipantCount: 2}), s)
	raw, err := json.Marshal(s)
	require.NoError(t, err)
	schemaCheck(t, "ClaimStats", raw)
	require.Contains(t, string(raw), `"dislike_count":1`)

	// removeLike removes the dislike, the credibility vote stays
	require.Equal(t, wantVotes(oapi.MyVotes{Credibility: cred("credible")}), myVotes(t, h.unlike(u, c)))
	require.Equal(t, wantStats(oapi.ClaimStats{LikeCount: 1, CredibleCount: 1, ParticipantCount: 2}), h.stats(c))
	require.Equal(t, wantVotes(oapi.MyVotes{Credibility: cred("credible")}), myVotes(t, h.unlike(u, c)), "twice: no error")

	changed := map[string]any{"claim_id": c, "user_id": u, "kind": "like", "removed": false}
	require.Equal(t, []map[string]any{
		changed, changed, changed, // dislike, like, dislike: each change is an event; the repeated dislike is none
		{"claim_id": c, "user_id": u, "kind": "credibility", "removed": false},
		{"claim_id": c, "user_id": u2, "kind": "like", "removed": false},
		{"claim_id": c, "user_id": u, "kind": "like", "removed": true}, // the second removal deleted nothing
	}, h.events(c), "kind like for a dislike too, no value in the payload")
}

// TestFR_CL_4_DislikeIdempotency_Integration: a dislike replayed with its key returns the stored answer and writes
// nothing; the same key with a like body is 422 IDEMPOTENCY_KEY_REUSED and the dislike stays.
func TestFR_CL_4_DislikeIdempotency_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	c, u := h.claim(false), h.user()
	key := "dis-" + ids.NewULID()
	require.Equal(t, wantVotes(oapi.MyVotes{Dislike: boolp(true)}), myVotes(t, h.cast(u, c, key, dislike)))
	w := h.cast(u, c, key, dislike)
	require.Equal(t, "true", w.Header().Get("Idempotent-Replayed"))
	require.Equal(t, wantVotes(oapi.MyVotes{Dislike: boolp(true)}), myVotes(t, w))
	w = h.cast(u, c, key, like)
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	require.Equal(t, "IDEMPOTENCY_KEY_REUSED", errOf(t, w).Code)
	require.Equal(t, wantStats(oapi.ClaimStats{DislikeCount: intp(1), ParticipantCount: 1}), h.stats(c))
	require.Len(t, h.events(c), 1)
}

// TestFR_CL_4_E33_ConcurrentLikeDislike_Integration: 100 parallel castVote calls of one user that alternate between
// like and dislike all answer 200 and leave one row of kind like, counted once (E33 for the new value).
func TestFR_CL_4_E33_ConcurrentLikeDislike_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	c, u := h.claim(false), h.user()
	codes := parallel(100, func(i int) int {
		if i%2 == 1 {
			return h.cast(u, c, "", dislike).Code
		}
		return h.cast(u, c, "", like).Code
	})
	for i, code := range codes {
		require.Equal(t, http.StatusOK, code, "call %d", i)
	}
	require.Equal(t, 1, h.votes(c))
	s := h.stats(c)
	require.Equal(t, 1, s.LikeCount+*s.DislikeCount, "one like or one dislike, never both")
	require.Equal(t, 1, s.ParticipantCount)

	mine, err := Reader{}.Mine(context.Background(), h.pool, c, u)
	require.NoError(t, err)
	require.NotEqual(t, mine.Like, *mine.Dislike, "exactly one of like and dislike is true")
}

// TestFR_CL_4_DislikeHotActivity_Integration (CI-B-009, CI-O-002): a change between like and dislike is
// participation once per user, as a changed credibility vote is today: it moves the latest activity (LastAt), but it
// is no new vote row, so the new-vote count of the window (Recent) and claims.vote_count (Total) do not grow, however
// often the value flips. A first dislike is a new vote like a first like.
func TestFR_CL_4_DislikeHotActivity_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	c, u := h.claim(false), h.user()
	myVotes(t, h.cast(u, c, "", dislike))
	a := h.activity(time.Now().Add(-time.Hour), c)
	require.Equal(t, ClaimActivity{Total: 1, Recent: 1, LastAt: a.LastAt}, a, "a first dislike is a new vote")

	// A window that starts just after the first dislike was written (created_at = updated_at = a.LastAt). The rows
	// cannot be aged by SQL instead: the touch_updated_at trigger (migration 0001) sets updated_at on every UPDATE.
	since := a.LastAt.Add(time.Microsecond)
	require.Equal(t, int64(0), h.activity(since, c).Recent)
	for _, b := range []string{like, dislike, like} {
		myVotes(t, h.cast(u, c, "", b))
	}
	n := h.activity(since, c)
	require.Equal(t, int64(1), n.Total, "still one row")
	require.Equal(t, int64(0), n.Recent, "a change is no new vote, however often it flips")
	require.True(t, n.LastAt.After(a.LastAt), "but it is participation: the latest activity moved (%v -> %v)", a.LastAt, n.LastAt)
}

func (h *harness) activity(since time.Time, claimID string) ClaimActivity {
	h.t.Helper()
	m, err := Reader{}.Activity(context.Background(), h.pool, since, []string{claimID})
	require.NoError(h.t, err)
	return m[claimID]
}

// pagesSpy records ClaimPages.Forget calls.
type pagesSpy struct {
	mu  sync.Mutex
	ids []string
}

func (p *pagesSpy) Forget(_ context.Context, id string) {
	p.mu.Lock()
	p.ids = append(p.ids, id)
	p.mu.Unlock()
}

func (p *pagesSpy) count() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.ids) }

// TestFR_CL_4_DislikeForgetsClaimPage_Integration (NFR-CACHE): a dislike, a change from dislike to like and removing
// a dislike each drop the cached claim page after the commit, as a like does; a refused dislike drops nothing.
func TestFR_CL_4_DislikeForgetsClaimPage_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	spy := &pagesSpy{}
	rdb, n := testenv.Redis(t)
	log := logging.NewTo(io.Discard, "api-server", "debug")
	h.e = httpx.NewEngine(log)
	httpx.Mount(h.e, []httpx.Module{Module(Deps{
		Pool: h.pool, Redis: rdb, NS: n, Clock: clock.Real{}, Gates: authtest.Gates(h.accts), Log: log, Claims: claimsAdapter{}, Pages: spy,
	})})
	c, u := h.claim(false), h.user()

	myVotes(t, h.cast(u, c, "", dislike))
	require.Equal(t, 1, spy.count())
	myVotes(t, h.cast(u, c, "", like))
	require.Equal(t, 2, spy.count())
	myVotes(t, h.cast(u, c, "", dislike))
	myVotes(t, h.unlike(u, c))
	require.Equal(t, 4, spy.count())
	require.Equal(t, []string{c, c, c, c}, spy.ids)

	require.Equal(t, http.StatusConflict, h.cast(u, h.claim(true), "", dislike).Code)
	require.Equal(t, 4, spy.count(), "a refused dislike drops no page")
}
