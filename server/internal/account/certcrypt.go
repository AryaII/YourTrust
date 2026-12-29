package account

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
)

// Encryption of certifications.detail_enc (CI-B-030 (2)): AES-256-GCM from the standard library. A stored value is
// one version byte, the random 12-byte nonce, then the ciphertext with its 16-byte tag. The version byte names the
// key generation, so a later key change can read old rows; today there is one, detailV1. The key comes from
// config.Config.CertDetailKeyBytes (YT_CERT_DETAIL_KEY). Neither the key nor the plain text ever reaches a log line,
// an error or a response: errors here describe the shape only.

const detailV1 byte = 1

// ErrDetailKey: the key is not 32 bytes. cmd/api checks the key before the server starts, so a request only meets
// this when the module was built without one (module tests).
var ErrDetailKey = errors.New("certification detail key: want 32 bytes")

// DetailSealer seals and opens certification details.
type DetailSealer struct{ aead cipher.AEAD }

// NewDetailSealer builds a sealer from a 32-byte AES-256 key.
func NewDetailSealer(key []byte) (*DetailSealer, error) {
	if len(key) != 32 {
		return nil, ErrDetailKey
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrDetailKey
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("certification detail: gcm: %w", err)
	}
	return &DetailSealer{aead: aead}, nil
}

// Seal encrypts plain with a fresh random nonce: version || nonce || ciphertext. The certification id is bound as
// additional data, so a value copied onto another row does not open.
func (s *DetailSealer) Seal(certID string, plain []byte) ([]byte, error) {
	ns := s.aead.NonceSize()
	out := make([]byte, 1+ns, 1+ns+len(plain)+s.aead.Overhead())
	out[0] = detailV1
	if _, err := rand.Read(out[1 : 1+ns]); err != nil {
		return nil, errors.New("certification detail: no random nonce")
	}
	return s.aead.Seal(out, out[1:1+ns], plain, []byte(certID)), nil
}

// Open reverses Seal for the row certID. A wrong version, length, key or row is one error that says nothing about
// the content. Only the back office will read details; today the tests use it.
func (s *DetailSealer) Open(certID string, sealed []byte) ([]byte, error) {
	ns := s.aead.NonceSize()
	if len(sealed) < 1+ns+s.aead.Overhead() || sealed[0] != detailV1 {
		return nil, errors.New("certification detail: unknown format")
	}
	plain, err := s.aead.Open(nil, sealed[1:1+ns], sealed[1+ns:], []byte(certID))
	if err != nil {
		return nil, errors.New("certification detail: cannot decrypt")
	}
	return plain, nil
}
