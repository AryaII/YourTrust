package account

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// HashParams are the argon2id cost parameters (RFC 9106). They are stored inside every hash, so changing them
// affects new hashes only; old hashes keep verifying with the parameters they were made with.
type HashParams struct {
	MemoryKiB uint32
	Time      uint32
	Threads   uint8
}

// DefaultHashParams is the OWASP minimum for argon2id (19 MiB, 2 passes, 1 lane): about 16.5 ms and 19.9 MB per hash on one core (BenchmarkHashDefault).
var DefaultHashParams = HashParams{MemoryKiB: 19 * 1024, Time: 2, Threads: 1}

// TestHashParams are cheap parameters for tests only. Never wire them in cmd/.
var TestHashParams = HashParams{MemoryKiB: 64, Time: 1, Threads: 1}

const (
	saltLen = 16
	keyLen  = 32
)

// Hasher hashes and verifies passwords with argon2id. Each hash uses MemoryKiB of memory, so at most Slots hashes run
// at the same time; further requests wait (or give up when their context ends). This bounds the memory a burst of
// logins can take: Slots × MemoryKiB.
type Hasher struct {
	Params HashParams
	slots  chan struct{}
	dummy  string // hash of a random password: verified when the account does not exist, so timing does not tell
}

// NewHasher returns a hasher running at most slots hashes at once (slots < 1 means 1).
func NewHasher(p HashParams, slots int) *Hasher {
	if slots < 1 {
		slots = 1
	}
	h := &Hasher{Params: p, slots: make(chan struct{}, slots)}
	h.dummy = h.encode(randBytes(saltLen), randBytes(keyLen))
	return h
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return b
}

func (h *Hasher) acquire(ctx context.Context) error {
	select {
	case h.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *Hasher) release() { <-h.slots }

// Hash returns the PHC string $argon2id$v=19$m=…,t=…,p=…$<salt>$<hash> (base64 without padding).
func (h *Hasher) Hash(ctx context.Context, password string) (string, error) {
	if err := h.acquire(ctx); err != nil {
		return "", err
	}
	defer h.release()
	salt := randBytes(saltLen)
	key := argon2.IDKey([]byte(password), salt, h.Params.Time, h.Params.MemoryKiB, h.Params.Threads, keyLen)
	return h.encode(salt, key), nil
}

func (h *Hasher) encode(salt, key []byte) string {
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version,
		h.Params.MemoryKiB, h.Params.Time, h.Params.Threads, b64.EncodeToString(salt), b64.EncodeToString(key))
}

// errBadHash means a stored hash is not a valid argon2id PHC string (a data bug, never user input).
var errBadHash = errors.New("stored password hash is not argon2id")

// Verify reports whether password matches encoded. An empty encoded (unknown account, AI account) is checked
// against a dummy hash and always fails, so the response time does not reveal whether the account exists.
func (h *Hasher) Verify(ctx context.Context, password, encoded string) (bool, error) {
	if encoded == "" {
		_, err := h.verify(ctx, password, h.dummy) // err only when ctx ended: not a failed login
		return false, err
	}
	return h.verify(ctx, password, encoded)
}

func (h *Hasher) verify(ctx context.Context, password, encoded string) (bool, error) {
	p, salt, want, err := decodeHash(encoded)
	if err != nil {
		return false, err
	}
	if err := h.acquire(ctx); err != nil {
		return false, err
	}
	defer h.release()
	got := argon2.IDKey([]byte(password), salt, p.Time, p.MemoryKiB, p.Threads, uint32(len(want))) //nolint:gosec // decodeHash bounds len(want) to 16..64
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

func decodeHash(encoded string) (HashParams, []byte, []byte, error) {
	parts := strings.Split(encoded, "$") // "", "argon2id", "v=19", "m=…,t=…,p=…", salt, hash
	if len(parts) != 6 || parts[1] != "argon2id" {
		return HashParams{}, nil, nil, errBadHash
	}
	var v int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &v); err != nil || v != argon2.Version {
		return HashParams{}, nil, nil, errBadHash
	}
	var p HashParams
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.MemoryKiB, &p.Time, &p.Threads); err != nil ||
		p.MemoryKiB == 0 || p.Time == 0 || p.Threads == 0 {
		return HashParams{}, nil, nil, errBadHash
	}
	b64 := base64.RawStdEncoding
	salt, err1 := b64.DecodeString(parts[4])
	key, err2 := b64.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(salt) < 8 || len(key) < 16 || len(key) > 64 {
		return HashParams{}, nil, nil, errBadHash
	}
	return p, salt, key, nil
}
