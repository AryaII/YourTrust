// Package ids creates and validates identifiers (docs/conventions.md §1).
package ids

import (
	"crypto/rand"
	"regexp"
	"sync"

	"github.com/oklog/ulid/v2"
)

var (
	ulidRe  = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)
	mu      sync.Mutex
	entropy = ulid.Monotonic(rand.Reader, 0)
)

// NewULID returns a new 26-char ULID with monotonic entropy (sortable by creation time).
func NewULID() string {
	mu.Lock()
	defer mu.Unlock()
	return ulid.MustNew(ulid.Now(), entropy).String()
}

// ValidULID reports whether s has the ULID shape. Check it before any lookup (cache-penetration guard → 404).
func ValidULID(s string) bool { return ulidRe.MatchString(s) }
