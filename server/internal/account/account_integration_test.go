//go:build integration

package account

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// syncBuf is a log sink that many request goroutines may write to.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type harness struct {
	t        *testing.T
	pool     *pgxpool.Pool
	rdb      *goredis.Client
	ns       ns.NS
	clk      *clock.Fake
	verifier *auth.JWT
	logs     *syncBuf
	e        *gin.Engine
}

type opts struct {
	maxConns    int32               // 0: sharedServerConns
	brokenRedis bool                // a client that cannot connect: Redis outage
	reviews     ReviewCounts        // switchArbitrator's completed reviews; nil: NoReviewCounts
	authors     AuthorCounts        // getUserProfile's counts; nil: NoAuthorCounts
	pending     PendingArbitrations // UserMe.pending_arbitrations; nil: absent
	ratings     ServiceRatings      // PublicProfile.service_rating; nil: absent
	certMats    CertMaterials       // createCertification's materials; nil: fakeCertMaterials (claim's prefix rule)
}

// sharedServerConns caps the harness pool: the dev PostgreSQL is shared by every namespace and agent (97 slots) and
// testenv.PG allows 40 per pool. No account test has failed from this; the cap is a precaution taken with the fix of
// the E33 flake in internal/vote (same constant, 2026-12-22).
const sharedServerConns = 10

func newHarness(t *testing.T, o opts) *harness {
	t.Helper()
	_ = testenv.PG(t) // only for the skip without YT_TEST_PG_DSN and the one-time migration; its pool is not used
	if o.maxConns == 0 {
		o.maxConns = sharedServerConns
	}
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = o.maxConns
	cfg.ConnConfig.Tracer = db.Tracer{} // as db.Open: testenv.Statements counts on this pool
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("YT_TEST_REDIS_ADDR not set: refresh and logout need Redis")
	}
	if o.brokenRedis {
		rdb = goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", DialTimeout: 50 * time.Millisecond, MaxRetries: -1})
		t.Cleanup(func() { _ = rdb.Close() })
	}
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
	logs := &syncBuf{}
	log := logging.NewTo(logs, "api-server", "debug")
	v := &auth.JWT{Secret: testSecret, Redis: rdb, NS: n, Now: clk.Now, Log: log}
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{Module(Deps{
		Pool: pool, Redis: rdb, NS: n, Clock: clk, Verifier: v, Gates: auth.Gates{User: v, Accounts: poolStatus{pool}}, Log: log,
		JWTSecret:     testSecret,
		Hasher:        NewHasher(TestHashParams, 4),
		Reviews:       o.reviews,
		Authors:       o.authors,
		Pending:       o.pending,
		Ratings:       o.ratings,
		CertDetailKey: testCertKey, CertMaterials: certMatsOr(o.certMats),
	})})
	return &harness{t: t, pool: pool, rdb: rdb, ns: n, clk: clk, verifier: v, logs: logs, e: e}
}

func (h *harness) do(method, path, bearer string, body any) *httptest.ResponseRecorder {
	return h.doFrom(method, path, bearer, body, "")
}

// doFrom is do from the client address remote ("host:port"); "" keeps httptest's 192.0.2.1:1234.
func (h *harness) doFrom(method, path, bearer string, body any, remote string) *httptest.ResponseRecorder {
	var rd *bytes.Reader
	switch b := body.(type) {
	case nil:
		rd = bytes.NewReader(nil)
	case string:
		rd = bytes.NewReader([]byte(b))
	default:
		raw, err := json.Marshal(b)
		if err != nil { // t.Errorf, not require: concurrent tests call doFrom from their goroutines
			h.t.Errorf("marshal body: %v", err)
		}
		rd = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(method, path, rd)
	r.Header.Set("Content-Type", "application/json")
	if remote != "" {
		r.RemoteAddr = remote
	}
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, r)
	return w
}

type tokenPair struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	User         struct {
		ID          string  `json:"id"`
		Nickname    string  `json:"nickname"`
		EmailMasked *string `json:"email_masked"`
		PhoneMasked *string `json:"phone_masked"`
		Kind        string  `json:"kind"`
		Reputation  []struct {
			Domain string `json:"domain"`
			Score  int    `json:"score"`
		} `json:"reputation"`
	} `json:"user"`
}

func decodeTo[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v), w.Body.String())
	return v
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	return decodeTo[map[string]any](t, w)["code"].(string)
}

// uniq returns a fresh email, phone and nickname for one test user.
func uniq() (email, phone, nick string) {
	id := ids.NewULID()
	sum := sha256.Sum256([]byte(id))
	n := binary.BigEndian.Uint64(sum[:8])
	return "u" + strings.ToLower(id[len(id)-12:]) + "@test.local", fmt.Sprintf("13%09d", n%1_000_000_000), "n_" + id[len(id)-14:]
}

func (h *harness) register(email, phone, nick, password string) *httptest.ResponseRecorder {
	b := map[string]any{"nickname": nick, "password": password, "channel": "web"}
	if email != "" {
		b["email"] = email
	}
	if phone != "" {
		b["phone"] = phone
	}
	return h.do(http.MethodPost, "/api/v1/auth/register", "", b)
}

func (h *harness) login(account, password string) *httptest.ResponseRecorder {
	return h.do(http.MethodPost, "/api/v1/auth/login", "", map[string]any{"account": account, "password": password})
}

// loginFrom is login from client address ip.
func (h *harness) loginFrom(ip, account, password string) *httptest.ResponseRecorder {
	return h.doFrom(http.MethodPost, "/api/v1/auth/login", "", map[string]any{"account": account, "password": password}, ip+":4000")
}

func (h *harness) countUsers(where string, arg any) int {
	var n int
	require.NoError(h.t, h.pool.QueryRow(context.Background(), "SELECT count(*) FROM users WHERE "+where, arg).Scan(&n))
	return n
}

func TestFR_AC_1_RegisterLoginMe_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	email, phone, nick := uniq()

	w := h.register("  "+email[:1]+email[1:], phone, nick, "secret123")
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	tp := decodeTo[tokenPair](t, w)
	assert.Equal(t, 900, tp.ExpiresIn)
	assert.Equal(t, nick, tp.User.Nickname)
	assert.Equal(t, "human", tp.User.Kind)
	require.Len(t, tp.User.Reputation, 9, "initial reputation 0 in every domain")
	for _, r := range tp.User.Reputation {
		assert.Zero(t, r.Score)
	}
	assert.Equal(t, phone[:3]+"****"+phone[7:], *tp.User.PhoneMasked)

	p, err := h.verifier.Verify(context.Background(), tp.AccessToken)
	require.NoError(t, err, "an access token from the issuer passes auth.JWT")
	assert.Equal(t, tp.User.ID, p.UserID)
	_, err = h.verifier.Verify(context.Background(), tp.RefreshToken)
	assert.Error(t, err, "a refresh token does not")

	var hash string
	require.NoError(t, h.pool.QueryRow(context.Background(), "SELECT password_hash FROM users WHERE id = $1", p.UserID).Scan(&hash))
	assert.Regexp(t, `^\$argon2id\$v=19\$`, hash, "argon2id, never plain text")

	w = h.login(email, "secret123")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = h.login(" "+phone+" ", "secret123")
	require.Equal(t, http.StatusOK, w.Code, "login by phone")
	tp2 := decodeTo[tokenPair](t, w)

	w = h.do(http.MethodGet, "/api/v1/me", tp2.AccessToken, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	me := decodeTo[map[string]any](t, w)
	assert.Equal(t, p.UserID, me["id"])
	assert.Equal(t, email[:1]+"***@test.local", me["email_masked"])
	assert.Equal(t, false, me["is_reviewer"])
	assert.NotContains(t, w.Body.String(), "password")
	assert.NotContains(t, w.Body.String(), email, "contact data is masked")

	w = h.login(email, "wrong1234")
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, "INVALID_CREDENTIALS", errCode(t, w))
	w = h.login("nobody-"+email, "secret123")
	assert.Equal(t, "INVALID_CREDENTIALS", errCode(t, w), "unknown account looks the same as a wrong password")

	w = h.do(http.MethodGet, "/api/v1/me", "", nil)
	assert.Equal(t, "LOGIN_REQUIRED", errCode(t, w))
	w = h.do(http.MethodGet, "/api/v1/me", tp2.RefreshToken, nil)
	assert.Equal(t, "UNAUTHENTICATED", errCode(t, w), "refresh token cannot call the API")
}

// Login with an upper-case email finds the account (emails are stored lower-case).
func TestFR_AC_1_LoginEmailCaseInsensitive_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	email, _, nick := uniq()
	require.Equal(t, http.StatusCreated, h.register(email, "", nick, "secret123").Code)
	w := h.login("U"+email[1:], "secret123")
	if email[0] != 'u' {
		t.Fatalf("test assumes emails start with u")
	}
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

func TestFR_AC_1_E37_EmailOrPhoneTaken_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	email, phone, nick := uniq()
	require.Equal(t, http.StatusCreated, h.register(email, phone, nick, "secret123").Code)

	_, _, nick2 := uniq()
	w := h.register("U"+email[1:], "", nick2, "secret123") // same email, other case
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, "EMAIL_TAKEN", errCode(t, w))
	assert.Equal(t, "该邮箱已注册", decodeTo[map[string]any](t, w)["message"])

	w = h.register("", phone, nick2, "secret123")
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, "PHONE_TAKEN", errCode(t, w))
	assert.Equal(t, "该手机号已注册", decodeTo[map[string]any](t, w)["message"])
	assert.Zero(t, h.countUsers("lower(nickname) = lower($1)", nick2), "no account created")
}

func TestFR_AC_1_E38_NicknameTaken_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	email, _, nick := uniq()
	require.Equal(t, http.StatusCreated, h.register(email, "", nick, "secret123").Code)
	email2, _, _ := uniq()
	w := h.register(email2, "", "N"+nick[1:], "secret123") // case-insensitive
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, "NICKNAME_TAKEN", errCode(t, w))
	assert.Zero(t, h.countUsers("email = $1", email2))
}

func TestFR_AC_1_E39_RegisterInvalid_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	email, _, nick := uniq()
	w := h.register(email, "", nick, "onlyletters")
	require.Equal(t, http.StatusBadRequest, w.Code)
	body := decodeTo[map[string]any](t, w)
	assert.Equal(t, "VALIDATION_FAILED", body["code"])
	f := body["details"].(map[string]any)["fields"].([]any)
	assert.Equal(t, "password", f[0].(map[string]any)["field"])
	assert.Zero(t, h.countUsers("email = $1", email), "nothing submitted")

	for _, b := range []string{`[]`, `{"nickname": 5}`, `not json`} {
		w = h.do(http.MethodPost, "/api/v1/auth/register", "", b)
		assert.Equal(t, http.StatusBadRequest, w.Code, b)
		assert.Equal(t, "VALIDATION_FAILED", errCode(t, w))
	}
}

// 12 racing registrations of one email: the unique index lets exactly one through.
func TestFR_AC_1_E37_ConcurrentRegisterOneWinner_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	email, _, _ := uniq()
	codes := map[int]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, nick := uniq()
			w := h.register(email, "", nick, "secret123")
			mu.Lock()
			codes[w.Code]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	assert.Equal(t, map[int]int{http.StatusCreated: 1, http.StatusConflict: 11}, codes)
	assert.Equal(t, 1, h.countUsers("email = $1", email))
}

func TestFR_AC_1_E40_LoginLock_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	email, _, nick := uniq()
	w := h.register(email, "", nick, "secret123")
	require.Equal(t, http.StatusCreated, w.Code)
	pair, _ := (&LoginGuard{Key: guardKey(testSecret)}).hashes("user:"+decodeTo[tokenPair](t, w).User.ID, "192.0.2.1") // httptest's address
	lockKey := h.ns.RedisKey("rl", "login_pair_lock", pair)

	for i := 1; i <= 4; i++ {
		w := h.login(email, "wrong1234")
		require.Equal(t, http.StatusUnauthorized, w.Code, "failure %d", i)
	}
	w = h.login(email, "wrong1234")
	require.Equal(t, http.StatusTooManyRequests, w.Code, "5th failure locks")
	assert.Equal(t, "LOGIN_LOCKED", errCode(t, w))
	assert.Equal(t, "900", w.Header().Get("Retry-After"))

	w = h.login(email, "secret123")
	assert.Equal(t, http.StatusTooManyRequests, w.Code, "locked even with the right password")
	ra, _ := strconv.Atoi(w.Header().Get("Retry-After"))
	assert.InDelta(t, 900, ra, 5)

	pttl, err := h.rdb.PTTL(context.Background(), lockKey).Result()
	require.NoError(t, err)
	assert.InDelta(t, (15 * time.Minute).Seconds(), pttl.Seconds(), 5, "lock lives 15 minutes in Redis")

	// the lock ends by itself; simulate it by removing the key (Redis time cannot be advanced)
	require.NoError(t, h.rdb.Del(context.Background(), lockKey).Err())
	assert.Equal(t, http.StatusOK, h.login(email, "secret123").Code)
}

// E40 counts per account: failures by email and by phone add up, and the lock covers both.
func TestFR_AC_1_E40_EmailAndPhoneShareOneCounter_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	email, phone, nick := uniq()
	require.Equal(t, http.StatusCreated, h.register(email, phone, nick, "secret123").Code)
	for i := 0; i < 3; i++ {
		require.Equal(t, http.StatusUnauthorized, h.login(email, "wrong1234").Code)
	}
	require.Equal(t, http.StatusUnauthorized, h.login(phone, "wrong1234").Code)
	assert.Equal(t, http.StatusTooManyRequests, h.login(phone, "wrong1234").Code, "5th failure on the account, by any identifier")
	assert.Equal(t, http.StatusTooManyRequests, h.login(email, "secret123").Code, "locked by email too")
	assert.Equal(t, http.StatusTooManyRequests, h.login(phone, "secret123").Code, "and by phone")
}

// E40 under concurrency: 50 parallel wrong passwords → 4 × 401 and 46 × 429; only 5 reach the password check.
func TestFR_AC_1_E40_ConcurrentWrongPasswords_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	email, _, nick := uniq()
	require.Equal(t, http.StatusCreated, h.register(email, "", nick, "secret123").Code)
	codes := map[int]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := h.login(email, "wrong1234")
			mu.Lock()
			codes[w.Code]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	assert.Equal(t, map[int]int{http.StatusUnauthorized: 4, http.StatusTooManyRequests: 46}, codes)
}

// E40 with Redis down: the in-process counter still locks the account.
func TestFR_AC_1_E40_LoginLockRedisDown_Integration(t *testing.T) {
	h := newHarness(t, opts{brokenRedis: true})
	email, _, nick := uniq()
	require.Equal(t, http.StatusCreated, h.register(email, "", nick, "secret123").Code, "register does not need Redis")
	for i := 1; i <= 4; i++ {
		require.Equal(t, http.StatusUnauthorized, h.login(email, "wrong1234").Code)
	}
	assert.Equal(t, http.StatusTooManyRequests, h.login(email, "wrong1234").Code)
	assert.Equal(t, http.StatusTooManyRequests, h.login(email, "secret123").Code)
	h.clk.Advance(15 * time.Minute)
	assert.Equal(t, http.StatusOK, h.login(email, "secret123").Code, "unlocked after 15 minutes")
	assert.Contains(t, h.logs.String(), "using in-process counter")
}

// TestNfrSec_TwoLevelLoginLock_Integration: CI-B-011 (2) through the API with Redis. (1) An attacker at another
// address cannot lock the owner out with 5 wrong passwords. (2) 20 failures from many addresses lock the whole
// account, also for an address that never failed and with the right password. (3) A correct login from an unlocked
// address clears only its own pair counter. The answers for an unknown account are the same at every step.
func TestNfrSec_TwoLevelLoginLock_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	email, _, nick := uniq()
	require.Equal(t, http.StatusCreated, h.register(email, "", nick, "secret123").Code)
	ghost, _, _ := uniq() // never registered

	// (1)
	for i := 1; i <= 4; i++ {
		require.Equal(t, http.StatusUnauthorized, h.loginFrom("203.0.113.66", email, "wrong1234").Code, "failure %d", i)
		require.Equal(t, http.StatusUnauthorized, h.loginFrom("203.0.113.66", ghost, "wrong1234").Code, "unknown %d", i)
	}
	for _, acct := range []string{email, ghost} {
		w := h.loginFrom("203.0.113.66", acct, "wrong1234")
		require.Equal(t, http.StatusTooManyRequests, w.Code)
		assert.Equal(t, "LOGIN_LOCKED", errCode(t, w))
		assert.Equal(t, "900", w.Header().Get("Retry-After"))
	}
	assert.Equal(t, http.StatusTooManyRequests, h.loginFrom("203.0.113.66", email, "secret123").Code, "the attacker's pair stays locked")
	assert.Equal(t, http.StatusOK, h.loginFrom("198.51.100.7", email, "secret123").Code, "the owner still logs in from home")

	// (3) 4 failures at home and 4 at work, then a correct login at home: the home pair starts again from 0,
	// the work pair keeps its 4, and the 8 failures still count for the account.
	for i := 0; i < 4; i++ {
		require.Equal(t, http.StatusUnauthorized, h.loginFrom("198.51.100.7", email, "wrong1234").Code)
		require.Equal(t, http.StatusUnauthorized, h.loginFrom("198.51.100.8", email, "wrong1234").Code)
	}
	require.Equal(t, http.StatusOK, h.loginFrom("198.51.100.7", email, "secret123").Code)
	for i := 0; i < 4; i++ {
		require.Equal(t, http.StatusUnauthorized, h.loginFrom("198.51.100.7", email, "wrong1234").Code, "home pair was cleared")
	}
	assert.Equal(t, http.StatusTooManyRequests, h.loginFrom("198.51.100.8", email, "wrong1234").Code, "work pair kept its 4: the 5th locks it")
	// failures so far on the account: 5 (attacker) + 8 + 4 + 1 = 18

	// (2) two more failures from fresh addresses reach 20 and lock the whole account
	require.Equal(t, http.StatusUnauthorized, h.loginFrom("192.0.2.101", email, "wrong1234").Code)
	w := h.loginFrom("192.0.2.102", email, "wrong1234")
	require.Equal(t, http.StatusTooManyRequests, w.Code, "the 20th failure locks the account")
	assert.Equal(t, "900", w.Header().Get("Retry-After"))
	w = h.loginFrom("192.0.2.250", email, "secret123")
	assert.Equal(t, http.StatusTooManyRequests, w.Code, "locked for every address, even with the right password")
	assert.Equal(t, "LOGIN_LOCKED", errCode(t, w))

	// the same rule on the guard alone, against Redis (fresh subjects; the in-process twin is in loginguard_test.go)
	guardTwoLevel(t, &LoginGuard{Redis: h.rdb, NS: h.ns, Clock: h.clk, Key: []byte(ids.NewULID())})
}

// TestNfrSec_TwoLevelLoginLockConcurrent_Integration: the Lua script under 50 parallel attempts from 50 addresses lets
// exactly login_fail_account_limit (20) reach the password check.
func TestNfrSec_TwoLevelLoginLockConcurrent_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	concurrentAccountLimit(t, &LoginGuard{Redis: h.rdb, NS: h.ns, Clock: h.clk, Key: []byte(ids.NewULID())})
}

// TestNfrSec_LoginGuardStoresNotMixed_Integration (review finding 1): an attempt admitted by the in-process store (Redis
// failed at Begin) gives back nothing in Redis when it succeeds after Redis is back, and an attempt admitted by Redis
// does not touch the in-process counter, so a success only ever gives back its own unit.
func TestNfrSec_LoginGuardStoresNotMixed_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	ctx := context.Background()
	key := []byte(ids.NewULID())
	subject := "user:" + ids.NewULID()
	healthy := &LoginGuard{Redis: h.rdb, NS: h.ns, Clock: h.clk, Key: key}
	for i := 0; i < 3; i++ { // 3 failures from 3 addresses in Redis
		a, _, locked := healthy.Begin(ctx, subject, "192.0.2."+strconv.Itoa(i+1), testLimits)
		require.False(t, locked)
		_, _ = healthy.Failed(ctx, a, testLimits)
	}
	acctCounter := h.ns.RedisKey("rl", "login_acct_fail", healthy.hash(subject))
	require.Equal(t, "3", h.rdb.Get(ctx, acctCounter).Val())

	broken := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", DialTimeout: 50 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { _ = broken.Close() })
	g := &LoginGuard{Redis: broken, NS: h.ns, Clock: h.clk, Key: key}
	a, _, locked := g.Begin(ctx, subject, "198.51.100.7", testLimits)
	require.False(t, locked)
	require.True(t, a.inMem)
	g.Redis = h.rdb // Redis is back before the password check ends
	g.Succeeded(ctx, a)
	assert.Equal(t, "3", h.rdb.Get(ctx, acctCounter).Val(), "an in-process attempt gives back nothing in Redis")

	m := healthy.memory()
	m.m[healthy.hash(subject)] = &memEntry{n: 2, windowUntil: h.clk.Now().Add(testLimits.Lock)}
	a, _, _ = healthy.Begin(ctx, subject, "198.51.100.8", testLimits)
	require.False(t, a.inMem)
	healthy.Succeeded(ctx, a)
	assert.Equal(t, int64(2), m.m[healthy.hash(subject)].n, "a Redis attempt does not touch the in-process counter")
	assert.Equal(t, "3", h.rdb.Get(ctx, acctCounter).Val(), "it gives back only its own Redis unit")
}

// TestNfrSec_LoginAnswersIndistinguishable_Integration: wrong password and unknown account give the same status,
// code, message and headers, before and after the lock (E40, FR-AC-1: login reveals nothing about existence).
func TestNfrSec_LoginAnswersIndistinguishable_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	email, _, nick := uniq()
	require.Equal(t, http.StatusCreated, h.register(email, "", nick, "secret123").Code)
	ghost, _, _ := uniq()
	strip := func(w *httptest.ResponseRecorder) (int, string, string, string) {
		b := decodeTo[map[string]any](t, w)
		return w.Code, b["code"].(string), b["message"].(string), w.Header().Get("Retry-After")
	}
	for i := 1; i <= 6; i++ {
		c1, k1, m1, r1 := strip(h.loginFrom("198.51.100.9", email, "wrong1234"))
		c2, k2, m2, r2 := strip(h.loginFrom("198.51.100.9", ghost, "wrong1234"))
		assert.Equal(t, []any{c1, k1, m1, r1}, []any{c2, k2, m2, r2}, "attempt %d", i)
	}
}

func TestFR_AC_1_E41_BannedAccount_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	email, _, nick := uniq()
	w := h.register(email, "", nick, "secret123")
	require.Equal(t, http.StatusCreated, w.Code)
	tp := decodeTo[tokenPair](t, w)
	_, err := h.pool.Exec(context.Background(), "UPDATE users SET status = 'banned' WHERE id = $1", tp.User.ID)
	require.NoError(t, err)

	w = h.login(email, "secret123")
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, "ACCOUNT_BANNED", errCode(t, w))
	assert.Equal(t, "账号已被封禁", decodeTo[map[string]any](t, w)["message"])

	w = h.login(email, "wrong1234")
	assert.Equal(t, "INVALID_CREDENTIALS", errCode(t, w), "the ban is shown only to someone who knows the password")

	w = h.do(http.MethodGet, "/api/v1/me", tp.AccessToken, nil)
	assert.Equal(t, http.StatusForbidden, w.Code, "ban is read from the database, not the token")
	w = h.do(http.MethodPost, "/api/v1/auth/refresh", "", map[string]any{"refresh_token": tp.RefreshToken})
	assert.Equal(t, http.StatusForbidden, w.Code, "a banned account cannot refresh")
}

func (h *harness) refresh(tok string) *httptest.ResponseRecorder {
	return h.do(http.MethodPost, "/api/v1/auth/refresh", "", map[string]any{"refresh_token": tok})
}

func TestFR_AC_1_RefreshRotates_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	email, _, nick := uniq()
	tp := decodeTo[tokenPair](t, h.register(email, "", nick, "secret123"))

	w := h.refresh(tp.RefreshToken)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	tp2 := decodeTo[tokenPair](t, w)
	assert.NotEqual(t, tp.RefreshToken, tp2.RefreshToken)
	_, err := h.verifier.Verify(context.Background(), tp2.AccessToken)
	require.NoError(t, err)

	h.clk.Advance(refreshGrace + time.Millisecond) // within the grace time it would still pass (CI-O-014)
	w = h.refresh(tp.RefreshToken)
	require.Equal(t, http.StatusUnauthorized, w.Code, "a used refresh token is revoked")
	assert.Equal(t, "UNAUTHENTICATED", errCode(t, w))

	r, err := (&Tokens{Secret: testSecret, Clock: h.clk}).ParseRefresh(tp.RefreshToken)
	require.NoError(t, err)
	ttl, err := h.rdb.TTL(context.Background(), h.ns.RedisKey("jwt", "revoked", r.JTI)).Result()
	require.NoError(t, err)
	assert.InDelta(t, (7 * 24 * time.Hour).Seconds(), ttl.Seconds(), 10, "denylist entry lives as long as the token")

	w = h.refresh(tp.AccessToken)
	assert.Equal(t, http.StatusUnauthorized, w.Code, "an access token is not a refresh token")
	h.clk.Advance(7*24*time.Hour + time.Second)
	assert.Equal(t, http.StatusUnauthorized, h.refresh(tp2.RefreshToken).Code, "expired after 7 days")

	// an empty refresh_token is cookie mode (CI-O-012 (2)), which needs X-YT-Client: web
	w = h.do(http.MethodPost, "/api/v1/auth/refresh", "", `{}`)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, "UNAUTHENTICATED", errCode(t, w))
	w = h.do(http.MethodPost, "/api/v1/auth/refresh", "", `[1]`)
	assert.Equal(t, http.StatusBadRequest, w.Code, "a body that is not a JSON object")
}

// Racing refreshes with one token that a refresh used more than refreshGrace ago: none gets a pair. (Until CI-O-014
// this test raced a fresh token and expected exactly one winner; racing a fresh token now gives every request a pair,
// TestFR_AC_1_RefreshGraceConcurrent_Integration.)
func TestFR_AC_1_ConcurrentRefreshAfterGrace_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	email, _, nick := uniq()
	tp := decodeTo[tokenPair](t, h.register(email, "", nick, "secret123"))
	require.Equal(t, http.StatusOK, h.refresh(tp.RefreshToken).Code)
	h.clk.Advance(refreshGrace + time.Millisecond)
	codes := map[int]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := h.refresh(tp.RefreshToken)
			mu.Lock()
			codes[w.Code]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	assert.Equal(t, map[int]int{http.StatusUnauthorized: 12}, codes)
}

// Redis down: refresh fails closed (503); login still works; the access token still passes (fail open, logged).
func TestFR_AC_1_RefreshFailsClosedWithoutRedis_Integration(t *testing.T) {
	h := newHarness(t, opts{brokenRedis: true})
	email, _, nick := uniq()
	w := h.register(email, "", nick, "secret123")
	require.Equal(t, http.StatusCreated, w.Code)
	tp := decodeTo[tokenPair](t, w)

	w = h.refresh(tp.RefreshToken)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Equal(t, "SERVICE_UNAVAILABLE", errCode(t, w))

	w = h.do(http.MethodGet, "/api/v1/me", tp.AccessToken, nil)
	assert.Equal(t, http.StatusOK, w.Code, "access check fails open")
	assert.Contains(t, h.logs.String(), "revocation check skipped")

	w = h.do(http.MethodPost, "/api/v1/auth/logout", tp.AccessToken, map[string]any{"refresh_token": tp.RefreshToken})
	assert.Equal(t, http.StatusServiceUnavailable, w.Code, "logout cannot pretend to have revoked")
}

func TestFR_AC_1_Logout_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	email, _, nick := uniq()
	tp := decodeTo[tokenPair](t, h.register(email, "", nick, "secret123"))
	other := decodeTo[tokenPair](t, h.register(uniqEmail(), "", uniqNick(), "secret123"))

	// a foreign refresh token in the body is ignored, not revoked
	w := h.do(http.MethodPost, "/api/v1/auth/logout", tp.AccessToken, map[string]any{"refresh_token": other.RefreshToken})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.JSONEq(t, `{"ok":true}`, w.Body.String())
	_, err := h.verifier.Verify(context.Background(), tp.AccessToken)
	assert.Error(t, err, "the access token is revoked at once")
	assert.Equal(t, http.StatusUnauthorized, h.do(http.MethodGet, "/api/v1/me", tp.AccessToken, nil).Code)
	assert.Equal(t, http.StatusOK, h.refresh(other.RefreshToken).Code, "other user's session untouched")

	a, err := (&Tokens{Secret: testSecret, Clock: h.clk}).ParseAccess(tp.AccessToken)
	require.NoError(t, err)
	ttl, err := h.rdb.TTL(context.Background(), h.ns.RedisKey("jwt", "revoked", a.JTI)).Result()
	require.NoError(t, err)
	assert.LessOrEqual(t, ttl, 15*time.Minute)
	assert.Greater(t, ttl, 14*time.Minute)

	// second session: logout with its own refresh token revokes both
	tp3 := decodeTo[tokenPair](t, h.login(email, "secret123"))
	w = h.do(http.MethodPost, "/api/v1/auth/logout", tp3.AccessToken, map[string]any{"refresh_token": tp3.RefreshToken})
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, http.StatusUnauthorized, h.refresh(tp3.RefreshToken).Code, "refresh token revoked by logout")

	w = h.do(http.MethodPost, "/api/v1/auth/logout", "", map[string]any{"refresh_token": "x"})
	assert.Equal(t, "LOGIN_REQUIRED", errCode(t, w))

	// CI-043, kept by CI-B-033 (1): without a body, or with an empty refresh_token, and without X-YT-Client: web,
	// logout answers 200 and revokes only the access token (the extension's logout without a local refresh token).
	for name, body := range map[string]any{"no body": nil, "empty object": `{}`, "empty token": map[string]any{"refresh_token": ""}} {
		tp4 := decodeTo[tokenPair](t, h.login(email, "secret123"))
		w = h.do(http.MethodPost, "/api/v1/auth/logout", tp4.AccessToken, body)
		require.Equal(t, http.StatusOK, w.Code, "%s: %s", name, w.Body.String())
		assert.JSONEq(t, `{"ok":true}`, w.Body.String(), name)
		assert.Empty(t, w.Header().Values("Set-Cookie"), "%s: no cookie touched", name)
		assert.Equal(t, http.StatusUnauthorized, h.do(http.MethodGet, "/api/v1/me", tp4.AccessToken, nil).Code, "%s: access revoked", name)
		assert.Equal(t, http.StatusOK, h.refresh(tp4.RefreshToken).Code, "%s: the refresh token was not in the request", name)
	}
	// a body that is not a JSON object is still refused, and nothing is revoked
	tp5 := decodeTo[tokenPair](t, h.login(email, "secret123"))
	w = h.do(http.MethodPost, "/api/v1/auth/logout", tp5.AccessToken, `[1]`)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "VALIDATION_FAILED", errCode(t, w))
	assert.Equal(t, http.StatusOK, h.do(http.MethodGet, "/api/v1/me", tp5.AccessToken, nil).Code, "not revoked")
}

func uniqEmail() string { e, _, _ := uniq(); return e }
func uniqNick() string  { _, _, n := uniq(); return n }

// No password or token in any log line; no password or hash in any response.
func TestFR_AC_1_NoSecretsInLogsOrResponses_Integration(t *testing.T) {
	h := newHarness(t, opts{})
	email, phone, nick := uniq()
	const pw = "Sup3rSecretPw"
	var bodies []string
	w := h.register(email, phone, nick, pw)
	bodies = append(bodies, w.Body.String())
	tp := decodeTo[tokenPair](t, w)
	for _, w := range []*httptest.ResponseRecorder{
		h.login(email, pw), h.login(email, "wrong-"+pw), h.refresh(tp.RefreshToken),
		h.do(http.MethodGet, "/api/v1/me", tp.AccessToken, nil),
		h.do(http.MethodPost, "/api/v1/auth/logout", tp.AccessToken, map[string]any{"refresh_token": tp.RefreshToken}),
		h.register(email, phone, nick, pw),
	} {
		bodies = append(bodies, w.Body.String())
	}
	logs := h.logs.String()
	require.NotEmpty(t, logs)
	for _, secret := range []string{pw, tp.AccessToken, tp.RefreshToken, string(testSecret), "argon2id"} {
		assert.NotContains(t, logs, secret)
	}
	for _, b := range bodies {
		assert.NotContains(t, b, pw)
		assert.NotContains(t, b, "argon2id")
		assert.NotContains(t, b, "password_hash")
	}
}

// a1's review rule: with a pool of 2 connections, 12 concurrent requests on every write path finish.
func TestFR_AC_1_PoolOfTwo_Integration(t *testing.T) {
	h := newHarness(t, opts{maxConns: 2})
	const n = 12
	run := func(name string, f func(i int) int, want int) {
		codes := make([]int, n)
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) { defer wg.Done(); codes[i] = f(i) }(i)
		}
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatalf("%s: %d requests did not finish within 30 s on a 2-connection pool", name, n)
		}
		for i, c := range codes {
			assert.Equal(t, want, c, "%s #%d", name, i)
		}
	}
	// decode without require: FailNow must not run in a worker goroutine; a bad body leaves a zero pair and the
	// next step's status assertion fails instead
	pair := func(w *httptest.ResponseRecorder) tokenPair {
		var p tokenPair
		_ = json.Unmarshal(w.Body.Bytes(), &p)
		return p
	}
	emails := make([]string, n)
	pairs := make([]tokenPair, n)
	run("register", func(i int) int {
		e, p, nk := uniq()
		emails[i] = e
		w := h.register(e, p, nk, "secret123")
		pairs[i] = pair(w)
		return w.Code
	}, http.StatusCreated)
	run("register conflict (E37)", func(i int) int { return h.register(emails[i], "", uniqNick(), "secret123").Code }, http.StatusConflict)
	run("login", func(i int) int { return h.login(emails[i], "secret123").Code }, http.StatusOK)
	run("login wrong password", func(i int) int { return h.login(emails[i], "wrong1234").Code }, http.StatusUnauthorized)
	run("me", func(i int) int { return h.do(http.MethodGet, "/api/v1/me", pairs[i].AccessToken, nil).Code }, http.StatusOK)
	run("refresh", func(i int) int {
		w := h.refresh(pairs[i].RefreshToken)
		pairs[i] = pair(w)
		return w.Code
	}, http.StatusOK)
	run("logout", func(i int) int {
		return h.do(http.MethodPost, "/api/v1/auth/logout", pairs[i].AccessToken, map[string]any{"refresh_token": pairs[i].RefreshToken}).Code
	}, http.StatusOK)
}
