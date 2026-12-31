package claim

// counts.go: the three activity counts of ClaimSummary (CI-C-010 (2)(3)), on every operation that returns one
// (getHotClaims, searchClaims, lookupClaims, getClaim, createClaim):
//   - sources_count: the pages bound to the claim (claim_sources), the number ClaimDetail.sources_count shows;
//   - recent_participants: distinct users who voted (cast or changed), commented or submitted evidence in the last
//     24 hours (rolling, not the calendar day); folded comments and evidence do not count (CI-B-009);
//   - recent_evidence: active evidence created in the last 24 hours.
//
// A list is filled with one query per count for the whole page (recent_participants takes two: the claim module's
// comments and evidence, and module vote's voters through Votes.RecentVoters, merged per claim in Go), never one per
// row. The result per claim sits in Redis (yt:claim:cnt:<id>) for countsTTL, behind the same generation guard as
// the claim page: every write that calls PageCache.Forget drops it too, so a write is visible on the next read. What
// no write drops is the rolling window moving on (an item turning 24 hours old), so a number can be up to countsTTL
// (+10% jitter, 66 s) behind the clock. Redis down or slow → PostgreSQL, every time. The counts do not depend on the
// viewer: a guest and a logged-in user, and the author of a folded claim, see the same numbers.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// RecentWindow is the rolling window of recent_participants and recent_evidence (CI-C-010 (3): the last 24 hours).
const RecentWindow = 24 * time.Hour

// countsTTL is the life of a cached count entry: the claim page's (pageTTL), so a list row and the claim page agree.
const countsTTL = pageTTL

// CountsKey is the Redis key of the cached counts of claimID (yt:claim:cnt:<id>; a ULID is never "cnt" or "gen").
func CountsKey(n ns.NS, claimID string) string { return n.RedisKey("claim", "cnt", claimID) }

// summaryCounts are the three counts of one claim.
type summaryCounts struct {
	Sources      int `json:"s"`
	Participants int `json:"p"`
	Evidence     int `json:"e"`
}

func (c summaryCounts) apply(s *oapi.ClaimSummary) {
	src, p, e := c.Sources, c.Participants, c.Evidence
	s.SourcesCount, s.RecentParticipants, s.RecentEvidence = &src, &p, &e
}

// SummaryCounts fills the counts of a page of ClaimSummary. Every field is required; Redis may be nil (no cache).
type SummaryCounts struct {
	Pool  *pgxpool.Pool
	Redis *goredis.Client
	NS    ns.NS
	Clock clock.Clock
	Votes Votes
	Log   *slog.Logger
}

// Fill sets sources_count, recent_participants and recent_evidence on every item. It opens its own read
// transaction, so the caller must not hold one (AGENTS.md §8).
func (c SummaryCounts) Fill(ctx context.Context, items []oapi.ClaimSummary) error {
	if len(items) == 0 {
		return nil
	}
	ids := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, it := range items {
		if !seen[it.Id] {
			seen[it.Id] = true
			ids = append(ids, it.Id)
		}
	}
	got, gens, cacheUp := c.cached(ctx, ids)
	var missing []string
	for _, id := range ids {
		_, ok := got[id]
		metrics.CacheResult(CacheNameCounts, ok) // one per distinct claim: the MGET reads one entry each
		if !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		var loaded map[string]summaryCounts
		err := readOnlyTx(ctx, c.Pool, func(tx pgx.Tx) error {
			var err error
			loaded, err = loadCounts(ctx, tx, c.Votes, missing, c.Clock.Now())
			return err
		})
		if err != nil {
			return err
		}
		if cacheUp {
			c.store(ctx, loaded, gens)
		}
		for id, v := range loaded {
			got[id] = v
		}
	}
	for i := range items {
		got[items[i].Id].apply(&items[i])
	}
	return nil
}

// cached reads the entries and generations of ids in one MGET. cacheUp is false when Redis is absent or failed.
func (c SummaryCounts) cached(ctx context.Context, ids []string) (got map[string]summaryCounts, gens map[string]string, cacheUp bool) {
	got, gens = make(map[string]summaryCounts, len(ids)), make(map[string]string, len(ids))
	if c.Redis == nil {
		return got, gens, false
	}
	keys := make([]string, 0, 2*len(ids))
	for _, id := range ids {
		keys = append(keys, CountsKey(c.NS, id), PageGenKey(c.NS, id))
	}
	var vals []any
	err := boundedRedis(ctx, pageRedisTimeout, func(ctx context.Context) error {
		var err error
		vals, err = c.Redis.MGet(ctx, keys...).Result()
		return err
	})
	if err != nil {
		c.warn(ctx, "claim counts: cache unavailable, reading PostgreSQL", err)
		return got, gens, false
	}
	for i, id := range ids {
		if g, ok := vals[2*i+1].(string); ok {
			gens[id] = g
		}
		raw, ok := vals[2*i].(string)
		if !ok {
			continue
		}
		var v summaryCounts
		if json.Unmarshal([]byte(raw), &v) != nil {
			c.warn(ctx, "claim counts: unreadable entry, reading PostgreSQL", nil)
			continue
		}
		got[id] = v
	}
	return got, gens, true
}

// store writes the loaded entries back in one pipeline; each is stored only while its generation is the one read
// before the load (setIfGenScript), so a load that raced a write does not outlive the writer's Forget.
func (c SummaryCounts) store(ctx context.Context, loaded map[string]summaryCounts, gens map[string]string) {
	err := boundedRedis(ctx, pageRedisTimeout, func(ctx context.Context) error {
		_, err := c.Redis.Pipelined(ctx, func(p goredis.Pipeliner) error {
			for id, v := range loaded {
				raw, err := json.Marshal(v)
				if err != nil {
					return err
				}
				setIfGenScript.Eval(ctx, p, []string{CountsKey(c.NS, id), PageGenKey(c.NS, id)}, gens[id], raw,
					jitter(countsTTL).Milliseconds())
			}
			return nil
		})
		return err
	})
	if err != nil {
		c.warn(ctx, "claim counts: cache write failed", err)
	}
}

func (c SummaryCounts) warn(ctx context.Context, msg string, err error) {
	if c.Log == nil {
		return
	}
	if err != nil {
		c.Log.WarnContext(ctx, msg, "err", err.Error())
		return
	}
	c.Log.WarnContext(ctx, msg)
}

// readOnlyTx runs fn in one read-only REPEATABLE READ transaction, so the counts of a page read one snapshot.
func readOnlyTx(ctx context.Context, pool *pgxpool.Pool, fn func(tx pgx.Tx) error) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return fmt.Errorf("begin read: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return fn(tx)
}

// loadCounts counts ids on tx: one query per count for all ids (two for the participants, merged here). Every id is
// in the result, with zeros when nothing matched.
func loadCounts(ctx context.Context, tx pgx.Tx, votes Votes, ids []string, now time.Time) (map[string]summaryCounts, error) {
	since := now.Add(-RecentWindow)
	db := claimdb.New(tx)
	out := make(map[string]summaryCounts, len(ids))
	for _, id := range ids {
		out[id] = summaryCounts{}
	}
	src, err := db.SourceCounts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("claim counts: sources: %w", err)
	}
	for _, r := range src {
		v := out[r.ClaimID]
		v.Sources = int(r.N)
		out[r.ClaimID] = v
	}
	ev, err := db.RecentEvidenceCounts(ctx, claimdb.RecentEvidenceCountsParams{ClaimIds: ids, Since: since})
	if err != nil {
		return nil, fmt.Errorf("claim counts: recent evidence: %w", err)
	}
	for _, r := range ev {
		v := out[r.ClaimID]
		v.Evidence = int(r.N)
		out[r.ClaimID] = v
	}
	people, err := db.RecentClaimParticipants(ctx, claimdb.RecentClaimParticipantsParams{ClaimIds: ids, Since: since})
	if err != nil {
		return nil, fmt.Errorf("claim counts: recent participants: %w", err)
	}
	voters, err := votes.RecentVoters(ctx, tx, ids, since)
	if err != nil {
		return nil, fmt.Errorf("claim counts: recent voters: %w", err)
	}
	users := make(map[string]map[string]bool, len(ids))
	add := func(claimID, userID string) {
		if users[claimID] == nil {
			users[claimID] = map[string]bool{}
		}
		users[claimID][userID] = true
	}
	for _, r := range people {
		add(r.ClaimID, r.UserID)
	}
	for claimID, us := range voters {
		for _, u := range us {
			add(claimID, u)
		}
	}
	for claimID, us := range users {
		if v, ok := out[claimID]; ok {
			v.Participants = len(us)
			out[claimID] = v
		}
	}
	return out, nil
}
