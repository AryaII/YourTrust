package lookup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	goredis "github.com/redis/go-redis/v9"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

const (
	// MaxExact is the most claims of an exact match (spec 13.1 result_type: 精确命中最多返回 3 条说法).
	MaxExact = 3
	// MaxCandidates is the most similar claims (spec 13.1 候选列表, LookupResponse.candidates maxItems).
	MaxCandidates = 5
	// DefaultTimeout bounds one lookup, so a slow database answers 503 quickly instead of hanging the side panel (E13).
	DefaultTimeout = 2 * time.Second
	// cacheTTL and emptyTTL are the lifetimes of a cached binding list (architecture 9.6: empty results 60 s only, so
	// a binding written while the DEL failed shows within a minute). Both get ±10% jitter (conventions §9).
	cacheTTL = 10 * time.Minute
	emptyTTL = 60 * time.Second
	// redisTimeout bounds each cache call (boundedRedis): the cache is an accelerator, a slow Redis must not eat the
	// lookup budget.
	redisTimeout = 200 * time.Millisecond
)

// Config holds the config_params lookupClaims reads before it touches PostgreSQL.
type Config struct {
	Threshold     float64         // lookup.similarity_threshold, in (0, 1]
	MaxCandidates int             // lookup.max_candidates, clamped to 1..MaxCandidates
	StripParams   []string        // lookup.strip_params
	Unverifiable  map[string]bool // domain hashes of lookup.unverifiable_domains (E56)
}

// ConfigSource loads Config; production reads config_params through platform/params (30 s cache).
type ConfigSource interface {
	Load(ctx context.Context) (Config, error)
}

// ParamsConfig is the production ConfigSource.
type ParamsConfig struct{ Params *params.Reader }

// Load implements ConfigSource.
func (p ParamsConfig) Load(ctx context.Context) (Config, error) {
	var cfg Config
	if err := p.Params.JSON(ctx, "lookup.similarity_threshold", &cfg.Threshold); err != nil {
		return Config{}, fmt.Errorf("config lookup.similarity_threshold: %w", err)
	}
	var maxC int
	if err := p.Params.JSON(ctx, "lookup.max_candidates", &maxC); err != nil {
		return Config{}, fmt.Errorf("config lookup.max_candidates: %w", err)
	}
	cfg.MaxCandidates = maxC
	if err := p.Params.JSON(ctx, "lookup.strip_params", &cfg.StripParams); err != nil {
		return Config{}, fmt.Errorf("config lookup.strip_params: %w", err)
	}
	var domains []string
	if err := p.Params.JSON(ctx, "lookup.unverifiable_domains", &domains); err != nil {
		return Config{}, fmt.Errorf("config lookup.unverifiable_domains: %w", err)
	}
	cfg.Unverifiable = DomainHashes(domains)
	return cfg.normalized()
}

// normalized checks the threshold and clamps the candidate count, and makes an absent strip list mean "strip no
// configured key" (utm_* keys are always stripped), not DefaultStripParams.
func (c Config) normalized() (Config, error) {
	if c.Threshold <= 0 || c.Threshold > 1 {
		return Config{}, fmt.Errorf("config lookup.similarity_threshold out of (0, 1]: %v", c.Threshold)
	}
	c.MaxCandidates = min(max(c.MaxCandidates, 1), MaxCandidates)
	if c.StripParams == nil {
		c.StripParams = []string{}
	}
	return c, nil
}

// DomainHashes returns the domain_hash of every domain in the list (lookup.unverifiable_domains), computed exactly as
// for a page: the host of https://<domain>/ after URL normalisation (lower case, punycode, no leading www.). An entry
// that is not a valid host is skipped. A listed domain covers that host only, not its subdomains: a request without
// url carries only the hash of its host, so a suffix rule could not be applied the same way to both kinds of request.
func DomainHashes(domains []string) map[string]bool {
	out := make(map[string]bool, len(domains))
	for _, d := range domains {
		n, err := NormalizeURL("https://"+d+"/", []string{})
		if err != nil || n.Host == "" {
			continue
		}
		out[n.DomainHash] = true
	}
	return out
}

// Input is one validated lookup request.
type Input struct {
	URL        *NormalizedURL // nil: no url sent (E12), or the normalised URL is longer than 2048 characters (E24)
	DomainHash string         // as sent; the server's own hash of URL wins when URL is set
	Title      string         // may be empty (E25)
	Snippet    string         // may be empty (E25); never stored or logged
}

// Service answers lookupClaims.
type Service struct {
	Claims Claims
	Redis  *goredis.Client // optional cache of the bindings of a URL and of similar answers; nil or down → PostgreSQL only
	NS     ns.NS
	Log    *slog.Logger
	// SimilarGate bounds the similar-step queries of this process (NewSimilarGate(MaxSimilarQueries)); nil = no bound.
	SimilarGate chan struct{}

	flights flightGroup // one similar query per key at a time (similar.go); Service is used by pointer
}

// Lookup runs the steps of architecture 9.6: the unverifiable-domain list (E56), the exact match on url_hash with
// folded claims left out (E26), then similar claims by pg_trgm above the threshold (E29); otherwise none. A failing
// database is 503 SERVICE_UNAVAILABLE (E13); a failing Redis is not an error.
func (s *Service) Lookup(ctx context.Context, cfg Config, in Input) (oapi.LookupResponse, error) {
	res := oapi.LookupResponse{
		ResultType: oapi.LookupResponseResultTypeNone, Exact: []oapi.ClaimSummary{},
		Candidates: []oapi.LookupCandidate{}, CanCreate: true,
	}
	dh := in.DomainHash
	if in.URL != nil {
		h := in.URL.URLHash
		res.UrlHash = &h
		dh = in.URL.DomainHash
	}
	if cfg.Unverifiable[dh] {
		res.ResultType, res.CanCreate = oapi.LookupResponseResultTypeUnverifiable, false
		return res, nil
	}
	if in.URL != nil {
		ids, err := s.boundIDs(ctx, in.URL.URLHash)
		if err != nil {
			return res, unavailable(err)
		}
		if len(ids) > 0 {
			exact, err := s.Claims.Summaries(ctx, ids, MaxExact)
			if err != nil {
				return res, unavailable(err)
			}
			if len(exact) > 0 { // every bound claim folded → treated as a miss (E26)
				res.ResultType, res.Exact = oapi.LookupResponseResultTypeExact, exact
				return res, nil
			}
		}
	}
	tc, sc := Chunks(in.Title, in.Snippet)
	if len(tc)+len(sc) == 0 { // no title and no snippet: URL match only (E25)
		return res, nil
	}
	cands, err := s.similar(ctx, SimilarQuery{TitleChunks: tc, SnippetChunks: sc, Threshold: cfg.Threshold, Limit: cfg.MaxCandidates})
	if err != nil {
		if !similarSkipped(err) {
			return res, unavailable(err)
		}
		// CI-B-036 (1): the gate is full or the similar step ran out of time. 200 with what there is: result_type
		// follows the exact match (none here: an exact match has returned above), candidates empty, can_create as
		// is. The client says that related claims are not available now, not that nothing was found. Nothing is
		// cached for this answer: the similar cache stores only a finished query (similar.go).
		if !errors.Is(err, ErrLookupBusy) {
			s.warn(ctx, "lookup similar step timed out, answering without candidates", err)
		}
		unavail := true
		res.SimilarUnavailable = &unavail
		return res, nil
	}
	for i, c := range cands {
		if i == cfg.MaxCandidates || c.Similarity < cfg.Threshold { // defence in depth: E29 never shows a low score
			break
		}
		res.Candidates = append(res.Candidates, oapi.LookupCandidate{Claim: c.Claim, Similarity: float32(c.Similarity), Rank: i + 1,
			Basis: oapi.LookupCandidateBasis(c.Basis)}) // the part the best similarity came from (CI-B-008 (1), required)
	}
	if len(res.Candidates) > 0 {
		res.ResultType = oapi.LookupResponseResultTypeRelated
	}
	return res, nil
}

// similarSkipped reports whether the similar step failed because it could not run now rather than because the
// database failed: the gate was full (ErrLookupBusy), or the step ran out of time (its query with the pool wait, the
// wait for another lookup's query of the same page, or the read of cached candidates). Such a lookup answers 200 with
// similar_unavailable (CI-B-036 (1)). A panic in the query or any other database error stays 503 (E13).
// The error itself decides, not ctx.Err(): a database error or a panic that happens to arrive after the deadline is
// still a failure (review of this PR).
func similarSkipped(err error) bool {
	return errors.Is(err, ErrLookupBusy) || errors.Is(err, context.DeadlineExceeded) || pgconn.Timeout(err)
}

// unavailable maps a database failure or the lookup timeout outside the similar step to 503 (E13: the side panel
// shows 暂时无法查询).
func unavailable(err error) error { return yterr.ErrUnavailable.Wrap(err) }

// boundIDs returns the claim ids bound to urlHash: from Redis when cached, else from PostgreSQL, then cached.
// PostgreSQL stays the truth for everything that changes without a binding (folded state, counters, hot score):
// those are read fresh by Summaries on every lookup.
//
// Cache-aside race: a lookup that read PostgreSQL before a binding committed must not write the old list back after
// the writer's ForgetURL. The lookup reads the generation together with the entry (one MGET) and writes back with
// setIfGen, which stores the list only if the generation has not moved since.
func (s *Service) boundIDs(ctx context.Context, urlHash string) ([]string, error) {
	key, genKey := CacheKey(s.NS, urlHash), GenKey(s.NS, urlHash)
	cacheUp, gen := s.Redis != nil, ""
	if cacheUp {
		var vals []any
		err := boundedRedis(ctx, redisTimeout, func(ctx context.Context) error {
			var err error
			vals, err = s.Redis.MGet(ctx, key, genKey).Result()
			return err
		})
		if err != nil {
			cacheUp = false // Redis down: do not wait for it a second time on the write-back
			s.warn(ctx, "lookup cache unavailable, reading PostgreSQL", err)
		} else {
			if g, ok := vals[1].(string); ok {
				gen = g
			}
			if raw, ok := vals[0].(string); ok {
				var ids []string
				if json.Unmarshal([]byte(raw), &ids) == nil {
					metrics.CacheResult(CacheName, true)
					return ids, nil
				}
				s.warn(ctx, "lookup cache: unreadable entry, reading PostgreSQL", nil)
			}
		}
	}
	metrics.CacheResult(CacheName, false) // not cached, unreadable, Redis down or not configured
	ids, err := s.Claims.BoundClaimIDs(ctx, urlHash)
	if err != nil {
		return nil, err
	}
	if ids == nil {
		ids = []string{}
	}
	if cacheUp {
		raw, _ := json.Marshal(ids) //nolint:errchkjson // a []string always marshals
		ttl := cacheTTL
		if len(ids) == 0 {
			ttl = emptyTTL
		}
		err := boundedRedis(ctx, redisTimeout, func(ctx context.Context) error {
			return setIfGen.Run(ctx, s.Redis, []string{key, genKey}, gen, raw, jitter(ttl).Milliseconds()).Err()
		})
		if err != nil {
			s.warn(ctx, "lookup cache: write failed", err)
		}
	}
	return ids, nil
}

// setIfGen stores ARGV[2] at KEYS[1] for ARGV[3] ms only while KEYS[2] (the generation) still equals ARGV[1] ("" for
// a missing key). Returns 1 when stored, 0 when a writer invalidated the URL in between.
var setIfGen = goredis.NewScript(`
local g = redis.call("GET", KEYS[2]) or ""
if g ~= ARGV[1] then return 0 end
redis.call("SET", KEYS[1], ARGV[2], "PX", ARGV[3])
return 1`)

// jitter spreads d by ±10% (conventions §9, avalanche guard).
func jitter(d time.Duration) time.Duration {
	return d + time.Duration((rand.Float64()*0.2-0.1)*float64(d)) //nolint:gosec // jitter, not security
}

// warn logs a cache problem without the URL, title or snippet (spec 13.1 privacy rules).
func (s *Service) warn(ctx context.Context, msg string, err error) {
	if s.Log == nil {
		return
	}
	if err != nil {
		s.Log.WarnContext(ctx, msg, "err", err.Error())
		return
	}
	s.Log.WarnContext(ctx, msg)
}
