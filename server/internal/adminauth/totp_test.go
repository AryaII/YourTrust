package adminauth

import (
	"bytes"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// rfcSecret is the SHA1 seed of RFC 6238 appendix B.
var rfcSecret = []byte("12345678901234567890") // gitleaks:allow

// TestNfrSec_TOTPRFC6238Vectors: the codes of RFC 6238 appendix B (SHA1), cut to 6 digits.
func TestNfrSec_TOTPRFC6238Vectors(t *testing.T) {
	for unix, want := range map[int64]string{
		59:          "287082", // 94287082
		1111111109:  "081804", // 07081804
		1111111111:  "050471", // 14050471
		1234567890:  "005924", // 89005924
		2000000000:  "279037", // 69279037
		20000000000: "353130", // 65353130
	} {
		require.Equal(t, want, hotp(rfcSecret, step(time.Unix(unix, 0))), unix)
	}
}

// TestNfrSec_TOTPWindowAndReuse: the current step and one step either side are accepted; a code whose step is not
// later than the last accepted one is refused (one code signs in once); two steps away is refused.
func TestNfrSec_TOTPWindowAndReuse(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	cur := step(now)
	for _, d := range []int64{-1, 0, 1} {
		s, ok := matchStep(rfcSecret, hotp(rfcSecret, cur+d), now, 0)
		require.True(t, ok, d)
		require.Equal(t, cur+d, s)
	}
	for _, d := range []int64{-2, 2, 10} {
		_, ok := matchStep(rfcSecret, hotp(rfcSecret, cur+d), now, 0)
		require.False(t, ok, d)
	}
	code := hotp(rfcSecret, cur)
	_, ok := matchStep(rfcSecret, code, now, cur)
	require.False(t, ok, "the same step again")
	_, ok = matchStep(rfcSecret, hotp(rfcSecret, cur-1), now, cur)
	require.False(t, ok, "an older step after a newer one was used")
	s, ok := matchStep(rfcSecret, hotp(rfcSecret, cur+1), now, cur)
	require.True(t, ok, "the next step is still new")
	require.Equal(t, cur+1, s)
	for _, bad := range []string{"", "12345", "1234567", "abcdef"} {
		_, ok := matchStep(rfcSecret, bad, now, 0)
		require.False(t, ok, bad)
	}
}

// TestNfrSec_TOTPSealer: a sealed secret is 49 bytes (the CHECK of migration 0022), opens only for the admin it was
// sealed for and only with its key, and a tampered value does not open; errors never carry the secret.
func TestNfrSec_TOTPSealer(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	s, err := NewSealer(key)
	require.NoError(t, err)
	secret, err := newSecret()
	require.NoError(t, err)
	require.Len(t, secret, 20)
	sealed, err := s.Seal("01JADMINAAAAAAAAAAAAAAAAAA", secret)
	require.NoError(t, err)
	require.Len(t, sealed, 49)
	again, err := s.Seal("01JADMINAAAAAAAAAAAAAAAAAA", secret)
	require.NoError(t, err)
	require.NotEqual(t, sealed, again, "a fresh nonce every time")

	plain, err := s.Open("01JADMINAAAAAAAAAAAAAAAAAA", sealed)
	require.NoError(t, err)
	require.Equal(t, secret, plain)
	_, err = s.Open("01JOTHERAAAAAAAAAAAAAAAAAA", sealed)
	require.Error(t, err, "bound to the admin's id")
	other, err := NewSealer(bytes.Repeat([]byte{8}, 32))
	require.NoError(t, err)
	_, err = other.Open("01JADMINAAAAAAAAAAAAAAAAAA", sealed)
	require.Error(t, err, "another key")
	tampered := append([]byte(nil), sealed...)
	tampered[len(tampered)-1] ^= 1
	_, err = s.Open("01JADMINAAAAAAAAAAAAAAAAAA", tampered)
	require.Error(t, err)
	require.NotContains(t, err.Error(), string(secret))
	_, err = NewSealer(key[:16])
	require.ErrorIs(t, err, ErrSealKey)
}

// TestNfrSec_OTPAuthURI: the link an authenticator app scans carries the base32 secret, the issuer and the RFC 6238
// parameters.
func TestNfrSec_OTPAuthURI(t *testing.T) {
	u, err := url.Parse(OTPAuthURI(rfcSecret, "ops@example.com"))
	require.NoError(t, err)
	require.Equal(t, "otpauth", u.Scheme)
	require.Equal(t, "totp", u.Host)
	require.Equal(t, "/YourTrust:ops@example.com", u.Path)
	q := u.Query()
	require.Equal(t, "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", q.Get("secret")) // base32 of the RFC seed // gitleaks:allow
	require.Equal(t, "YourTrust", q.Get("issuer"))
	require.Equal(t, "SHA1", q.Get("algorithm"))
	require.Equal(t, "6", q.Get("digits"))
	require.Equal(t, "30", q.Get("period"))
	require.False(t, strings.Contains(q.Get("secret"), "="), "no padding")
}
