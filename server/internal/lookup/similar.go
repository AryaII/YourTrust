package lookup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// The similar step of a lookup miss is the most expensive read of the read path (S1 rerun 2027-01-01: SimilarClaims
// 190 ms on average at 100 000 claims, 600 misses a second offered, the pool of 24 full and every other route waiting
// for a connection). Three things keep it from taking the pool:
//
//  1. A cache of its answer in Redis (architecture 9.6 "Redis 缓存查询结果"): the ids, scores and bases of the
//     candidates for one set of chunks, threshold and limit. A hit reads the claims again by id (Summaries: folded
//     ones left out, counters fresh), so only the choice and order of the candidates come from the cache. A new
//     claim can change that choice: createClaim calls ForgetSimilar after its commit, which moves the generation, and
//     an entry of an older generation is a miss. So no cached answer hides a new claim, with two exceptions: a failed
//     ForgetSimilar (entries then end with similarTTL), and a lookup that joins a query started before the commit
//     (point 2; at most one query's time, and that answer is not stored). What can be older than the database is
//     the ranking among candidates of the same score, which breaks ties by hot_score: both their order and, at the
//     cut, which of them is last (the worker recomputes hot_score once a minute; an entry lives similarTTL, 60 s
//     ±10 %). A candidate folded since is dropped and nothing takes its place until the entry ends: a fold does not
//     exist yet; when it is built, it calls ForgetSimilar. Every createClaim empties the whole cache (one
//     generation), so the entries live about as long as the time between two new claims, at most similarTTL.
//  2. One query per key at a time in a process (flightGroup): lookups of the same page that miss together wait for
//     the first one's answer instead of each running it.
//  3. A gate (SimilarGate, MaxSimilarQueries places per process): a lookup that finds it full does not queue for a
//     connection; it answers at once with 200, no candidates and similar_unavailable=true (ErrLookupBusy inside the
//     module; CI-B-036 (1)), and so does a lookup whose similar step ran out of time. The exact match of a bound URL
//     is answered before the gate and never refused by it.

// MaxSimilarQueries is how many similar-step queries one process runs in PostgreSQL at one time: far below the pool
// (24 connections in the load test), so the other routes still find a connection while every lookup misses. One
// query costs 80 ms for one chunk at 100 000 claims and up to about 350 ms for a page of 13 chunks
// (internal/claim/testdata/explain_similar_large_seed.sql).
const MaxSimilarQueries = 4

// NewSimilarGate returns a gate for Service.SimilarGate with room for n queries.
func NewSimilarGate(n int) chan struct{} { return make(chan struct{}, n) }

// ErrLookupBusy: the similar step is at its bound (MaxSimilarQueries). It never reaches the client: Lookup answers
// 200 with similar_unavailable=true instead (CI-B-036 (1); before that decision it was 503 with Retry-After: 1).
var ErrLookupBusy = errors.New("lookup: similar gate full")

// SimilarCacheName is the similar step's cache in cache_requests_total{cache} (docs/conventions.md §8).
const SimilarCacheName = "lookup_similar"

// similarTTL is the lifetime of one cached similar answer (±10 % jitter, conventions §9).
const similarTTL = 60 * time.Second

// cachedSimilar is one cached similar answer: the generation it was read under and the candidates, best first.
type cachedSimilar struct {
	Gen   string          `json:"g"`
	Cands []cachedCandRef `json:"c"`
}

type cachedCandRef struct {
	ID    string  `json:"i"`
	Sim   float64 `json:"s"`
	Basis Basis   `json:"b"`
}

// similarKeyOf hashes what the answer depends on: threshold, limit and the chunks with their kind.
func similarKeyOf(q SimilarQuery) string {
	h := sha256.New()
	h.Write([]byte(strconv.FormatFloat(q.Threshold, 'g', -1, 64) + "|" + strconv.Itoa(q.Limit) + "|" +
		strconv.Itoa(len(q.TitleChunks)) + "\x00"))
	for _, c := range q.TitleChunks {
		h.Write([]byte(c + "\x00"))
	}
	for _, c := range q.SnippetChunks {
		h.Write([]byte(c + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// similar answers the similar step of a lookup: from the cache, or from PostgreSQL inside the gate, one query per key
// at a time.
func (s *Service) similar(ctx context.Context, q SimilarQuery) ([]Candidate, error) {
	key := similarKeyOf(q)
	gen, cached, cacheUp := s.readSimilar(ctx, key)
	if cached != nil {
		return s.fromCache(ctx, cached)
	}
	return s.flights.do(ctx, key, func(ctx context.Context) ([]Candidate, error) {
		if s.SimilarGate != nil {
			select {
			case s.SimilarGate <- struct{}{}:
				defer func() { <-s.SimilarGate }()
			default:
				return nil, ErrLookupBusy
			}
		}
		cands, err := s.Claims.Similar(ctx, q)
		if err != nil {
			return nil, err
		}
		if cacheUp {
			s.writeSimilar(ctx, key, gen, cands)
		}
		return cands, nil
	})
}

// readSimilar reads the entry of key and the generation in one MGET. It returns the generation seen, the entry when it
// belongs to that generation, and whether Redis answered.
func (s *Service) readSimilar(ctx context.Context, key string) (gen string, entry *cachedSimilar, up bool) {
	if s.Redis == nil {
		return "", nil, false
	}
	var vals []any
	err := boundedRedis(ctx, redisTimeout, func(ctx context.Context) error {
		var err error
		vals, err = s.Redis.MGet(ctx, SimilarKey(s.NS, key), SimilarGenKey(s.NS)).Result()
		return err
	})
	if err != nil {
		s.warn(ctx, "lookup similar cache unavailable, reading PostgreSQL", err)
		metrics.CacheResult(SimilarCacheName, false)
		return "", nil, false
	}
	if g, ok := vals[1].(string); ok {
		gen = g
	}
	if raw, ok := vals[0].(string); ok {
		var e cachedSimilar
		if json.Unmarshal([]byte(raw), &e) == nil && e.Gen == gen {
			metrics.CacheResult(SimilarCacheName, true)
			return gen, &e, true
		}
	}
	metrics.CacheResult(SimilarCacheName, false)
	return gen, nil, true
}

// writeSimilar stores cands under key while the generation is still gen (setIfGen): a lookup that read PostgreSQL
// before a new claim committed must not store its answer after the writer's ForgetSimilar.
func (s *Service) writeSimilar(ctx context.Context, key, gen string, cands []Candidate) {
	e := cachedSimilar{Gen: gen, Cands: make([]cachedCandRef, 0, len(cands))}
	for _, c := range cands {
		e.Cands = append(e.Cands, cachedCandRef{ID: c.Claim.Id, Sim: c.Similarity, Basis: c.Basis})
	}
	raw, _ := json.Marshal(e) //nolint:errchkjson // plain strings and numbers always marshal
	err := boundedRedis(ctx, redisTimeout, func(ctx context.Context) error {
		return setIfGen.Run(ctx, s.Redis, []string{SimilarKey(s.NS, key), SimilarGenKey(s.NS)}, gen, raw,
			jitter(similarTTL).Milliseconds()).Err()
	})
	if err != nil {
		s.warn(ctx, "lookup similar cache: write failed", err)
	}
}

// fromCache reads the cached candidates again by id, so a folded claim is left out (E26) and counters are fresh, and
// keeps the cached order.
func (s *Service) fromCache(ctx context.Context, e *cachedSimilar) ([]Candidate, error) {
	if len(e.Cands) == 0 {
		return nil, nil
	}
	idList := make([]string, len(e.Cands))
	for i, c := range e.Cands {
		idList[i] = c.ID
	}
	sums, err := s.Claims.Summaries(ctx, idList, len(idList))
	if err != nil {
		return nil, err
	}
	byID := make(map[string]oapi.ClaimSummary, len(sums))
	for _, c := range sums {
		byID[c.Id] = c
	}
	out := make([]Candidate, 0, len(e.Cands))
	for _, c := range e.Cands {
		if sum, ok := byID[c.ID]; ok {
			out = append(out, Candidate{Claim: sum, Similarity: c.Sim, Basis: c.Basis})
		}
	}
	return out, nil
}

// flightGroup lets one query per key run at a time in a process; the others wait for its answer (architecture 9.6:
// 回源用 singleflight). A waiter whose own context ends stops waiting. The leader's query keeps the deadline of the
// leader's request but not its cancellation: a client that closes the side panel does not turn the answer of every
// waiter into a 503, and the answer is still cached. A panic in the query gives the waiters an error (a 503), never an
// empty answer, and goes on in the leader.
type flightGroup struct {
	mu sync.Mutex
	m  map[string]*flight
}

type flight struct {
	done  chan struct{}
	cands []Candidate
	err   error
}

func (g *flightGroup) do(ctx context.Context, key string, fn func(context.Context) ([]Candidate, error)) ([]Candidate, error) {
	g.mu.Lock()
	if g.m == nil {
		g.m = map[string]*flight{}
	}
	if f, ok := g.m[key]; ok {
		g.mu.Unlock()
		select {
		case <-f.done:
			return f.cands, f.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f := &flight{done: make(chan struct{}), err: errFlightPanicked}
	g.m[key] = f
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.m, key)
		g.mu.Unlock()
		close(f.done)
	}()
	lctx, cancel := context.WithoutCancel(ctx), context.CancelFunc(func() {})
	if d, ok := ctx.Deadline(); ok {
		lctx, cancel = context.WithDeadline(lctx, d)
	}
	defer cancel()
	cands, err := fn(lctx) // on a panic f.err stays errFlightPanicked for the waiters
	f.cands, f.err = cands, err
	return cands, err
}

// errFlightPanicked is what the waiters of a query that panicked get.
var errFlightPanicked = errors.New("lookup: similar query panicked")
