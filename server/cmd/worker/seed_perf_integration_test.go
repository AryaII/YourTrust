//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

const perfTestSecret = "perf-seed-test-secret-0123456789abcdef" // gitleaks:allow

// fakePerfAPI answers createClaim and castVote like the server (201 with a new id, 200) and records every call;
// a repeated Idempotency-Key of the same user gets the first answer, as the server replays it.
type fakePerfAPI struct {
	mu      sync.Mutex
	verify  *auth.JWT
	claims  map[string]string // user|key -> claim id
	creates []perfCall
	votes   []perfCall
	limit   int // answer this many requests with 429 first (Retry-After: 1)
}

type perfCall struct {
	UserID, Key, Path string
	Body              map[string]any
}

func (f *fakePerfAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p, err := f.verify.Verify(r.Context(), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Method != http.MethodPost {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.limit > 0 {
		f.limit--
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	call := perfCall{UserID: p.UserID, Key: r.Header.Get("Idempotency-Key"), Path: r.URL.Path, Body: body}
	switch {
	case r.URL.Path == "/api/v1/claims":
		f.creates = append(f.creates, call)
		id, ok := f.claims[p.UserID+"|"+call.Key]
		if !ok {
			id = ids.NewULID()
			f.claims[p.UserID+"|"+call.Key] = id
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"claim": map[string]any{"id": id}}) // ClaimDetail
	case strings.HasSuffix(r.URL.Path, "/votes"):
		f.votes = append(f.votes, call)
		_ = json.NewEncoder(w).Encode(map[string]any{"like": true, "credibility": nil})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// TestNfrPerf_SeedPerf_Integration: the seed creates its users without a password, signs tokens the API accepts
// for exactly those users, creates each claim as its author with a deterministic key and the bound source URL,
// casts the likes as non-authors only, waits out a 429, and a second run reuses the users and skips a claim that
// already exists while replaying the rest. -tokens-only re-signs tokens for the same users and refuses a seed file
// whose users are gone.
func TestNfrPerf_SeedPerf_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	id := ids.NewULID()
	tag := "T" + strings.ToLower(id[len(id)-4:])
	cfg := perfSeedConfig{Users: 6, Authors: 2, Claims: 5, LikesPerClaim: 2, Host: "perf.yourtrust.test", SearchTerms: []string{"自来水", "地铁"}}

	api := &fakePerfAPI{verify: &auth.JWT{Secret: []byte(perfTestSecret), Now: time.Now}, claims: map[string]string{}, limit: 1}
	srv := httptest.NewServer(api)
	defer srv.Close()
	s := &perfSeeder{Pool: pool, Tokens: &account.Tokens{Secret: []byte(perfTestSecret), Clock: clock.Real{}}, API: srv.URL, HTTP: srv.Client()}

	first, err := s.Seed(ctx, cfg, tag)
	require.NoError(t, err)
	require.Len(t, first.Users, cfg.Users)
	require.Len(t, first.Claims, cfg.Claims)
	assert.Equal(t, perfDomainHash(cfg.Host), first.DomainHash)
	assert.WithinDuration(t, first.IssuedAt.Add(account.MaxAccessTTL), first.ExpiresAt, time.Second)

	userIDs := make([]string, len(first.Users))
	for i, u := range first.Users {
		userIDs[i] = u.ID
		p, err := api.verify.Verify(ctx, u.Token)
		require.NoError(t, err, "token of user %d is accepted", i)
		assert.Equal(t, auth.Principal{UserID: u.ID, Kind: "human"}, p)
	}
	var withPassword, normal int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE password_hash IS NOT NULL), count(*) FILTER (WHERE status = 'normal' AND kind = 'human')
		FROM users WHERE id = ANY($1::bpchar[])`, userIDs).Scan(&withPassword, &normal))
	assert.Equal(t, 0, withPassword, "nobody can log in as a perf user")
	assert.Equal(t, cfg.Users, normal)

	authorOf := map[string]int{}
	for i, u := range first.Users {
		authorOf[u.ID] = i
	}
	require.Len(t, api.creates, cfg.Claims, "one createClaim per claim (the 429 was retried)")
	keyOf := map[string]int{}
	for n := range cfg.Claims {
		title, _, _, _, _ := perfClaimSpec(cfg, n)
		keyOf[perfClaimKey(title)] = n
	}
	require.Len(t, keyOf, cfg.Claims, "one key per claim")
	for _, call := range api.creates {
		n, ok := keyOf[call.Key]
		require.True(t, ok, "createClaim key %s is the content key of a claim", call.Key)
		assert.Regexp(t, `^[A-Za-z0-9_-]{8,64}$`, call.Key, "Idempotency-Key pattern")
		title, _, url, domain, author := perfClaimSpec(cfg, n)
		assert.Equal(t, author, authorOf[call.UserID], "claim %d is created by its author", n)
		assert.Equal(t, map[string]any{"title": title, "domain": domain, "source_url": url, "via": "web"}, call.Body)
		assert.Equal(t, first.Claims[n].ID, api.claims[call.UserID+"|"+call.Key])
		assert.Equal(t, url, first.Claims[n].URL)
	}
	require.Len(t, api.votes, cfg.Claims*cfg.LikesPerClaim)
	for _, call := range api.votes {
		assert.GreaterOrEqual(t, authorOf[call.UserID], cfg.Authors, "a like is never cast by an author")
		assert.Equal(t, map[string]any{"kind": "like", "value": "like"}, call.Body)
		assert.Regexp(t, `^perf-like-[0-9A-Z]{26}-\d$`, call.Key)
		assert.Contains(t, call.Key, strings.Split(call.Path, "/")[4], "the like key names its claim")
	}

	// claim 0 exists in the database (as a real server would have written it): the second run does not create it
	existing := ids.NewULID()
	title0, _, _, domain0, _ := perfClaimSpec(cfg, 0)
	_, err = pool.Exec(ctx, `INSERT INTO claims (id, title, domain, creator_id, status, created_at, updated_at, last_activity_at)
		VALUES ($1, $2, $3::text, $4, 'normal', now(), now(), now())`, existing, title0, domain0, first.Users[0].ID)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM claims WHERE id = $1`, existing) })

	api.creates, api.votes = nil, nil
	second, err := s.Seed(ctx, cfg, tag)
	require.NoError(t, err)
	for i := range second.Users {
		assert.Equal(t, first.Users[i].ID, second.Users[i].ID, "users are reused")
	}
	assert.Equal(t, existing, second.Claims[0].ID, "an existing claim is taken from the database")
	assert.Len(t, api.creates, cfg.Claims-1, "only the claims not in the database are sent (replays)")
	for n := 1; n < cfg.Claims; n++ {
		assert.Equal(t, first.Claims[n].ID, second.Claims[n].ID, "a replayed key returns the first claim")
	}
	assert.Len(t, api.votes, cfg.Claims*cfg.LikesPerClaim, "likes are replayed for every claim")

	// a folded seed claim would fail every load request on it: the seed stops and says so
	_, err = pool.Exec(ctx, `UPDATE claims SET status = 'folded' WHERE id = $1`, existing)
	require.NoError(t, err)
	_, err = s.Seed(ctx, cfg, tag)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is folded")
	_, err = pool.Exec(ctx, `UPDATE claims SET status = 'normal' WHERE id = $1`, existing)
	require.NoError(t, err)

	// -tokens-only
	path := filepath.Join(t.TempDir(), "seed.json")
	require.NoError(t, writePerfSeedFile(path, second))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "the seed file holds tokens")
	time.Sleep(1100 * time.Millisecond) // a new second: a new iat and exp
	require.NoError(t, resignPerfTokens(ctx, pool, s.Tokens, path))
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var third perfSeedFile
	require.NoError(t, json.Unmarshal(raw, &third))
	assert.True(t, third.ExpiresAt.After(second.ExpiresAt))
	assert.Equal(t, second.Claims, third.Claims)
	for i := range third.Users {
		assert.Equal(t, second.Users[i].ID, third.Users[i].ID)
		assert.NotEqual(t, second.Users[i].Token, third.Users[i].Token)
	}
	third.Users[0].ID = ids.NewULID() // a user that does not exist
	require.NoError(t, writePerfSeedFile(path, third))
	err = resignPerfTokens(ctx, pool, s.Tokens, path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "make perf-seed")
}
