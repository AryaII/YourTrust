package adminauth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 TOTP with HMAC-SHA1 is what every authenticator app computes (CI-A-035 (2))
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"time"
)

// ── TOTP (RFC 6238 over RFC 4226): 6 digits, 30-second steps, HMAC-SHA1, standard library only ──

const (
	totpDigits = 6
	totpPeriod = 30 // seconds
	// secretLen is the length of a TOTP secret: 20 bytes (160 bits), RFC 4226's recommended length; sealed it is
	// 1 + 12 + 20 + 16 = 49 bytes (ck octet_length(secret_enc) >= 49, migration 0022).
	secretLen = 20
	// driftSteps: the step before and after the current one are accepted for clock drift (adminVerify2fa).
	driftSteps = 1
	// issuer is the label authenticator apps show.
	issuer = "YourTrust"
)

// step is the 30-second TOTP step of t (T = floor(unix / 30)).
func step(t time.Time) int64 { return t.Unix() / totpPeriod }

// hotp is RFC 4226's HOTP value of secret at counter, as a zero-padded 6-digit string.
func hotp(secret []byte, counter int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(counter)) //nolint:gosec // counter = unix/30, never negative
	m := hmac.New(sha1.New, secret)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	bin := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", bin%1_000_000)
}

// matchStep returns the step in [now-1, now+1] whose code equals code and that is later than lastUsed, trying the
// current step first. ok is false when there is none. Every candidate is compared in constant time.
func matchStep(secret []byte, code string, now time.Time, lastUsed int64) (int64, bool) {
	if len(code) != totpDigits {
		return 0, false
	}
	cur := step(now)
	found, ok := int64(0), false
	for _, s := range []int64{cur, cur - driftSteps, cur + driftSteps} {
		if s <= lastUsed {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(hotp(secret, s)), []byte(code)) == 1 && !ok {
			found, ok = s, true
		}
	}
	return found, ok
}

// newSecret returns a fresh random TOTP secret.
func newSecret() ([]byte, error) {
	b := make([]byte, secretLen)
	if _, err := rand.Read(b); err != nil {
		return nil, errors.New("totp: no random secret")
	}
	return b, nil
}

// OTPAuthURI is the otpauth:// link an authenticator app scans (Key Uri Format): the secret in base32 without padding,
// 6 digits, 30 s, SHA1. It contains the secret: show it once, never log it.
func OTPAuthURI(secret []byte, account string) string {
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret)
	label := url.PathEscape(issuer + ":" + account)
	q := url.Values{"secret": {enc}, "issuer": {issuer}, "algorithm": {"SHA1"}, "digits": {"6"}, "period": {"30"}}
	return "otpauth://totp/" + label + "?" + q.Encode()
}

// ── Sealing (migration 0022: the format of the certification details, a key of its own) ──

const sealV1 byte = 1

// ErrSealKey: the key is not 32 bytes.
var ErrSealKey = errors.New("admin totp key: want 32 bytes")

// Sealer seals and opens TOTP secrets with AES-256-GCM: version byte || 12-byte nonce || ciphertext with tag. The
// admin's user id is bound as additional data, so a secret copied onto another admin's row does not open. Neither the
// key nor a secret ever reaches a log, an error or a response.
type Sealer struct{ aead cipher.AEAD }

// NewSealer builds a sealer from the 32-byte key of YT_ADMIN_TOTP_KEY (config.AdminTOTPKeyBytes).
func NewSealer(key []byte) (*Sealer, error) {
	if len(key) != 32 {
		return nil, ErrSealKey
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrSealKey
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("admin totp: gcm: %w", err)
	}
	return &Sealer{aead: aead}, nil
}

// Seal encrypts secret for userID with a fresh nonce.
func (s *Sealer) Seal(userID string, secret []byte) ([]byte, error) {
	n := s.aead.NonceSize()
	out := make([]byte, 1+n, 1+n+len(secret)+s.aead.Overhead())
	out[0] = sealV1
	if _, err := rand.Read(out[1 : 1+n]); err != nil {
		return nil, errors.New("admin totp: no random nonce")
	}
	return s.aead.Seal(out, out[1:1+n], secret, []byte(userID)), nil
}

// Open reverses Seal for userID. Any failure is one error that says nothing about the content.
func (s *Sealer) Open(userID string, sealed []byte) ([]byte, error) {
	n := s.aead.NonceSize()
	if len(sealed) < 1+n+s.aead.Overhead() || sealed[0] != sealV1 {
		return nil, errors.New("admin totp: unknown format")
	}
	plain, err := s.aead.Open(nil, sealed[1:1+n], sealed[1+n:], []byte(userID))
	if err != nil {
		return nil, errors.New("admin totp: cannot decrypt")
	}
	return plain, nil
}
