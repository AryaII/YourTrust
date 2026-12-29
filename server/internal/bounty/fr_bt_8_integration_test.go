//go:build integration

package bounty

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// FR-BT-8 (CI-O-008): the poster and the taker of a completed bounty rate each other once each, within
// bounty.rating_window_days (7) of completion. A rating is seen by its author, and by the rated user once both have
// rated or the window is closed; only those count in the rated user's service_rating.

const ratingWindow = 7 * 24 * time.Hour

func ratePath(id string) string { return "/api/v1/bounties/" + id + "/ratings" }

func (h *harness) rate(user, key, id string, body any) *httptest.ResponseRecorder {
	return h.call(context.Background(), http.MethodPost, ratePath(id), user, key, body)
}

func stars(n int, comment string) map[string]any {
	b := map[string]any{"stars": n}
	if comment != "" {
		b["comment"] = comment
	}
	return b
}

// completed brings a mode=human bounty to completed through the API (accept, B10) and returns the completion time.
func (h *harness) completed(reward int64) (poster, taker, id string, at time.Time) {
	h.t.Helper()
	poster, taker, id = h.passed(reward)
	at = h.clk.Now()
	w := h.accept(poster, newKey(), id)
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	return poster, taker, id, at
}

func (h *harness) ratingRows(id string) int64 {
	return h.count(`SELECT count(*) FROM service_ratings WHERE bounty_id=$1`, id)
}

func (h *harness) summary(user string) oapi.ServiceRatingSummary {
	h.t.Helper()
	s, err := ServiceRatingOf(context.Background(), h.pool, user, ratingWindow, h.clk.Now())
	require.NoError(h.t, err)
	return s
}

func requireRated(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, oapi.Ok{Ok: true}, decode[oapi.Ok](t, w))
}

func hasRate(d oapi.BountyDetail) bool {
	for _, a := range d.AllowedActions {
		if a == oapi.BountyDetailAllowedActionsRate {
			return true
		}
	}
	return false
}

// Each party rates once: 201 {ok:true}, the row points at the other party; the same key replays the 201 and writes
// nothing; another key gets 409 and the first rating stays as it was (never changed).
func TestFR_BT_8_RateOnceEach_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id, _ := h.completed(100)
	outboxBefore := h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id=$1`, id)
	eventsBefore := h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1`, id)

	key := newKey()
	requireRated(t, h.rate(poster, key, id, stars(5, "  核实得很仔细  ")))
	w := h.rate(poster, key, id, stars(5, "  核实得很仔细  "))
	requireRated(t, w)
	assert.Equal(t, "true", w.Header().Get("Idempotent-Replayed"))
	w = h.rate(poster, newKey(), id, stars(1, "改主意了"))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), errCode(t, w))

	requireRated(t, h.rate(taker, newKey(), id, stars(4, "")))
	assert.EqualValues(t, 2, h.ratingRows(id))
	assert.EqualValues(t, 1, h.count(`SELECT count(*) FROM service_ratings WHERE bounty_id=$1 AND from_user=$2 AND to_user=$3
		AND stars=5 AND comment='核实得很仔细'`, id, poster, taker), "trimmed comment, first rating kept")
	assert.EqualValues(t, 1, h.count(`SELECT count(*) FROM service_ratings WHERE bounty_id=$1 AND from_user=$2 AND to_user=$3
		AND stars=4 AND comment IS NULL`, id, taker, poster))
	assert.Equal(t, outboxBefore, h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id=$1`, id),
		"a rating publishes nothing")
	assert.Equal(t, eventsBefore, h.count(`SELECT count(*) FROM bounty_events WHERE bounty_id=$1`, id),
		"a rating is not a transition")
}

// 403 for a caller who is not a party; 409 on a bounty that is not completed (pending_acceptance, refunded); 404 for
// an unknown id. Nothing is written in any case.
func TestFR_BT_8_RefusedCallers_Integration(t *testing.T) {
	h := newHarness(t)
	_, _, id, _ := h.completed(100)
	w := h.rate(h.user(), newKey(), id, stars(3, ""))
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Equal(t, string(oapi.FORBIDDEN), errCode(t, w))

	poster, taker, pending := h.passed(100)
	for _, u := range []string{poster, taker} {
		w = h.rate(u, newKey(), pending, stars(3, ""))
		require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
		assert.Equal(t, string(oapi.ILLEGALSTATETRANSITION), errCode(t, w))
	}
	require.Equal(t, http.StatusOK, h.reject(poster, newKey(), pending, rejectBody()).Code)
	require.Equal(t, http.StatusOK, h.acceptResult(taker, newKey(), pending).Code)
	w = h.rate(poster, newKey(), pending, stars(3, ""))
	require.Equal(t, http.StatusConflict, w.Code, "refunded: nothing to rate")

	w = h.rate(poster, newKey(), "01J0000000000000000000NONE", stars(3, ""))
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	assert.EqualValues(t, 0, h.ratingRows(id)+h.ratingRows(pending))
}

// The window is [completion, completion + 7 d): a rating one second before the end is accepted, one at the end is
// refused with 409, and "rate" leaves allowed_actions at the same moment.
func TestFR_BT_8_WindowCloses_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id, at := h.completed(100)
	h.clk.Set(at.Add(ratingWindow - time.Second))
	assert.True(t, hasRate(h.detailAs(taker, id)))
	requireRated(t, h.rate(poster, newKey(), id, stars(5, "")))

	h.clk.Set(at.Add(ratingWindow))
	assert.False(t, hasRate(h.detailAs(taker, id)))
	w := h.rate(taker, newKey(), id, stars(2, ""))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.EqualValues(t, 1, h.ratingRows(id))
}

// 400 with the field named, nothing written: stars outside 1–5, not a bare integer, missing; comment over 500
// characters, with a control character, not a string.
func TestFR_BT_8_Validation_Integration(t *testing.T) {
	h := newHarness(t)
	poster, _, id, _ := h.completed(100)
	cases := []struct {
		name  string
		body  any
		field string
	}{
		{"stars 0", map[string]any{"stars": 0}, "stars"},
		{"stars 6", map[string]any{"stars": 6}, "stars"},
		{"stars as text", map[string]any{"stars": "5"}, "stars"},
		{"stars fraction", map[string]any{"stars": 4.5}, "stars"},
		{"no stars", map[string]any{"comment": "好"}, "stars"},
		{"comment too long", map[string]any{"stars": 5, "comment": strings.Repeat("评", 501)}, "comment"},
		{"comment control", map[string]any{"stars": 5, "comment": "好\x07"}, "comment"},
		{"comment number", map[string]any{"stars": 5, "comment": 5}, "comment"},
	}
	for _, c := range cases {
		w := h.rate(poster, newKey(), id, c.body)
		require.Equal(t, http.StatusBadRequest, w.Code, c.name+": "+w.Body.String())
		assert.Contains(t, errFields(t, w), c.field, c.name)
	}
	assert.EqualValues(t, 0, h.ratingRows(id))
	requireRated(t, h.rate(poster, newKey(), id, map[string]any{"stars": 5, "comment": strings.Repeat("评", 500)}))
}

// Visibility on both sides of "both rated": after the poster rates, the poster sees my_rating, the taker sees
// nothing of it, and neither summary counts it; once the taker rates, each sees the other's rating and both
// summaries count one. A third user and a reader without a login get nulls and no "rate". Bodies pass the schema.
func TestFR_BT_8_VisibleWhenBothRated_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id, at := h.completed(100)
	closes := at.Add(ratingWindow)

	d := h.detailAs(poster, id)
	require.NotNil(t, d.RatingClosesAt)
	assert.True(t, closes.Equal(*d.RatingClosesAt))
	assert.Nil(t, d.MyRating)
	assert.Nil(t, d.TheirRating)
	assert.True(t, hasRate(d))

	requireRated(t, h.rate(poster, newKey(), id, stars(5, "很专业")))
	d = h.detailAs(poster, id)
	require.NotNil(t, d.MyRating)
	assert.Equal(t, 5, d.MyRating.Stars)
	assert.Equal(t, "很专业", *d.MyRating.Comment)
	assert.Nil(t, d.TheirRating)
	assert.False(t, hasRate(d), "rated: no second rating")
	d = h.detailAs(taker, id)
	assert.Nil(t, d.MyRating)
	assert.Nil(t, d.TheirRating, "hidden until the taker rates or the window closes")
	assert.True(t, hasRate(d))
	assert.Equal(t, oapi.ServiceRatingSummary{}, h.summary(taker), "a hidden rating is not counted")

	requireRated(t, h.rate(taker, newKey(), id, stars(4, "")))
	d = h.detailAs(taker, id)
	require.NotNil(t, d.TheirRating)
	assert.Equal(t, 5, d.TheirRating.Stars)
	require.NotNil(t, d.MyRating)
	assert.Nil(t, d.MyRating.Comment)
	d = h.detailAs(poster, id)
	require.NotNil(t, d.TheirRating)
	assert.Equal(t, 4, d.TheirRating.Stars)
	requireSummary(t, h.summary(taker), 1, 5.0)
	requireSummary(t, h.summary(poster), 1, 4.0)

	for _, d := range []oapi.BountyDetail{h.detailAs(h.user(), id), h.getAs("", id)} {
		assert.Nil(t, d.MyRating)
		assert.Nil(t, d.TheirRating)
		assert.Nil(t, d.RatingClosesAt)
		assert.False(t, hasRate(d))
	}
}

// Visibility on both sides of the window: only the poster rates; one second before the window closes the taker sees
// nothing and the taker's summary does not move; at the close the taker sees it and the summary counts it.
func TestFR_BT_8_VisibleWhenWindowCloses_Integration(t *testing.T) {
	h := newHarness(t)
	poster, taker, id, at := h.completed(100)
	requireRated(t, h.rate(poster, newKey(), id, stars(2, "慢")))

	h.clk.Set(at.Add(ratingWindow - time.Second))
	assert.Nil(t, h.detailAs(taker, id).TheirRating)
	assert.Equal(t, 0, h.summary(taker).Count)

	h.clk.Set(at.Add(ratingWindow))
	d := h.detailAs(taker, id)
	require.NotNil(t, d.TheirRating)
	assert.Equal(t, 2, d.TheirRating.Stars)
	assert.Nil(t, d.MyRating)
	assert.False(t, hasRate(d))
	requireSummary(t, h.summary(taker), 1, 2.0)
	assert.Nil(t, h.detailAs(poster, id).TheirRating, "the taker never rated")
}

// The average does not move while a rating is hidden: the taker has a visible 5 from bounty A; a 1 on bounty B stays
// out of count and mean until B's window closes, then the mean is (5+1)/2 = 3.0.
func TestFR_BT_8_AverageIgnoresHidden_Integration(t *testing.T) {
	h := newHarness(t)
	posterA, taker, a, _ := h.completed(100)
	requireRated(t, h.rate(posterA, newKey(), a, stars(5, "")))
	requireRated(t, h.rate(taker, newKey(), a, stars(5, "")))

	posterB, idB := h.openBounty(100)
	require.Equal(t, http.StatusOK, h.take(taker, newKey(), idB).Code)
	sub := h.resubmit(taker, idB)
	_, err := h.applyResult(precheckResult(idB, sub, 1, true))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, h.accept(posterB, newKey(), idB).Code)
	completedB := h.clk.Now()
	requireRated(t, h.rate(posterB, newKey(), idB, stars(1, "")))

	requireSummary(t, h.summary(taker), 1, 5.0)
	h.clk.Set(completedB.Add(ratingWindow))
	requireSummary(t, h.summary(taker), 2, 3.0)
}

// UTrust AI as the taker of a mode=ai bounty is rated by the poster and rates nobody (403); the poster's rating of
// it is seen after the window closes, as the AI never answers.
func TestFR_BT_8_AIRatedNeverRates_Integration(t *testing.T) {
	h := newHarness(t)
	poster := h.user()
	h.fund(poster, 1000)
	id := h.publishedAIAPI(poster, 100)
	ai := h.aiUser()
	_, err := h.applyVerify(h.verifyOK(id, ai))
	require.NoError(t, err)
	sub := h.resubmitID(id, ai)
	_, err = h.applyResult(precheckResult(id, sub, 1, true))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, h.accept(poster, newKey(), id).Code)
	at := h.clk.Now()

	w := h.rate(ai, newKey(), id, stars(5, ""))
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.False(t, hasRate(h.getAs(ai, id)), "never offered to UTrust AI")
	requireRated(t, h.rate(poster, newKey(), id, stars(4, "")))
	assert.Equal(t, 0, h.summary(ai).Count)
	h.clk.Set(at.Add(ratingWindow))
	requireSummary(t, h.summary(ai), 1, 4.0)
}

// AGENTS.md §8: 12 concurrent ratings of the same poster with different keys on a pool of 2 connections: exactly one
// 201, eleven 409, one row; nothing deadlocks.
func TestFR_BT_8_ConcurrentRatesOneWins_Integration(t *testing.T) {
	h := buildHarnessPool(t, true, 2)
	poster, _, id, _ := h.completed(100)
	var mu sync.Mutex
	codes := map[int]int{}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			w := h.rate(poster, newKey(), id, stars(3, ""))
			mu.Lock()
			codes[w.Code]++
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	assert.Equal(t, map[int]int{http.StatusCreated: 1, http.StatusConflict: 11}, codes)
	assert.EqualValues(t, 1, h.ratingRows(id))
}

func requireSummary(t *testing.T, s oapi.ServiceRatingSummary, count int, avg float32) {
	t.Helper()
	assert.Equal(t, count, s.Count)
	require.NotNil(t, s.Average)
	assert.InDelta(t, avg, *s.Average, 0.001)
}

// resubmitID is the newest submission of taker on bounty id (for a taker that submitted through a result, not the API).
func (h *harness) resubmitID(id, taker string) string {
	h.t.Helper()
	var sub string
	require.NoError(h.t, h.pool.QueryRow(context.Background(),
		`SELECT id FROM bounty_submissions WHERE bounty_id=$1 AND taker_id=$2 ORDER BY seq DESC LIMIT 1`, id, taker).Scan(&sub))
	return sub
}
