package account

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

var testSecret = []byte("unit-test-secret-unit-test-secret-0123")

func ptr(s string) *string { return &s }

func TestFR_AC_1_E39_RegisterValidation(t *testing.T) {
	ok := func() RegisterInput {
		return RegisterInput{Nickname: "小明_abc1", Email: ptr("A@Example.com"), Password: "abcd1234", Channel: "web"}
	}
	in := ok()
	require.Nil(t, in.validate())
	assert.Equal(t, "a@example.com", *in.Email, "email is stored lower-case")

	cases := map[string]struct {
		mut   func(*RegisterInput)
		field string
	}{
		"nickname too short":       {func(i *RegisterInput) { i.Nickname = "a" }, "nickname"},
		"nickname too long":        {func(i *RegisterInput) { i.Nickname = strings.Repeat("名", 21) }, "nickname"},
		"nickname with space":      {func(i *RegisterInput) { i.Nickname = "a b c" }, "nickname"},
		"nickname with symbol":     {func(i *RegisterInput) { i.Nickname = "abc!" }, "nickname"},
		"bad email":                {func(i *RegisterInput) { i.Email = ptr("not-an-email") }, "email"},
		"email display name":       {func(i *RegisterInput) { i.Email = ptr("Bob <b@x.com>") }, "email"},
		"email without dot":        {func(i *RegisterInput) { i.Email = ptr("b@localhost") }, "email"},
		"email too long":           {func(i *RegisterInput) { i.Email = ptr(strings.Repeat("a", 250) + "@x.cn") }, "email"},
		"bad phone":                {func(i *RegisterInput) { i.Email, i.Phone = nil, ptr("23800000000") }, "phone"},
		"short phone":              {func(i *RegisterInput) { i.Email, i.Phone = nil, ptr("1380000") }, "phone"},
		"no email and no phone":    {func(i *RegisterInput) { i.Email = nil }, "email"},
		"blank email no phone":     {func(i *RegisterInput) { i.Email = ptr("  ") }, "email"},
		"password too short":       {func(i *RegisterInput) { i.Password = "ab12" }, "password"},
		"password too long":        {func(i *RegisterInput) { i.Password = strings.Repeat("a1", 33) }, "password"},
		"password without digit":   {func(i *RegisterInput) { i.Password = "abcdefgh" }, "password"},
		"password without letter":  {func(i *RegisterInput) { i.Password = "12345678" }, "password"},
		"bad channel":              {func(i *RegisterInput) { i.Channel = "app" }, "channel"},
		"password CJK as letters":  {func(i *RegisterInput) { i.Password = "密码密码密码密码1" }, "password"},
		"password non-ASCII digit": {func(i *RegisterInput) { i.Password = "abcdefgh١" }, "password"},
		"email non-ASCII":          {func(i *RegisterInput) { i.Email = ptr("张三@例子.cn") }, "email"},
		"email with space":         {func(i *RegisterInput) { i.Email = ptr("a b@x.cn") }, "email"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			in := ok()
			c.mut(&in)
			err := in.validate()
			require.NotNil(t, err)
			assert.Equal(t, 400, err.Status)
			assert.Equal(t, "VALIDATION_FAILED", string(err.Code))
			fields := err.Details.(map[string]any)["fields"]
			assert.Contains(t, fieldNames(fields), c.field)
		})
	}

	phoneOnly := RegisterInput{Nickname: "Tom_2", Phone: ptr(" 13800000000 "), Password: "pass1234", Channel: "plugin"}
	require.Nil(t, phoneOnly.validate())
	assert.Equal(t, "13800000000", *phoneOnly.Phone)
	assert.Nil(t, phoneOnly.Email)
}

func fieldNames(v any) []string {
	var out []string
	for _, f := range v.([]yterr.FieldError) {
		out = append(out, f.Field)
	}
	return out
}

func TestFR_AC_1_PasswordArgon2id(t *testing.T) {
	ctx := context.Background()
	h := NewHasher(TestHashParams, 2)
	a, err := h.Hash(ctx, "abcd1234")
	require.NoError(t, err)
	b, err := h.Hash(ctx, "abcd1234")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(a, "$argon2id$v=19$m=64,t=1,p=1$"), a)
	assert.NotEqual(t, a, b, "every hash has its own salt")
	assert.NotContains(t, a, "abcd1234")

	ok, err := h.Verify(ctx, "abcd1234", a)
	require.NoError(t, err)
	assert.True(t, ok)
	ok, err = h.Verify(ctx, "abcd1235", a)
	require.NoError(t, err)
	assert.False(t, ok)

	// parameters travel with the hash: a hasher with other parameters still verifies it
	ok, err = NewHasher(DefaultHashParams, 1).Verify(ctx, "abcd1234", a)
	require.NoError(t, err)
	assert.True(t, ok)

	ok, err = h.Verify(ctx, "anything1", "")
	require.NoError(t, err)
	assert.False(t, ok, "unknown account: dummy hash, always false")

	for _, bad := range []string{"plain", "$argon2i$v=19$m=64,t=1,p=1$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA", "$argon2id$v=19$m=0,t=1,p=1$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA"} {
		_, err := h.Verify(ctx, "x", bad)
		assert.ErrorIs(t, err, errBadHash, bad)
	}

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	full := NewHasher(TestHashParams, 1)
	full.slots <- struct{}{} // the only slot is taken
	_, err = full.Hash(cctx, "abcd1234")
	assert.ErrorIs(t, err, context.Canceled, "a waiting hash gives up with its context")
	_, err = full.Verify(cctx, "abcd1234", "")
	assert.ErrorIs(t, err, context.Canceled, "a cancelled unknown-account check is an error, not a failed login")
}

// The issuer and the platform verifier must agree (token contract, brief 2026-12-20).
func TestFR_AC_1_TokensMatchPlatformVerifier(t *testing.T) {
	now := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	tk := &Tokens{Secret: testSecret, Clock: clk}
	v := &auth.JWT{Secret: testSecret, Now: clk.Now}
	uid := ids.NewULID()

	p, err := tk.Issue(uid, "human", 60*time.Minute, 7*24*time.Hour) // config asks for 60 min: clamped to 15
	require.NoError(t, err)
	assert.Equal(t, MaxAccessTTL, p.AccessTTL)

	pr, err := v.Verify(context.Background(), p.Access)
	require.NoError(t, err)
	assert.Equal(t, auth.Principal{UserID: uid, Kind: "human"}, pr)

	_, err = v.Verify(context.Background(), p.Refresh)
	assert.Error(t, err, "a refresh token is never accepted as an access token")
	_, err = tk.ParseRefresh(p.Access)
	assert.Error(t, err, "an access token is never accepted as a refresh token")

	var ac auth.Claims
	_, _, err = jwt.NewParser().ParseUnverified(p.Access, &ac)
	require.NoError(t, err)
	assert.Equal(t, "HS256", jwt.SigningMethodHS256.Alg())
	assert.Equal(t, jwt.ClaimStrings{"user"}, ac.Audience)
	assert.NotEmpty(t, ac.ID)
	assert.LessOrEqual(t, ac.ExpiresAt.Sub(ac.IssuedAt.Time), 15*time.Minute)

	r, err := tk.ParseRefresh(p.Refresh)
	require.NoError(t, err)
	assert.Equal(t, uid, r.UserID)
	assert.Equal(t, now.Add(7*24*time.Hour), r.Exp)
	assert.NotEqual(t, ac.ID, r.JTI)

	ai, err := tk.Issue(uid, "ai", 15*time.Minute, time.Hour)
	require.NoError(t, err)
	pr, err = v.Verify(context.Background(), ai.Access)
	require.NoError(t, err)
	assert.Equal(t, "ai", pr.Kind)

	clk.Advance(15*time.Minute + time.Second)
	_, err = v.Verify(context.Background(), p.Access)
	assert.Error(t, err, "expired after 15 minutes")

	other := &Tokens{Secret: []byte("another-secret-another-secret-012345"), Clock: clk}
	_, err = other.ParseRefresh(p.Refresh)
	assert.Error(t, err, "other key")
	_, err = (&Tokens{Clock: clk}).Issue(uid, "human", time.Minute, time.Hour)
	assert.Error(t, err, "no key, no token")
}

// E40 with the in-process store (Redis down): the 5th failure locks for 15 minutes; the lock ends by itself.
func TestFR_AC_1_E40_LoginGuardInProcess(t *testing.T) {
	ctx := context.Background()
	clk := clock.NewFake(time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC))
	g := &LoginGuard{Clock: clk}
	const limit, lock = 5, 15 * time.Minute

	for i := int64(1); i <= 4; i++ {
		n, _, locked := g.Begin(ctx, "u@x.cn", limit, lock)
		require.False(t, locked)
		require.Equal(t, i, n)
		_, locked = g.Failed(ctx, "u@x.cn", n, limit, lock)
		require.False(t, locked, "failure %d does not lock", i)
	}
	n, _, locked := g.Begin(ctx, "u@x.cn", limit, lock)
	require.False(t, locked)
	retry, locked := g.Failed(ctx, "u@x.cn", n, limit, lock)
	require.True(t, locked, "5th failure locks")
	assert.Equal(t, lock, retry)

	clk.Advance(14 * time.Minute)
	_, retry, locked = g.Begin(ctx, "u@x.cn", limit, lock)
	require.True(t, locked)
	assert.Equal(t, time.Minute, retry)
	_, _, locked = g.Begin(ctx, "other@x.cn", limit, lock)
	assert.False(t, locked, "other accounts are not affected")

	clk.Advance(time.Minute)
	n, _, locked = g.Begin(ctx, "u@x.cn", limit, lock)
	require.False(t, locked, "unlocked after 15 minutes")
	assert.Equal(t, int64(1), n, "count starts again")

	g.Succeeded(ctx, "u@x.cn")
	n, _, _ = g.Begin(ctx, "u@x.cn", limit, lock)
	assert.Equal(t, int64(1), n, "a success clears the count")
}

// The in-process store is bounded: when full, new subjects are refused (locked) instead of growing the map, and
// expired entries are swept at most once a minute.
func TestFR_AC_1_E40_LoginGuardInProcessBounded(t *testing.T) {
	ctx := context.Background()
	clk := clock.NewFake(time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC))
	g := &LoginGuard{Clock: clk}
	const lock = 15 * time.Minute
	_, _, locked := g.Begin(ctx, "first", 5, lock) // also sets the sweep time
	require.False(t, locked)
	m := g.memory()
	for i := len(m.m); i < memMax; i++ {
		m.m[strconv.Itoa(i)] = &memEntry{n: 1, windowUntil: clk.Now().Add(lock)}
	}
	_, retry, locked := g.Begin(ctx, "newcomer", 5, lock)
	assert.True(t, locked, "full map: unknown subject refused")
	assert.Equal(t, memSweepEvery, retry)
	n, _, locked := g.Begin(ctx, "first", 5, lock)
	assert.False(t, locked, "known subjects still work")
	assert.Equal(t, int64(2), n)

	clk.Advance(lock)
	_, _, locked = g.Begin(ctx, "newcomer", 5, lock)
	assert.False(t, locked, "after the window the sweep frees the map")
	assert.Less(t, len(m.m), 10)
}

// Subjects are keyed with HMAC: the same subject under another key gives another Redis key.
func TestFR_AC_1_E40_LoginGuardSubjectHMAC(t *testing.T) {
	a := (&LoginGuard{Key: []byte("k1")}).hash("acct:13800000000")
	b := (&LoginGuard{Key: []byte("k2")}).hash("acct:13800000000")
	assert.Len(t, a, 32)
	assert.NotEqual(t, a, b)
	assert.NotContains(t, a, "13800000000")
}

// 50 parallel attempts on one account: exactly `limit` reach the password check.
func TestFR_AC_1_E40_LoginGuardInProcessConcurrent(t *testing.T) {
	g := &LoginGuard{Clock: clock.NewFake(time.Now())}
	var admitted sync.Map
	var wg sync.WaitGroup
	count := 0
	var mu sync.Mutex
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, _, locked := g.Begin(context.Background(), "race@x.cn", 5, 15*time.Minute)
			if !locked {
				admitted.Store(n, true)
				mu.Lock()
				count++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	assert.Equal(t, 5, count)
	for i := int64(1); i <= 5; i++ {
		_, ok := admitted.Load(i)
		assert.True(t, ok, "attempt numbers 1..5 each given once")
	}
}

func TestFR_AC_1_MaskContact(t *testing.T) {
	assert.Equal(t, "a***@example.com", *maskEmail(ptr("alice@example.com")))
	assert.Equal(t, "张***@例子.cn", *maskEmail(ptr("张三@例子.cn")))
	assert.Equal(t, "138****5678", *maskPhone(ptr("13812345678")))
	assert.Nil(t, maskEmail(nil))
	assert.Nil(t, maskPhone(nil))
}

// BenchmarkHashDefault measures one hash with the production parameters (journal: argon2id cost).
func BenchmarkHashDefault(b *testing.B) {
	h := NewHasher(DefaultHashParams, 1)
	for i := 0; i < b.N; i++ {
		if _, err := h.Hash(context.Background(), "abcd1234"); err != nil {
			b.Fatal(err)
		}
	}
}
