//go:build integration

package account

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

type fixedAuthors struct{ claims, evidences int64 }

func (f fixedAuthors) AuthorCounts(context.Context, string) (int64, int64, error) {
	return f.claims, f.evidences, nil
}

func checkProfileSchema(t *testing.T, body []byte) {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "..", "api", "openapi.yaml"))
	require.NoError(t, err)
	doc, err := openapi3.NewLoader().LoadFromFile(path)
	require.NoError(t, err)
	var v any
	require.NoError(t, json.Unmarshal(body, &v))
	require.NoError(t, doc.Components.Schemas["PublicProfile"].Value.VisitJSON(v))
}

type profileBody struct {
	ID         string `json:"id"`
	Nickname   string `json:"nickname"`
	Reputation []struct {
		Domain string `json:"domain"`
		Score  int    `json:"score"`
	} `json:"reputation"`
	ClaimsCount    int      `json:"claims_count"`
	EvidencesCount int      `json:"evidences_count"`
	Certifications []string `json:"certifications"`
	Details        []struct {
		Type   string  `json:"type"`
		Domain *string `json:"domain"`
	} `json:"certification_details"`
}

// TestFR_AC_7_PublicProfile_Integration: a guest reads nickname, the score in all 9 domains, the two counts and the
// distinct approved certification types (a pending one is not shown); no contact data, roles or status in the body.
func TestFR_AC_7_PublicProfile_Integration(t *testing.T) {
	h := newHarness(t, opts{authors: fixedAuthors{claims: 3, evidences: 7}})
	ctx := context.Background()
	id := testenv.NewUser(t, h.pool, "human")
	h.score(id, "health", 72)
	// No user has two live rows of one (type, domain) (CI-B-030 (5): the owner adds a unique index as a backstop):
	// the second health row is a rejected one, which the profile leaves out like the pending one.
	for _, c := range [][3]string{{"real_name", "", "approved"}, {"domain", "health", "approved"}, {"domain", "finance", "approved"}, {"domain", "health", "rejected"}, {"media", "", "pending"}} {
		var d any
		if c[1] != "" {
			d = c[1]
		}
		_, err := h.pool.Exec(ctx, `INSERT INTO certifications (id, user_id, type, domain, status) VALUES ($1, $2, $3, $4, $5)`,
			ids.NewULID(), id, c[0], d, c[2])
		require.NoError(t, err)
	}

	w := h.do(http.MethodGet, "/api/v1/users/"+id, "", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	checkProfileSchema(t, w.Body.Bytes())
	for _, secret := range []string{"email", "phone", "is_reviewer", "status", "password"} {
		require.NotContains(t, w.Body.String(), secret)
	}
	var p profileBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	require.Equal(t, id, p.ID)
	require.Len(t, p.Reputation, 9)
	for _, r := range p.Reputation {
		if r.Domain == "health" {
			require.Equal(t, 72, r.Score)
		} else {
			require.Zero(t, r.Score, r.Domain)
		}
	}
	require.Equal(t, 3, p.ClaimsCount)
	require.Equal(t, 7, p.EvidencesCount)
	require.Equal(t, []string{"real_name", "domain"}, p.Certifications)
	require.Len(t, p.Details, 3, "certification_details: each approved (type, domain), the rejected and the pending one left out")
	require.Equal(t, "real_name", p.Details[0].Type)
	require.Nil(t, p.Details[0].Domain)
	require.Equal(t, "domain", p.Details[1].Type)
	require.Equal(t, "health", *p.Details[1].Domain)
	require.Equal(t, "finance", *p.Details[2].Domain)

	_, tok := h.settingsUser()
	w = h.do(http.MethodGet, "/api/v1/users/"+id, tok, nil)
	require.Equal(t, http.StatusOK, w.Code, "a logged-in reader")
}

// TestFR_AC_7_ProfileNotFoundAndTokens_Integration: unknown or malformed id 404; a sent token that is bad is 401
// (CI-044); a banned account's profile is still shown, with nothing about the ban; no certification is [] not null.
func TestFR_AC_7_ProfileNotFoundAndTokens_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	for _, id := range []string{ids.NewULID(), "nope"} {
		w := h.do(http.MethodGet, "/api/v1/users/"+id, "", nil)
		require.Equal(t, http.StatusNotFound, w.Code, id)
		require.Contains(t, w.Body.String(), "NOT_FOUND")
	}
	id := testenv.NewUser(t, h.pool, "human")
	w := h.do(http.MethodGet, "/api/v1/users/"+id, "not-a-token", nil)
	require.Equal(t, http.StatusUnauthorized, w.Code)

	_, err := h.pool.Exec(context.Background(), `UPDATE users SET status = 'banned', banned_reason = '测试' WHERE id = $1`, id)
	require.NoError(t, err)
	w = h.do(http.MethodGet, "/api/v1/users/"+id, "", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), "banned")
	require.Contains(t, w.Body.String(), `"certifications":[]`)
	require.Contains(t, w.Body.String(), `"certification_details":[]`)
	checkProfileSchema(t, w.Body.Bytes())
}

type fixedPending struct {
	p   Pending
	err error
}

func (f fixedPending) PendingArbitrations(context.Context, string) (Pending, error) {
	return f.p, f.err
}

// TestFR_AC_7_PendingArbitrations_Integration: UserMe.pending_as_arbitrator, pending_as_party and their sum
// pending_arbitrations come from module arbitration's counts (through cmd/api, CI-C-017 (5)): present on getMe and on
// the user of a token pair when wired, zeros included; all three absent (read as 0) when module arbitration is not
// wired, and all three absent when its read fails, which never fails getMe or register (the red dots only).
func TestFR_AC_7_PendingArbitrations_Integration(t *testing.T) {
	fields := []string{"pending_arbitrations", "pending_as_arbitrator", "pending_as_party"}
	cases := []struct {
		name    string
		pending PendingArbitrations
		want    []string // nil = the three are absent
	}{
		{"wired", fixedPending{p: Pending{AsArbitrator: 2, AsParty: 1}},
			[]string{`"pending_arbitrations":3`, `"pending_as_arbitrator":2`, `"pending_as_party":1`}},
		{"wired, nothing pending", fixedPending{},
			[]string{`"pending_arbitrations":0`, `"pending_as_arbitrator":0`, `"pending_as_party":0`}},
		{"not wired", nil, nil},
		{"read failed", fixedPending{err: errors.New("arbitration down")}, nil},
	}
	check := func(t *testing.T, body string, want []string) {
		t.Helper()
		if want == nil {
			for _, f := range fields {
				require.NotContains(t, body, f)
			}
			return
		}
		for _, w := range want {
			require.Contains(t, body, w)
		}
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, opts{pending: c.pending})
			_, tok := h.settingsUser()
			w := h.do(http.MethodGet, "/api/v1/me", tok, nil)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			check(t, w.Body.String(), c.want)

			email, phone, nick := uniq()
			w = h.register(email, phone, nick, "secret123")
			require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
			check(t, w.Body.String(), c.want) // the user of a token pair carries them too
		})
	}
}

type fixedRatings struct {
	s   oapi.ServiceRatingSummary
	err error
}

func (f fixedRatings) ServiceRating(context.Context, string) (oapi.ServiceRatingSummary, error) {
	return f.s, f.err
}

// TestFR_BT_8_ProfileServiceRating_Integration: PublicProfile.service_rating (CI-O-008) comes from module bounty's
// ServiceRatingOf through cmd/api: present when wired (count 0 has no average), absent when not wired, and absent
// when the read fails, which is logged and never fails the profile.
func TestFR_BT_8_ProfileServiceRating_Integration(t *testing.T) {
	avg := float32(4.5)
	cases := []struct {
		name    string
		ratings ServiceRatings
		want    string // a fragment of the body; "" = the field is absent
	}{
		{"wired", fixedRatings{s: oapi.ServiceRatingSummary{Count: 2, Average: &avg}}, `"service_rating":{"average":4.5,"count":2}`},
		{"no ratings", fixedRatings{s: oapi.ServiceRatingSummary{}}, `"service_rating":{"count":0}`},
		{"not wired", nil, ""},
		{"read fails", fixedRatings{err: errors.New("boom")}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, opts{ratings: c.ratings})
			id := testenv.NewUser(t, h.pool, "human")
			w := h.do(http.MethodGet, "/api/v1/users/"+id, "", nil)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			checkProfileSchema(t, w.Body.Bytes())
			if c.want == "" {
				require.NotContains(t, w.Body.String(), "service_rating")
			} else {
				require.Contains(t, w.Body.String(), c.want)
			}
			if c.name == "read fails" {
				require.Contains(t, h.logs.String(), "service rating unavailable")
			}
		})
	}
}
