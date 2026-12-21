package lookup

// api.go is the only part of this package other modules may use (make lint-deps): URL normalisation, shared with
// the claim module (createClaim binds source_url) and, later, lookupClaims and bindClaimSource (FR-PL-1, FR-PL-5).

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
)

// MaxURLLength is the longest normalised URL that is accepted (spec 13.1, conventions §9).
const MaxURLLength = 2048

// DefaultStripParams is the seed value of config_params lookup.strip_params. Every key starting with utm_ is
// removed as well, whatever the list says (testdata/url_normalize.json rule 7).
var DefaultStripParams = []string{"utm_source", "utm_medium", "utm_campaign", "utm_term", "utm_content", "spm", "fbclid", "gclid", "from", "share_token"}

// Errors of NormalizeURL; their names are the `error` values of testdata/url_normalize.json.
var (
	ErrInvalidURL        = errors.New("invalid_url")
	ErrUnsupportedScheme = errors.New("unsupported_scheme")
	ErrTooLong           = errors.New("too_long")
)

// NormalizedURL is a URL in the one form used for matching (url_hash) and grouping by site (domain_hash).
type NormalizedURL struct {
	URL        string // normalised URL, at most MaxURLLength characters
	Host       string // normalised host without port (punycode, no leading www.)
	URLHash    string // lowercase hex SHA-256 of URL
	DomainHash string // first 16 hex characters of SHA-256 of Host
}

// NormalizeURL applies the rules of testdata/url_normalize.json (CI-035). strip are the tracking keys of
// config_params lookup.strip_params (compared lower-case); nil means DefaultStripParams.
func NormalizeURL(raw string, strip []string) (NormalizedURL, error) {
	if strip == nil {
		strip = DefaultStripParams
	}
	u, host, err := normalize(raw, strip)
	if err != nil {
		return NormalizedURL{}, err
	}
	uh := sha256.Sum256([]byte(u))
	dh := sha256.Sum256([]byte(host))
	return NormalizedURL{URL: u, Host: host, URLHash: hex.EncodeToString(uh[:]), DomainHash: hex.EncodeToString(dh[:])[:16]}, nil
}
