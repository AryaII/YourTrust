//go:build integration

package account

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// fakeReviews is ReviewCounts over a map; it reads on the transaction it is given, so a call outside the switch's
// transaction fails the test.
type fakeReviews struct{ n map[string]int64 }

func (f fakeReviews) CompletedReviews(ctx context.Context, tx pgx.Tx, userID string) (int64, error) {
	var one int
	if err := tx.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
		return 0, err
	}
	return f.n[userID], nil
}

type gapBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details struct {
		Gaps []struct {
			Requirement string  `json:"requirement"`
			Domain      *string `json:"domain"`
			Required    *int64  `json:"required"`
			Current     *int64  `json:"current"`
			Missing     *int64  `json:"missing"`
		} `json:"gaps"`
	} `json:"details"`
}

func (h *harness) score(userID, domain string, score int) {
	_, err := h.pool.Exec(context.Background(), `INSERT INTO user_domain_reputation (id, user_id, domain, score)
		VALUES ($1, $2, $3::yt_domain, $4) ON CONFLICT (user_id, domain) DO UPDATE SET score = EXCLUDED.score`,
		ids.NewULID(), userID, domain, score)
	require.NoError(h.t, err)
}

func (h *harness) roles(userID string) (reviewer, arbitrator bool, version int) {
	require.NoError(h.t, h.pool.QueryRow(context.Background(),
		`SELECT is_reviewer, is_arbitrator, version FROM users WHERE id = $1`, userID).Scan(&reviewer, &arbitrator, &version))
	return
}

func (h *harness) switchRole(tok, role string, enabled bool) (int, settingsBody, gapBody) {
	h.t.Helper()
	w := h.do(http.MethodPost, "/api/v1/settings/"+role, tok, map[string]bool{"enabled": enabled})
	var s settingsBody
	var g gapBody
	if w.Code == http.StatusOK {
		checkSettingsSchema(h.t, w.Body)
		require.NoError(h.t, json.Unmarshal(w.Body.Bytes(), &s))
	} else {
		require.NoError(h.t, json.Unmarshal(w.Body.Bytes(), &g), w.Body.String())
	}
	return w.Code, s, g
}

// TestFR_AC_6_ReviewerSwitch_Integration: 60 in one domain is enough (the highest domain counts, not the sum); 59 is
// 403 FORBIDDEN naming the domain and the gap, and writes nothing; no reputation at all is current 0 with no domain.
// Switching on twice changes the row once.
func TestFR_AC_6_ReviewerSwitch_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	id, tok := h.settingsUser()
	h.score(id, "health", 59)
	h.score(id, "finance", 40)

	code, _, g := h.switchRole(tok, "reviewer", true)
	require.Equal(t, http.StatusForbidden, code)
	require.Equal(t, "FORBIDDEN", g.Code)
	require.Equal(t, "暂不满足评审员资格：需要至少一个领域信誉达到 60，目前最高 59，还差 1", g.Message)
	require.Len(t, g.Details.Gaps, 1)
	require.Equal(t, "reputation", g.Details.Gaps[0].Requirement)
	require.Equal(t, "health", *g.Details.Gaps[0].Domain)
	require.Equal(t, int64(1), *g.Details.Gaps[0].Missing)
	r, a, v0 := h.roles(id)
	require.False(t, r)
	require.False(t, a)

	h.score(id, "finance", 60)
	code, s, _ := h.switchRole(tok, "reviewer", true)
	require.Equal(t, http.StatusOK, code)
	require.True(t, s.IsReviewer)
	require.False(t, s.IsArbitrator)
	_, _, v1 := h.roles(id)
	require.Equal(t, v0+1, v1)
	code, _, _ = h.switchRole(tok, "reviewer", true)
	require.Equal(t, http.StatusOK, code)
	_, _, v2 := h.roles(id)
	require.Equal(t, v1, v2, "already on: no write")
	h.score(id, "finance", 59) // the score fell after the switch (e.g. a recompute, FR-RV-5)
	code, s, _ = h.switchRole(tok, "reviewer", true)
	require.Equal(t, http.StatusOK, code, "already on: 200, not re-checked")
	require.True(t, s.IsReviewer)
	_, _, v3 := h.roles(id)
	require.Equal(t, v1, v3)

	fresh, ftok := h.settingsUser()
	code, _, g = h.switchRole(ftok, "reviewer", true)
	require.Equal(t, http.StatusForbidden, code)
	require.Nil(t, g.Details.Gaps[0].Domain)
	require.Equal(t, int64(0), *g.Details.Gaps[0].Current)
	r, _, _ = h.roles(fresh)
	require.False(t, r)
}

// TestFR_AC_6_ArbitratorSwitch_Integration: every gap is listed at once (reviewer off, 80, 5 reviews); a reviewer with
// 80 and 5 completed reviews may switch on; the count comes from ReviewCounts on the switch's transaction.
func TestFR_AC_6_ArbitratorSwitch_Integration(t *testing.T) {
	reviews := map[string]int64{}
	h := newHarness(t, opts{reviews: fakeReviews{n: reviews}})
	id, tok := h.settingsUser()
	h.score(id, "education", 70)
	reviews[id] = 2

	code, _, g := h.switchRole(tok, "arbitrator", true)
	require.Equal(t, http.StatusForbidden, code)
	require.Equal(t, "暂不满足仲裁员资格：需要先开启评审员；需要至少一个领域信誉达到 80，目前最高 70，还差 10；需要完成 5 次评审，目前 2 次，还差 3 次", g.Message)
	var reqs []string
	for _, x := range g.Details.Gaps {
		reqs = append(reqs, x.Requirement)
	}
	require.Equal(t, []string{"reviewer", "reputation", "reviews"}, reqs)
	require.Nil(t, g.Details.Gaps[2].Domain)

	code, _, _ = h.switchRole(tok, "reviewer", true)
	require.Equal(t, http.StatusOK, code)
	h.score(id, "education", 80)
	code, _, g = h.switchRole(tok, "arbitrator", true)
	require.Equal(t, http.StatusForbidden, code)
	require.Len(t, g.Details.Gaps, 1)
	require.Equal(t, "reviews", g.Details.Gaps[0].Requirement)
	r, a, _ := h.roles(id)
	require.True(t, r)
	require.False(t, a)

	reviews[id] = 5
	code, s, _ := h.switchRole(tok, "arbitrator", true)
	require.Equal(t, http.StatusOK, code)
	require.True(t, s.IsReviewer)
	require.True(t, s.IsArbitrator)
}

// TestFR_AC_6_SwitchOff_Integration: 退出评审员时仲裁员一并关闭; turning the arbitrator off keeps the reviewer; off is
// always allowed (even after the reputation fell) and off twice writes once.
func TestFR_AC_6_SwitchOff_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	id, tok := h.settingsUser()
	_, err := h.pool.Exec(context.Background(), `UPDATE users SET is_reviewer = true, is_arbitrator = true WHERE id = $1`, id)
	require.NoError(t, err)

	code, s, _ := h.switchRole(tok, "arbitrator", false)
	require.Equal(t, http.StatusOK, code)
	require.True(t, s.IsReviewer)
	require.False(t, s.IsArbitrator)

	_, err = h.pool.Exec(context.Background(), `UPDATE users SET is_arbitrator = true WHERE id = $1`, id)
	require.NoError(t, err)
	code, s, _ = h.switchRole(tok, "reviewer", false)
	require.Equal(t, http.StatusOK, code)
	require.False(t, s.IsReviewer)
	require.False(t, s.IsArbitrator, "reviewer off turns arbitrator off")
	_, _, v := h.roles(id)
	code, _, _ = h.switchRole(tok, "reviewer", false)
	require.Equal(t, http.StatusOK, code)
	code, _, _ = h.switchRole(tok, "arbitrator", false)
	require.Equal(t, http.StatusOK, code)
	_, _, v2 := h.roles(id)
	require.Equal(t, v, v2)
}

// TestFR_AC_6_AIAccountRefused_Integration: UTrust AI never reviews or arbitrates: switching on is 403 FORBIDDEN
// whatever its reputation; switching off answers 200 and changes nothing.
func TestFR_AC_6_AIAccountRefused_Integration(t *testing.T) {
	h := newHarness(t, opts{reviews: fakeReviews{n: map[string]int64{}}})
	id := testenv.NewUser(t, h.pool, "ai")
	h.score(id, "health", 99)
	p, err := (&Tokens{Secret: testSecret, Clock: h.clk}).Issue(id, "ai", 0, time.Hour)
	require.NoError(t, err)
	for _, role := range []string{"reviewer", "arbitrator"} {
		code, _, g := h.switchRole(p.Access, role, true)
		require.Equal(t, http.StatusForbidden, code, role)
		require.Equal(t, "FORBIDDEN", g.Code)
		require.Equal(t, "AI 账号不能担任评审员或仲裁员", g.Message)
		code, _, _ = h.switchRole(p.Access, role, false)
		require.Equal(t, http.StatusOK, code, role)
	}
	r, a, _ := h.roles(id)
	require.False(t, r)
	require.False(t, a)
}

// TestFR_AC_6_GuestBannedAndBadBody_Integration: no token 401 LOGIN_REQUIRED; banned 403 ACCOUNT_BANNED (nothing
// written); a body without a boolean enabled is 400.
func TestFR_AC_6_GuestBannedAndBadBody_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	id, tok := h.settingsUser()
	h.score(id, "health", 90)
	for _, role := range []string{"reviewer", "arbitrator"} {
		w := h.do(http.MethodPost, "/api/v1/settings/"+role, "", map[string]bool{"enabled": true})
		require.Equal(t, http.StatusUnauthorized, w.Code)
		require.Contains(t, w.Body.String(), "LOGIN_REQUIRED")
		w = h.do(http.MethodPost, "/api/v1/settings/"+role, tok, `{"enabled":"yes"}`)
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Body.String(), `"field":"enabled"`)
	}
	_, err := h.pool.Exec(context.Background(), `UPDATE users SET status = 'banned' WHERE id = $1`, id)
	require.NoError(t, err)
	code, _, g := h.switchRole(tok, "reviewer", true)
	require.Equal(t, http.StatusForbidden, code)
	require.Equal(t, "ACCOUNT_BANNED", g.Code)
	r, _, _ := h.roles(id)
	require.False(t, r)
}

// TestFR_AC_6_ConcurrentSwitches_PoolOfTwo_Integration: 12 switches of one user at once (arbitrator on and reviewer
// off interleaved) on a pool of 2 connections all finish (parameters are read before the transaction, the review
// count on it, AGENTS.md §8); the row lock serialises them, so every answer and the final row are a legal pair (never
// arbitrator without reviewer).
func TestFR_AC_6_ConcurrentSwitches_PoolOfTwo_Integration(t *testing.T) {
	reviews := map[string]int64{}
	h := newHarness(t, opts{maxConns: 2, reviews: fakeReviews{n: reviews}})
	id, tok := h.settingsUser()
	h.score(id, "technology", 85)
	reviews[id] = 6
	code, _, _ := h.switchRole(tok, "reviewer", true)
	require.Equal(t, http.StatusOK, code)

	type res struct {
		code int
		s    settingsBody
	}
	out := make([]res, 12)
	var wg sync.WaitGroup
	for i := range out {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			role, on := "arbitrator", true
			switch i % 3 {
			case 1:
				role, on = "reviewer", false
			case 2:
				role, on = "reviewer", true
			}
			w := h.do(http.MethodPost, "/api/v1/settings/"+role, tok, map[string]bool{"enabled": on})
			out[i].code = w.Code
			if w.Code == http.StatusOK {
				assert.NoError(t, json.Unmarshal(w.Body.Bytes(), &out[i].s)) // not require: this is not the test goroutine
			}
		}(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("switches did not finish on a pool of 2 connections")
	}
	for i, r := range out {
		// arbitrator on while the reviewer is off (after a concurrent reviewer off) is a legal 403 with the gap
		require.Contains(t, []int{http.StatusOK, http.StatusForbidden}, r.code, i)
		require.False(t, r.s.IsArbitrator && !r.s.IsReviewer, i)
	}
	rv, a, _ := h.roles(id)
	require.False(t, a && !rv)
}
