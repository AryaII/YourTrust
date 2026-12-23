//go:build integration

package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// poolStatus is the auth.AccountStatus of the harness: the same read cmd/api's sqlAccountStatus does.
type poolStatus struct{ pool *pgxpool.Pool }

func (s poolStatus) Status(ctx context.Context, userID string) (string, error) {
	var st string
	err := s.pool.QueryRow(ctx, `SELECT status FROM users WHERE id = $1`, userID).Scan(&st)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", auth.ErrUnknownAccount
	}
	return st, err
}

type settingsBody struct {
	FullURLLookup bool     `json:"full_url_lookup"`
	AutoHint      bool     `json:"auto_hint"`
	SkipDomains   []string `json:"skip_domains"`
	IsReviewer    bool     `json:"is_reviewer"`
	IsArbitrator  bool     `json:"is_arbitrator"`
}

// settingsUser makes a user and an access token for it.
func (h *harness) settingsUser() (string, string) {
	id := testenv.NewUser(h.t, h.pool, "human")
	p, err := (&Tokens{Secret: testSecret, Clock: h.clk}).Issue(id, "human", 0, time.Hour)
	require.NoError(h.t, err)
	return id, p.Access
}

// checkSettingsSchema validates a 200 body against the contract's Settings schema.
func checkSettingsSchema(t *testing.T, w interface{ Bytes() []byte }) {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "..", "api", "openapi.yaml"))
	require.NoError(t, err)
	doc, err := openapi3.NewLoader().LoadFromFile(path)
	require.NoError(t, err)
	var v any
	require.NoError(t, json.Unmarshal(w.Bytes(), &v))
	require.NoError(t, doc.Components.Schemas["Settings"].Value.VisitJSON(v))
}

func (h *harness) settingsRow(userID string) (n int, updated time.Time) {
	require.NoError(h.t, h.pool.QueryRow(context.Background(),
		`SELECT count(*), COALESCE(max(updated_at), 'epoch') FROM user_settings WHERE user_id = $1`, userID).Scan(&n, &updated))
	return n, updated
}

// TestFR_PL_4_SettingsDefaults_Integration: a user who never saved settings reads the table defaults and the roles
// of the users row; reading writes no row.
func TestFR_PL_4_SettingsDefaults_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	id, tok := h.settingsUser()
	_, err := h.pool.Exec(context.Background(), `UPDATE users SET is_reviewer = true WHERE id = $1`, id)
	require.NoError(t, err)

	w := h.do(http.MethodGet, "/api/v1/settings", tok, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	checkSettingsSchema(t, w.Body)
	assert.Equal(t, settingsBody{FullURLLookup: true, AutoHint: true, SkipDomains: []string{}, IsReviewer: true},
		decodeTo[settingsBody](t, w))
	n, _ := h.settingsRow(id)
	assert.Zero(t, n, "getSettings writes nothing")
}

// TestFR_PL_4_SettingsDefaultsMatchTable_Integration keeps defaultFullURLLookup and defaultAutoHint equal to the
// column defaults of user_settings.
func TestFR_PL_4_SettingsDefaultsMatchTable_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	id, tok := h.settingsUser()
	w := h.do(http.MethodPut, "/api/v1/settings", tok, `{}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	n, _ := h.settingsRow(id)
	require.Zero(t, n, "an update with no field writes nothing")
	_, err := h.pool.Exec(context.Background(), `INSERT INTO user_settings (id, user_id) VALUES ($1, $2)`, ids.NewULID(), id)
	require.NoError(t, err)
	var full, hint bool
	var skip []string
	require.NoError(t, h.pool.QueryRow(context.Background(),
		`SELECT full_url_lookup, auto_hint, skip_domains FROM user_settings WHERE user_id = $1`, id).Scan(&full, &hint, &skip))
	assert.Equal(t, defaultFullURLLookup, full)
	assert.Equal(t, defaultAutoHint, hint)
	assert.Empty(t, skip)
	assert.Equal(t, settingsBody{FullURLLookup: full, AutoHint: hint, SkipDomains: []string{}}, decodeTo[settingsBody](t, w))
}

// TestFR_PL_4_SettingsPartialUpdate_Integration (CI-C-007 (3)): only the fields present change; skip_domains is
// replaced as a whole, normalised and de-duplicated; {} changes nothing, not even updated_at.
func TestFR_PL_4_SettingsPartialUpdate_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	id, tok := h.settingsUser()
	put := func(body string) settingsBody {
		t.Helper()
		w := h.do(http.MethodPut, "/api/v1/settings", tok, body)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		checkSettingsSchema(t, w.Body)
		return decodeTo[settingsBody](t, w)
	}
	get := func() settingsBody {
		t.Helper()
		w := h.do(http.MethodGet, "/api/v1/settings", tok, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		return decodeTo[settingsBody](t, w)
	}

	got := put(`{"full_url_lookup": false}`)
	assert.Equal(t, settingsBody{FullURLLookup: false, AutoHint: true, SkipDomains: []string{}}, got)
	assert.Equal(t, got, get())

	got = put(`{"skip_domains": ["WWW.Bank.example", "https://health.example/x", "bank.example", "例子.中国"]}`)
	want := settingsBody{FullURLLookup: false, AutoHint: true,
		SkipDomains: []string{"bank.example", "health.example", "xn--fsqu00a.xn--fiqs8s"}}
	assert.Equal(t, want, got, "full_url_lookup kept; the list normalised and de-duplicated")
	assert.Equal(t, want, get())

	got = put(`{"skip_domains": ["news.example"], "auto_hint": false}`)
	want = settingsBody{FullURLLookup: false, AutoHint: false, SkipDomains: []string{"news.example"}}
	assert.Equal(t, want, got, "the list is replaced as a whole")

	_, before := h.settingsRow(id)
	assert.Equal(t, want, put(`{}`), "an empty update changes nothing")
	n, after := h.settingsRow(id)
	assert.Equal(t, 1, n)
	assert.True(t, before.Equal(after), "updated_at stays on an empty update")

	assert.Equal(t, settingsBody{FullURLLookup: false, AutoHint: false, SkipDomains: []string{}}, put(`{"skip_domains": []}`))
	_, after = h.settingsRow(id)
	assert.True(t, after.After(before), "updated_at follows a real change")
}

// TestFR_PL_4_SettingsInvalidChangesNothing_Integration: an invalid body is 400 VALIDATION_FAILED with the field
// named, and nothing is written, also not the fields of the body that were valid.
func TestFR_PL_4_SettingsInvalidChangesNothing_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	id, tok := h.settingsUser()
	for _, body := range []string{
		`{"full_url_lookup": false, "skip_domains": ["a.example", "not a domain"]}`,
		`{"full_url_lookup": false, "auto_hint": null}`,
		`[]`,
		`not json`,
		`{"full_url_lookup": false, "skip_domains": ["` + strings.Repeat("a", maxSettingsBody) + `"]}`, // over the body limit
	} {
		w := h.do(http.MethodPut, "/api/v1/settings", tok, body)
		require.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", body, w.Body.String())
		assert.Equal(t, "VALIDATION_FAILED", errCode(t, w), body)
	}
	n, _ := h.settingsRow(id)
	assert.Zero(t, n)
	w := h.do(http.MethodPut, "/api/v1/settings", tok, `{"skip_domains": ["a.example", "not a domain"]}`)
	var eb struct {
		Details struct {
			Fields []struct{ Field, Message string } `json:"fields"`
		} `json:"details"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &eb))
	require.Len(t, eb.Details.Fields, 1)
	assert.Equal(t, "skip_domains[1]", eb.Details.Fields[0].Field)
	assert.Equal(t, msgSkipInvalid, eb.Details.Fields[0].Message)
}

// TestFR_PL_4_E14_SettingsAuth_Integration: no token → 401 LOGIN_REQUIRED on both; a banned user may read the
// settings but not change them (403 ACCOUNT_BANNED, the contract lists it for updateSettings only).
func TestFR_PL_4_E14_SettingsAuth_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	for _, m := range []string{http.MethodGet, http.MethodPut} {
		w := h.do(m, "/api/v1/settings", "", `{}`)
		require.Equal(t, http.StatusUnauthorized, w.Code, m)
		assert.Equal(t, "LOGIN_REQUIRED", errCode(t, w), m)
	}
	id, tok := h.settingsUser()
	_, err := h.pool.Exec(context.Background(), `UPDATE users SET status = 'banned', banned_reason = 'settings test' WHERE id = $1`, id)
	require.NoError(t, err)
	w := h.do(http.MethodGet, "/api/v1/settings", tok, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = h.do(http.MethodPut, "/api/v1/settings", tok, `{"full_url_lookup": false}`)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Equal(t, "ACCOUNT_BANNED", errCode(t, w))
	n, _ := h.settingsRow(id)
	assert.Zero(t, n)
}

// TestFR_PL_4_SettingsConcurrentPartialUpdates_Integration: a pool of 2 connections, 12 concurrent first updates of
// one user, each changing a different field: no 500, exactly one row, and no update is lost (AGENTS.md §8).
func TestFR_PL_4_SettingsConcurrentPartialUpdates_Integration(t *testing.T) {
	h := newHarness(t, opts{maxConns: 2})
	id, tok := h.settingsUser()
	bodies := []string{`{"full_url_lookup": false}`, `{"auto_hint": false}`, `{"skip_domains": ["a.example", "A.example"]}`}
	var wg sync.WaitGroup
	codes := make([]int, 12)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = h.do(http.MethodPut, "/api/v1/settings", tok, bodies[i%len(bodies)]).Code
		}(i)
	}
	wg.Wait()
	for i, c := range codes {
		require.Equal(t, http.StatusOK, c, fmt.Sprintf("request %d", i))
	}
	n, _ := h.settingsRow(id)
	assert.Equal(t, 1, n)
	w := h.do(http.MethodGet, "/api/v1/settings", tok, nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, settingsBody{FullURLLookup: false, AutoHint: false, SkipDomains: []string{"a.example"}}, decodeTo[settingsBody](t, w))
}
