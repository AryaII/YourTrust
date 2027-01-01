package lookup

// api.go is the only part of this package other modules may use (make lint-deps): URL normalisation, shared with
// the claim module (createClaim binds source_url); what lookupClaims (FR-PL-1) needs from the claim module (Claims,
// implemented by claim.LookupReader and wired in cmd/api); and the lookup cache key, which every writer of
// claim_sources must forget after its commit (ForgetURL).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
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

// Basis says which part of the page a similar claim matched (spec 13.1 候选列表: 标题相似或片段相似).
type Basis string

// The two bases of a candidate.
const (
	BasisTitle   Basis = "title"
	BasisSnippet Basis = "snippet"
)

// MaxBoundIDs is the most claim ids read (and cached) for one URL; the exact result shows the hottest 3 of them.
const MaxBoundIDs = 100

// SimilarQuery is the similar-claim step of lookupClaims: short pieces of the page title and sentences of the snippet
// (chunks.go), each matched against claim titles with pg_trgm. The snippet is used only for this query and is never
// stored or logged (spec 13.1).
type SimilarQuery struct {
	TitleChunks   []string
	SnippetChunks []string
	Threshold     float64 // config_params lookup.similarity_threshold; lower scores are never returned (E29)
	Limit         int     // 1 to 5 (config_params lookup.max_candidates)
}

// Candidate is one similar claim: its best similarity over all chunks and the basis of that chunk.
type Candidate struct {
	Claim      oapi.ClaimSummary
	Similarity float64
	Basis      Basis
}

// Claims are the reads lookupClaims needs from module claim, which owns the claims and claim_sources tables. Each
// call stands alone (lookupClaims opens no transaction of its own, so it never holds one while taking a connection).
type Claims interface {
	// BoundClaimIDs returns the ids of the claims bound to urlHash, folded ones included, at most MaxBoundIDs.
	BoundClaimIDs(ctx context.Context, urlHash string) ([]string, error)
	// Summaries returns the claims among ids that are not folded (E26), hottest first, at most limit.
	Summaries(ctx context.Context, ids []string, limit int) ([]oapi.ClaimSummary, error)
	// Similar returns the unfolded claims whose title is at least q.Threshold similar to a chunk, best first.
	Similar(ctx context.Context, q SimilarQuery) ([]Candidate, error)
}

// CacheName is this module's cache in cache_requests_total{cache} (platform/metrics, docs/conventions.md §8): one
// read of the claim ids bound to a URL (yt:lookup:<url_hash>) per lookup.
const CacheName = "lookup_bindings"

// CacheKey is the Redis key of the claim ids bound to urlHash (conventions §9: yt:lookup:<url_hash>).
func CacheKey(n ns.NS, urlHash string) string { return n.RedisKey("lookup", urlHash) }

// GenKey is the Redis key of the binding generation of urlHash (yt:lookup:gen:<url_hash>). ForgetURL sets it to a fresh ULID;
// a lookup writes its PostgreSQL result back only while the generation is still the one it saw before reading, so
// a lookup that read the bindings before a commit cannot put the old list back after the writer's delete.
func GenKey(n ns.NS, urlHash string) string { return n.RedisKey("lookup", "gen", urlHash) }

// GenTTL is the lifetime of a generation key: far longer than any lookup (DefaultTimeout), so a writer's increment
// is still there when a lookup that started before it tries to write back.
const GenTTL = time.Hour

// ForgetURL invalidates the cached bindings of urlHash: it sets the generation to a fresh ULID and deletes the entry in one
// MULTI. Every writer of claim_sources calls it after its transaction commits (architecture 9.6 step 5), before it
// answers, so the next lookup reads the new binding from PostgreSQL. A nil client is a no-op. On an error the entry
// may stay stale until its TTL ends (10 min ±10% for a non-empty list, 60 s for an empty one); callers log it.
func ForgetURL(ctx context.Context, rdb *goredis.Client, n ns.NS, urlHash string) error {
	if rdb == nil {
		return nil
	}
	// A fresh ULID, not INCR: after the generation key expired, INCR would start again at "1" and a lookup that saw "1"
	// just before the expiry would pass the compare-and-set with a list read before this binding (ABA).
	gen := ids.NewULID()
	return boundedRedis(ctx, forgetTimeout, func(ctx context.Context) error { // a slow Redis must not hold the writer's answer
		_, err := rdb.TxPipelined(ctx, func(p goredis.Pipeliner) error {
			p.Set(ctx, GenKey(n, urlHash), gen, GenTTL)
			p.Del(ctx, CacheKey(n, urlHash))
			return nil
		})
		return err
	})
}

// forgetTimeout bounds one ForgetURL or ForgetSimilar.
const forgetTimeout = 500 * time.Millisecond

// SimilarKey is the Redis key of the cached similar answer for key (yt:lookup:sim:<sha256>; similar.go). key is a
// hash of the chunks: the title and snippet are never stored in Redis (spec 13.1).
func SimilarKey(n ns.NS, key string) string { return n.RedisKey("lookup", "sim", key) }

// SimilarGenKey is the Redis key of the generation of every cached similar answer (yt:lookup:sim:gen).
func SimilarGenKey(n ns.NS) string { return n.RedisKey("lookup", "sim", "gen") }

// ForgetSimilar makes every cached similar answer a miss: it sets the generation to a fresh ULID (not INCR: the ABA
// of ForgetURL). createClaim calls it after its commit, before it answers, so the next lookup can show the new claim
// as a candidate. A nil client is a no-op. On an error, answers cached before the new claim may be used until their
// TTL ends (60 s ±10 %); callers log it.
func ForgetSimilar(ctx context.Context, rdb *goredis.Client, n ns.NS) error {
	if rdb == nil {
		return nil
	}
	gen := ids.NewULID()
	return boundedRedis(ctx, forgetTimeout, func(ctx context.Context) error {
		return rdb.Set(ctx, SimilarGenKey(n), gen, GenTTL).Err()
	})
}
