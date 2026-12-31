package claim

// cache.go is the claim-page cache (NFR-CACHE, architecture 6): cache-aside in Redis for the part of getClaim that is
// the same for every viewer, with the three classic guards:
//   - penetration: a malformed id is 404 before any read (conventions §1), and an id that names no claim is cached as
//     a "missing" marker for missingTTL, so repeating it does not reach PostgreSQL again;
//   - breakdown: concurrent misses of one entry in this process share one PostgreSQL read (pageFlight);
//   - avalanche: every TTL gets ±10% jitter (conventions §9).
// PostgreSQL stays the truth: Redis down, slow or holding an unreadable entry → the page is read from PostgreSQL.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

const (
	// pageTTL is the life of a cached claim page. Every write that changes the page (vote, comment, evidence, binding)
	// deletes the entry after its commit; the TTL only bounds what no write deletes: hot_score and the counters on the
	// claims row that the minute job rewrites (FR-CL-1), and the creator's nickname. One minute matches that job.
	pageTTL = 60 * time.Second
	// missingTTL is the life of the marker of an id that names no claim (penetration guard). Short, although a ULID
	// that names nothing now cannot name a claim later unless a client invents it before the server does.
	missingTTL = 30 * time.Second
	// pageRedisTimeout bounds every Redis call of the page cache (boundedRedis).
	pageRedisTimeout = 200 * time.Millisecond
	// pageLoadTimeout bounds the shared PostgreSQL read of a miss. It runs on a context no single caller can cancel,
	// because other callers may be waiting for the same read.
	pageLoadTimeout = 2 * time.Second
)

// pageEntry is the cached part of a claim page: what every viewer sees alike. The viewer's own part (my_votes,
// whether stats are shown, allowed_actions) is added per request. One entry is read from one PostgreSQL snapshot.
type pageEntry struct {
	Missing         bool              `json:"missing,omitempty"` // no claim has this id
	Claim           oapi.ClaimSummary `json:"claim"`
	CreatorID       string            `json:"creator_id"`
	CreatorNickname string            `json:"creator_nickname"`
	Stats           oapi.ClaimStats   `json:"stats"`
	SourcesCount    int               `json:"sources_count"`
}

// decodePage reads a cached claim page. An entry written before CI-O-002 has no stats.dislike_count, one written
// before CI-O-003 no stats.partly_credible_count, one written before CI-C-010 no claim.sources_count,
// recent_participants or recent_evidence: it counts as unreadable, so the page is rebuilt from PostgreSQL
// (with the real counts, not a guessed 0) instead of being served without the field for up to pageTTL after a deploy.
func decodePage(raw string) (pageEntry, bool) {
	var e pageEntry
	if json.Unmarshal([]byte(raw), &e) != nil {
		return pageEntry{}, false
	}
	if !e.Missing && (e.Stats.DislikeCount == nil || e.Stats.PartlyCredibleCount == nil ||
		e.Claim.SourcesCount == nil || e.Claim.RecentParticipants == nil || e.Claim.RecentEvidence == nil) {
		return pageEntry{}, false
	}
	return e, true
}

// CacheStats counts how the claim-page cache answered, since the process started (hit rate = Hits / (Hits+Misses)).
// Loads ≤ Misses: concurrent misses of one entry share one load.
type CacheStats struct {
	Hits   int64 // answered from Redis
	Misses int64 // not in Redis, or Redis unavailable
	Loads  int64 // PostgreSQL reads of a page
}

type cacheCounters struct{ hits, misses, loads atomic.Int64 }

// PageStats returns the counters of the claim-page cache.
func (s *Service) PageStats() CacheStats {
	return CacheStats{Hits: s.counters.hits.Load(), Misses: s.counters.misses.Load(), Loads: s.counters.loads.Load()}
}

// page returns the cached part of the page of claimID: from Redis when cached, else from PostgreSQL (one read per
// entry and generation in this process, however many callers miss at once), then written back.
//
// Cache-aside race: a reader that loaded the page before a write committed must not store the old page after the
// writer's ForgetClaim. The reader reads the generation with the entry (one MGET) and writes back with
// setIfGenScript, which stores only while the generation has not moved. The flight key includes the generation, so a
// request that starts after a ForgetClaim never joins a read that started before it (read-your-writes for the voter).
func (s *Service) page(ctx context.Context, claimID string) (pageEntry, error) {
	key, genKey := PageCacheKey(s.NS, claimID), PageGenKey(s.NS, claimID)
	cacheUp, gen := s.Redis != nil, ""
	if cacheUp {
		var vals []any
		err := boundedRedis(ctx, pageRedisTimeout, func(ctx context.Context) error {
			var err error
			vals, err = s.Redis.MGet(ctx, key, genKey).Result()
			return err
		})
		if err != nil {
			cacheUp = false // do not wait for it a second time on the write-back
			s.warn(ctx, "claim cache unavailable, reading PostgreSQL", err)
		} else {
			if g, ok := vals[1].(string); ok {
				gen = g
			}
			if raw, ok := vals[0].(string); ok {
				if e, ok := decodePage(raw); ok {
					s.counters.hits.Add(1)
					metrics.CacheResult(CacheNamePage, true)
					return e, nil
				}
				s.warn(ctx, "claim cache: unreadable entry, reading PostgreSQL", nil)
			}
		}
	}
	s.counters.misses.Add(1)
	metrics.CacheResult(CacheNamePage, false) // not cached, unreadable, Redis down or not configured: as PageStats
	return s.pageFlight.do(ctx, claimID+"|"+gen, func() (pageEntry, error) {
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pageLoadTimeout)
		defer cancel()
		s.counters.loads.Add(1)
		e, err := s.loadPage(lctx, claimID)
		if err != nil {
			return pageEntry{}, err
		}
		if cacheUp {
			s.storePage(lctx, key, genKey, gen, e)
		}
		return e, nil
	})
}

// storePage writes e back unless a writer invalidated the claim since gen was read. A failure is only logged.
func (s *Service) storePage(ctx context.Context, key, genKey, gen string, e pageEntry) {
	raw, err := json.Marshal(e)
	if err != nil {
		s.warn(ctx, "claim cache: encode failed", err)
		return
	}
	ttl := pageTTL
	if e.Missing {
		ttl = missingTTL
	}
	err = boundedRedis(ctx, pageRedisTimeout, func(ctx context.Context) error {
		return setIfGenScript.Run(ctx, s.Redis, []string{key, genKey}, gen, raw, jitter(ttl).Milliseconds()).Err()
	})
	if err != nil {
		s.warn(ctx, "claim cache: write failed", err)
	}
}

// loadPage reads the cached part of a claim page from PostgreSQL, in one read-only REPEATABLE READ transaction so the
// parts agree with each other. An unknown id is a Missing entry, not an error (it is cached too). The vote, evidence
// and comment counts are counted from the rows; the columns on claims are the hot-list job's copies (CI-B-003 (5)).
func (s *Service) loadPage(ctx context.Context, claimID string) (pageEntry, error) {
	var e pageEntry
	err := s.readTx(ctx, func(tx pgx.Tx) error {
		db := claimdb.New(tx)
		row, err := db.GetClaim(ctx, claimID)
		if errors.Is(err, pgx.ErrNoRows) {
			e.Missing = true
			return nil
		}
		if err != nil {
			return fmt.Errorf("get claim: %w", err)
		}
		stats, err := s.Votes.Stats(ctx, tx, claimID)
		if err != nil {
			return err
		}
		comments, err := db.CountVisibleComments(ctx, claimID)
		if err != nil {
			return fmt.Errorf("count comments: %w", err)
		}
		evidences, err := db.CountActiveEvidences(ctx, claimID)
		if err != nil {
			return fmt.Errorf("count evidences: %w", err)
		}
		nick, err := s.Users.Nickname(ctx, tx, row.CreatorID)
		if err != nil {
			return fmt.Errorf("creator nickname: %w", err)
		}
		e.Claim = summary(claimdb.InsertClaimRow{
			ID: row.ID, Title: row.Title, Domain: row.Domain, Status: row.Status, VerdictState: row.VerdictState,
			Verdict: row.Verdict, VoteCount: row.VoteCount, EvidenceCount: row.EvidenceCount, CommentCount: row.CommentCount,
			HotScore: row.HotScore, LastActivityAt: row.LastActivityAt, CreatedAt: row.CreatedAt,
		})
		// every vote row counts, a dislike (CI-O-002) and a partly_credible vote (CI-O-003) too, as claims.vote_count
		// of the hot job does
		e.Claim.VoteCount = stats.LikeCount + stats.CredibleCount + stats.NotCredibleCount
		if stats.DislikeCount != nil {
			e.Claim.VoteCount += *stats.DislikeCount
		}
		if stats.PartlyCredibleCount != nil {
			e.Claim.VoteCount += *stats.PartlyCredibleCount
		}
		e.Claim.CommentCount = int(comments)
		e.Claim.EvidenceCount = int(evidences)
		e.CreatorID, e.CreatorNickname = row.CreatorID, nick
		e.Stats = stats
		// sources_count, recent_participants, recent_evidence (CI-C-010): the same numbers a list shows, from this
		// snapshot; the rolling window is as old as the entry (pageTTL at most)
		cnt, err := loadCounts(ctx, tx, s.Votes, []string{claimID}, s.Clock.Now())
		if err != nil {
			return err
		}
		cnt[claimID].apply(&e.Claim)
		e.SourcesCount = cnt[claimID].Sources
		return nil
	})
	return e, err
}

// setIfGenScript stores ARGV[2] at KEYS[1] for ARGV[3] ms only while KEYS[2] (the generation) still equals ARGV[1]
// ("" for a missing key). Returns 1 when stored, 0 when a writer invalidated the claim in between.
var setIfGenScript = goredis.NewScript(`
local g = redis.call("GET", KEYS[2]) or ""
if g ~= ARGV[1] then return 0 end
redis.call("SET", KEYS[1], ARGV[2], "PX", ARGV[3])
return 1`)

// forgetClaim sets the generation of claimID to a fresh ULID and deletes its cached page in one MULTI. nil client:
// no-op. A fresh ULID, not INCR: after the generation key expired, INCR would start again at "1" and a reader that
// saw "1" just before the expiry would pass the compare-and-set with a page read before this write (ABA).
func forgetClaim(ctx context.Context, rdb *goredis.Client, n ns.NS, claimID string) error {
	if rdb == nil {
		return nil
	}
	gen := ids.NewULID()
	return boundedRedis(ctx, forgetTimeout, func(ctx context.Context) error {
		_, err := rdb.TxPipelined(ctx, func(p goredis.Pipeliner) error {
			p.Set(ctx, PageGenKey(n, claimID), gen, PageGenTTL)
			p.Del(ctx, PageCacheKey(n, claimID), CountsKey(n, claimID)) // the list counts too (counts.go)
			return nil
		})
		return err
	})
}

// jitter spreads d by ±10% (conventions §9, avalanche guard: entries written together do not expire together).
func jitter(d time.Duration) time.Duration {
	return d + time.Duration((rand.Float64()*0.2-0.1)*float64(d)) //nolint:gosec // jitter, not security
}

// errRedisSlow is returned when Redis did not answer within the bound.
var errRedisSlow = errors.New("redis did not answer in time")

// boundedRedis runs fn and stops waiting for it after d. A context deadline alone is not enough: the platform client
// does not set ContextTimeoutEnabled, so go-redis v9 ignores it on the socket and waits for its own read timeout
// (3 s, with retries). fn gets a context with the deadline anyway; a call that outlives d finishes in the background
// within the client's own timeouts, and its result is dropped.
//
// The goroutine sends its result before it cancels, so when the deadline channel is closed the result, if any, is
// already in done: a finished call is never reported as slow (TestNfrCache_BoundedRedisNeverTimesOutAFinishedCall).
// When the caller's own context ended first, its error is returned, not errRedisSlow (Redis is not to blame).
func boundedRedis(parent context.Context, d time.Duration, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(parent, d)
	done := make(chan error, 1)
	go func() {
		defer cancel()
		done <- fn(ctx)
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		select {
		case err := <-done:
			return err
		default:
			if err := parent.Err(); err != nil {
				return err
			}
			return errRedisSlow
		}
	}
}

// flight lets concurrent callers of one key share one call of fn (cache breakdown guard, like
// golang.org/x/sync/singleflight, which is not a direct dependency of this module). A waiter stops waiting when its
// own context ends; the call goes on for the others.
type flight[T any] struct {
	mu    sync.Mutex
	calls map[string]*flightCall[T]
}

type flightCall[T any] struct {
	done chan struct{}
	val  T
	err  error
	dups int // callers that joined; read by tests
}

// do runs fn once for key while a call of key is in flight; the others wait for its result. fn runs in its own
// goroutine, so every caller, the first one included, stops waiting when its own context ends while the call goes on
// for the others (fn bounds itself). A panic in fn becomes an error for every caller instead of a hang.
func (g *flight[T]) do(ctx context.Context, key string, fn func() (T, error)) (T, error) {
	g.mu.Lock()
	if g.calls == nil {
		g.calls = map[string]*flightCall[T]{}
	}
	c, ok := g.calls[key]
	if ok {
		c.dups++
	} else {
		c = &flightCall[T]{done: make(chan struct{})}
		g.calls[key] = c
		go g.run(key, c, fn)
	}
	g.mu.Unlock()
	select {
	case <-c.done:
		return c.val, c.err
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

func (g *flight[T]) run(key string, c *flightCall[T], fn func() (T, error)) {
	defer func() {
		if r := recover(); r != nil {
			var zero T
			c.val, c.err = zero, fmt.Errorf("flight %s: panic: %v", key, r)
		}
		g.finish(key, c)
	}()
	c.val, c.err = fn()
}

func (g *flight[T]) finish(key string, c *flightCall[T]) {
	g.mu.Lock()
	delete(g.calls, key)
	g.mu.Unlock()
	close(c.done)
}

// waiting returns how many callers have joined the call of key in flight (0 when none is in flight).
func (g *flight[T]) waiting(key string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if c, ok := g.calls[key]; ok {
		return c.dups
	}
	return 0
}
