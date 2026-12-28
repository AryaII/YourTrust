//go:build integration

package account

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// getRoleEligibility (CI-O-005, FR-AC-6): every condition each switch checks, from the switch's own code.

type eligCondition struct {
	Requirement string  `json:"requirement"`
	Met         bool    `json:"met"`
	Required    *int64  `json:"required"`
	Current     *int64  `json:"current"`
	Domain      *string `json:"domain"`
}

type eligDetail struct {
	Eligible   bool            `json:"eligible"`
	Conditions []eligCondition `json:"conditions"`
}

type eligBody struct {
	Reviewer   eligDetail `json:"reviewer"`
	Arbitrator eligDetail `json:"arbitrator"`
}

// eligibility calls GET /settings/eligibility, checks the 200 body against the contract's RoleEligibility and decodes it.
func (h *harness) eligibility(tok string) eligBody {
	h.t.Helper()
	w := h.do(http.MethodGet, "/api/v1/settings/eligibility", tok, nil)
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	path, err := filepath.Abs(filepath.Join("..", "..", "..", "api", "openapi.yaml"))
	require.NoError(h.t, err)
	doc, err := openapi3.NewLoader().LoadFromFile(path)
	require.NoError(h.t, err)
	var v any
	require.NoError(h.t, json.Unmarshal(w.Body.Bytes(), &v))
	require.NoError(h.t, doc.Components.Schemas["RoleEligibility"].Value.VisitJSON(v), w.Body.String())
	var b eligBody
	require.NoError(h.t, json.Unmarshal(w.Body.Bytes(), &b))
	return b
}

func i64(n int64) *int64   { return &n }
func str(s string) *string { return &s }

// TestFR_AC_6_Eligibility_Conditions_Integration: the reviewer role lists reputation; the arbitrator role lists
// reviewer, reputation and reviews in that order, each with met, required and current (reputation with the best
// domain; no domain without a reputation row). eligible is true only when every condition is met. Read-only: the
// user row's version does not move.
func TestFR_AC_6_Eligibility_Conditions_Integration(t *testing.T) {
	reviews := map[string]int64{}
	h := newHarness(t, opts{reviews: fakeReviews{n: reviews}})
	id, tok := h.settingsUser()

	b := h.eligibility(tok)
	require.Equal(t, eligDetail{Eligible: false, Conditions: []eligCondition{
		{Requirement: "reputation", Met: false, Required: i64(60), Current: i64(0)},
	}}, b.Reviewer, "no reputation row: current 0, no domain")
	require.Equal(t, eligDetail{Eligible: false, Conditions: []eligCondition{
		{Requirement: "reviewer", Met: false},
		{Requirement: "reputation", Met: false, Required: i64(80), Current: i64(0)},
		{Requirement: "reviews", Met: false, Required: i64(5), Current: i64(0)},
	}}, b.Arbitrator)

	h.score(id, "health", 70)
	h.score(id, "finance", 40)
	reviews[id] = 5
	_, _, v0 := h.roles(id)
	b = h.eligibility(tok)
	require.Equal(t, eligDetail{Eligible: true, Conditions: []eligCondition{
		{Requirement: "reputation", Met: true, Required: i64(60), Current: i64(70), Domain: str("health")},
	}}, b.Reviewer, "the best domain counts")
	require.Equal(t, eligDetail{Eligible: false, Conditions: []eligCondition{
		{Requirement: "reviewer", Met: false},
		{Requirement: "reputation", Met: false, Required: i64(80), Current: i64(70), Domain: str("health")},
		{Requirement: "reviews", Met: true, Required: i64(5), Current: i64(5)},
	}}, b.Arbitrator)
	_, _, v1 := h.roles(id)
	require.Equal(t, v0, v1, "read-only")

	code, _, _ := h.switchRole(tok, "reviewer", true)
	require.Equal(t, http.StatusOK, code)
	h.score(id, "health", 80)
	b = h.eligibility(tok)
	require.True(t, b.Arbitrator.Eligible)
	for _, c := range b.Arbitrator.Conditions {
		require.True(t, c.Met, c.Requirement)
	}
}

// TestFR_AC_6_Eligibility_AgreesWithSwitch_Integration: for every state a user can be in (no reputation, below and at
// each threshold, reviewer off and on, too few and enough reviews), eligibility and the switch agree: eligible=true
// exactly when switching on answers 200, and the 403's details.gaps are exactly the conditions with met=false
// (requirement, required, current, domain), in the same order. Eligibility is read before each switch, so it predicts
// the switch.
func TestFR_AC_6_Eligibility_AgreesWithSwitch_Integration(t *testing.T) {
	reviews := map[string]int64{}
	h := newHarness(t, opts{reviews: fakeReviews{n: reviews}})
	type state struct {
		score    int // -1: no reputation row
		reviewer bool
		reviews  int64
	}
	var states []state
	for _, sc := range []int{-1, 59, 60, 79, 80} {
		for _, rv := range []bool{false, true} {
			for _, n := range []int64{4, 5} {
				if rv && sc < 60 {
					continue // a reviewer switch is on only after 60 (the switch would refuse it)
				}
				states = append(states, state{sc, rv, n})
			}
		}
	}
	for _, role := range []string{"reviewer", "arbitrator"} {
		for _, st := range states {
			id, tok := h.settingsUser()
			if st.score >= 0 {
				h.score(id, "culture_sports", st.score)
			}
			reviews[id] = st.reviews
			if st.reviewer {
				code, _, _ := h.switchRole(tok, "reviewer", true)
				require.Equal(t, http.StatusOK, code)
			}
			e := h.eligibility(tok)
			d := e.Reviewer
			if role == "arbitrator" {
				d = e.Arbitrator
			}
			code, _, g := h.switchRole(tok, role, true)
			if role == "reviewer" && st.reviewer {
				continue // already on: 200 without a check (CI-B-024), nothing to compare
			}
			require.Equal(t, d.Eligible, code == http.StatusOK, "%s %+v: eligible=%v, switch %d", role, st, d.Eligible, code)
			var want []eligCondition
			for _, c := range d.Conditions {
				if !c.Met {
					want = append(want, eligCondition{Requirement: c.Requirement, Required: c.Required, Current: c.Current, Domain: c.Domain})
				}
			}
			var got []eligCondition
			for _, x := range g.Details.Gaps {
				got = append(got, eligCondition{Requirement: x.Requirement, Required: x.Required, Current: x.Current, Domain: x.Domain})
			}
			require.Equal(t, want, got, "%s %+v: gaps are the unmet conditions", role, st)
		}
	}
}

// TestFR_AC_6_Eligibility_AIAndGuest_Integration: an AI account is eligible for neither role, whatever its reputation
// (the switch refuses it before any condition); no token is 401.
func TestFR_AC_6_Eligibility_AIAndGuest_Integration(t *testing.T) {
	reviews := map[string]int64{}
	h := newHarness(t, opts{reviews: fakeReviews{n: reviews}})
	id := testenv.NewUser(t, h.pool, "ai")
	h.score(id, "health", 99)
	reviews[id] = 9
	p, err := (&Tokens{Secret: testSecret, Clock: h.clk}).Issue(id, "ai", 0, time.Hour)
	require.NoError(t, err)
	b := h.eligibility(p.Access)
	require.False(t, b.Reviewer.Eligible)
	require.False(t, b.Arbitrator.Eligible)
	require.True(t, b.Reviewer.Conditions[0].Met, "the conditions are still shown")

	w := h.do(http.MethodGet, "/api/v1/settings/eligibility", "", nil)
	require.Equal(t, http.StatusUnauthorized, w.Code)

	// a banned user may read the breakdown, but is eligible for nothing: the switch would answer 403 ACCOUNT_BANNED
	banned, btok := h.settingsUser()
	h.score(banned, "health", 99)
	_, err = h.pool.Exec(context.Background(), `UPDATE users SET status = 'banned' WHERE id = $1`, banned)
	require.NoError(t, err)
	b = h.eligibility(btok)
	require.False(t, b.Reviewer.Eligible)
	require.True(t, b.Reviewer.Conditions[0].Met)
}

// TestFR_AC_6_Eligibility_PoolOfTwo_Integration: 12 concurrent reads on a pool of 2 connections all answer 200 within
// the deadline: the thresholds are read before the read-only transaction, and the review count runs on it (AGENTS.md
// §8, never a second pool connection while a transaction is open).
func TestFR_AC_6_Eligibility_PoolOfTwo_Integration(t *testing.T) {
	h := newHarness(t, opts{maxConns: 2, reviews: fakeReviews{n: map[string]int64{}}})
	toks := make([]string, 12)
	for i := range toks {
		id, tok := h.settingsUser()
		h.score(id, "health", 65)
		toks[i] = tok
	}
	codes := make([]int, len(toks))
	var wg sync.WaitGroup
	for i := range toks {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = h.do(http.MethodGet, "/api/v1/settings/eligibility", toks[i], nil).Code
		}(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("getRoleEligibility did not finish within 30 s: pool exhausted")
	}
	for _, c := range codes {
		require.Equal(t, http.StatusOK, c)
	}
}
