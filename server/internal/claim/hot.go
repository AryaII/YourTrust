package claim

// hot.go: the hot list (热点榜, FR-CL-1). A job recomputes claims.hot_score with the spec 13.2 formula, together with
// the derived counters of claims (CI-B-003 (5), CI-B-004 (5)), and rebuilds the Redis ZSET yt:hot:claims from the
// top hot.top_n normal claims. getHotClaims reads the ZSET and falls back to claims.hot_score when Redis is down or
// the ZSET is not built (E35). PostgreSQL is the truth; the ZSET is a projection that the next run rebuilds.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// HotKey is the Redis ZSET of the hot list (conventions §10: yt:hot:claims, the one key without a TTL). Members are
// claim ids, scores are claims.hot_score. Equal scores come back newest id first, which is creation order because
// claim ids are ULIDs minted when the claim is created; PostgreSQL orders the same ties by created_at, then id.
func HotKey(n ns.NS) string { return n.RedisKey("hot", "claims") }

// hotUpdateBatch is the number of claims per UPDATE statement of a run; each statement commits on its own, so no
// claims row stays locked for the length of a whole run (votes and comments take FOR SHARE on it).
const hotUpdateBatch = 500

// HotConfig holds the hot.* config_params (spec 13.2 hot_score row; seeds in migration 0002). Read it before any
// transaction opens (AGENTS.md §8).
type HotConfig struct {
	WeightVote, WeightComment, WeightEvidence float64       // hot.weight_vote, hot.weight_comment, hot.weight_evidence
	Window                                    time.Duration // hot.window_hours: "new" means created within this window
	HalfLife                                  time.Duration // hot.half_life_hours
	Every                                     time.Duration // hot.recompute_seconds: the job period (≤ 1 minute)
	TopN                                      int           // hot.top_n: claims in the list
	PageSize                                  int           // hot.page_size
}

// MaxPage is the last page that can hold items (5 with the seeds: 100 claims, 20 per page).
func (c HotConfig) MaxPage() int { return (c.TopN + c.PageSize - 1) / c.PageSize }

// LoadHotConfig reads and checks every hot.* parameter (the job).
func LoadHotConfig(ctx context.Context, p *params.Reader) (HotConfig, error) {
	c, err := LoadHotListConfig(ctx, p)
	if err != nil {
		return HotConfig{}, err
	}
	keys := []string{"hot.weight_vote", "hot.weight_comment", "hot.weight_evidence", "hot.window_hours",
		"hot.half_life_hours", "hot.recompute_seconds"}
	v, err := ints(ctx, p, keys)
	if err != nil {
		return HotConfig{}, err
	}
	switch {
	case v[0] < 0 || v[1] < 0 || v[2] < 0:
		return HotConfig{}, errors.New("config hot.weight_*: must not be negative")
	case v[3] < 1 || v[3] > 24*365, v[4] < 1 || v[4] > 24*365:
		return HotConfig{}, errors.New("config hot.window_hours, hot.half_life_hours: must be 1 to 8760")
	case v[5] < 1 || v[5] > 60:
		return HotConfig{}, errors.New("config hot.recompute_seconds: must be 1 to 60 (the list lags at most 1 minute)")
	}
	c.WeightVote, c.WeightComment, c.WeightEvidence = float64(v[0]), float64(v[1]), float64(v[2])
	c.Window, c.HalfLife = time.Duration(v[3])*time.Hour, time.Duration(v[4])*time.Hour
	c.Every = time.Duration(v[5]) * time.Second
	return c, nil
}

// LoadHotListConfig reads and checks only what getHotClaims needs (hot.top_n, hot.page_size), so a bad job parameter
// (a weight, the period) breaks the next recompute, not the public home page.
func LoadHotListConfig(ctx context.Context, p *params.Reader) (HotConfig, error) {
	v, err := ints(ctx, p, []string{"hot.top_n", "hot.page_size"})
	if err != nil {
		return HotConfig{}, err
	}
	switch {
	case v[0] < 1 || v[0] > 1000:
		return HotConfig{}, errors.New("config hot.top_n: must be 1 to 1000")
	case v[1] < 1 || v[1] > MaxPageSize:
		return HotConfig{}, fmt.Errorf("config hot.page_size: must be 1 to %d", MaxPageSize)
	}
	return HotConfig{TopN: int(v[0]), PageSize: int(v[1])}, nil
}

func ints(ctx context.Context, p *params.Reader, keys []string) ([]int64, error) {
	v := make([]int64, len(keys))
	for i, k := range keys {
		n, err := p.Int(ctx, k)
		if err != nil {
			return nil, fmt.Errorf("config %s: %w", k, err)
		}
		v[i] = n
	}
	return v, nil
}

// HotScore is the spec 13.2 formula: (new votes × weight_vote + new comments × weight_comment + new evidence ×
// weight_evidence) × 0.5^(hours since the last participation ÷ half_life_hours), not negative, rounded to 2 decimals.
// A claim without new participation in the window scores 0. A last activity after now (clock skew) counts as now.
func HotScore(c HotConfig, votes, comments, evidences int64, last, now time.Time) float64 {
	base := float64(votes)*c.WeightVote + float64(comments)*c.WeightComment + float64(evidences)*c.WeightEvidence
	if base <= 0 {
		return 0
	}
	age := max(now.Sub(last), 0)
	return math.Round(base*math.Pow(0.5, age.Hours()/c.HalfLife.Hours())*100) / 100
}

// VoteActivity is the vote part of a claim's participation (module vote owns the votes table).
type VoteActivity struct {
	Total  int64     // all vote rows (claims.vote_count)
	Recent int64     // rows created within the window
	LastAt time.Time // latest vote write
}

// HotVotes is what the hot job needs from module vote; cmd/worker adapts vote.Reader. It reads on the job's
// transaction (claimIDs nil = every claim; a claim without votes is absent).
type HotVotes interface {
	Activity(ctx context.Context, tx pgx.Tx, since time.Time, claimIDs []string) (map[string]VoteActivity, error)
}

// HotJob recomputes the hot list. Running it twice at the same instant changes nothing: the second run finds every
// value equal, updates no row and writes the same ZSET.
type HotJob struct {
	Pool   *pgxpool.Pool
	Redis  *goredis.Client // nil = no ZSET (getHotClaims then reads PostgreSQL)
	NS     ns.NS
	Clock  clock.Clock
	Votes  HotVotes
	Params *params.Reader
	Log    *slog.Logger
}

// HotRun reports one run.
type HotRun struct {
	Scanned int  // claims read
	Updated int  // claims rows whose derived columns changed
	Listed  int  // claims in the ZSET
	Redis   bool // the ZSET was written
	Kept    bool // no rebuild: the ZSET was left as it is, or only raised the scores of touched members (listPatch)
}

// hotTouched is what a run knows about each claim it read, after the recompute (listPatch).
type hotTouched struct {
	id     string
	normal bool    // status 'normal': only normal claims are in the list
	score  float64 // hot_score after this run
}

// hotRow is one claim's recomputed derived columns.
type hotRow struct {
	id                         string
	score                      float64
	votes, comments, evidences int32
	last                       time.Time
}

// hotRecomputeMu serialises every Recompute of the process: the minute job and the hot-score-updater consumer run in
// one worker, and two overlapping runs could otherwise commit an older snapshot's scores, or EXEC an older top list
// into the ZSET, after a newer run (a lost update until the next run). With one run at a time, each run reads a
// snapshot taken after the previous run's writes, so the last write reflects the newest committed rows. Several
// worker processes are not covered (one worker in compose; README "Hot list").
var hotRecomputeMu sync.Mutex

// hotZSetExact holds, per ZSET key, whether this process's last write of the ZSET succeeded, so that the ZSET is the
// top hot.top_n of PostgreSQL as of that write, changed since only by the patches of listPatch.
// Guarded by hotRecomputeMu. A new process, or a failed write, starts from false: the next run rebuilds.
var hotZSetExact = map[string]bool{}

// Recompute runs the job over every claim (claimIDs nil, the minute job) or over the given claims only (the claims an
// event touched, the hot-score-updater). The minute job always rebuilds the ZSET from the top hot.top_n of PostgreSQL.
// A run over given claims rebuilds it too, unless listPatch proves that the set of the top hot.top_n did not change
// (run.Kept): then the ZSET is left as it is or only the touched members' scores are raised in place, which is the
// list a rebuild would write, without reading 100 rows and rewriting the ZSET once per vote or comment. A Redis
// failure is logged and leaves PostgreSQL updated (getHotClaims falls back to it, E35); it is not an error.
func (j *HotJob) Recompute(ctx context.Context, claimIDs []string) (HotRun, error) {
	var run HotRun
	cfg, err := LoadHotConfig(ctx, j.Params) // before any transaction (AGENTS.md §8)
	if err != nil {
		return run, err
	}
	hotRecomputeMu.Lock()
	defer hotRecomputeMu.Unlock()
	now := j.Clock.Now()
	rows, touched, err := j.read(ctx, cfg, now, claimIDs)
	if err != nil {
		return run, err
	}
	run.Scanned = len(touched)
	key := HotKey(j.NS)
	// Whether the ZSET was exact before this run; from the first UPDATE on it is not known to be until a ZSET write
	// below succeeds (an UPDATE batch that fails leaves the earlier batches committed and the ZSET behind them).
	exact := hotZSetExact[key]
	if len(rows) > 0 {
		hotZSetExact[key] = false
	}
	q := claimdb.New(j.Pool)
	for start := 0; start < len(rows); start += hotUpdateBatch {
		b := rows[start:min(start+hotUpdateBatch, len(rows))]
		p := claimdb.UpdateHotColumnsParams{}
		for _, r := range b {
			p.Ids = append(p.Ids, r.id)
			p.HotScores = append(p.HotScores, r.score)
			p.VoteCounts = append(p.VoteCounts, r.votes)
			p.CommentCounts = append(p.CommentCounts, r.comments)
			p.EvidenceCounts = append(p.EvidenceCounts, r.evidences)
			p.LastActivity = append(p.LastActivity, r.last)
		}
		n, err := q.UpdateHotColumns(ctx, p)
		if err != nil {
			return run, fmt.Errorf("hot: update: %w", err)
		}
		run.Updated += int(n)
	}
	if j.Redis == nil {
		return run, nil
	}
	if claimIDs != nil && exact {
		if raise, ok := j.listPatch(ctx, cfg, touched); ok {
			var err error
			if len(raise) > 0 { // XX: only members that are there, in one command (atomic, as writeZSet's MULTI/EXEC)
				err = j.Redis.ZAddXX(ctx, key, raise...).Err()
			}
			if err == nil {
				hotZSetExact[key] = true
				run.Kept, run.Redis = true, len(raise) > 0
				return run, nil
			}
			// the raise failed: rebuild below (hotZSetExact turns false until a write succeeds)
		}
	}
	// Not known to be exact until the write below succeeds.
	hotZSetExact[key] = false
	top, err := q.HotClaims(ctx, claimdb.HotClaimsParams{Off: 0, Lim: int32(cfg.TopN)}) //nolint:gosec // TopN ≤ 1000
	if err != nil {
		return run, fmt.Errorf("hot: top: %w", err)
	}
	if err := j.writeZSet(ctx, top); err != nil {
		// The key has no TTL: if Redis still serves reads (a read-only replica after failover, maxmemory with
		// noeviction), an old list would be served for ever. Try to drop it, so readers fall back to PostgreSQL.
		delErr := j.Redis.Del(ctx, HotKey(j.NS)).Err()
		if j.Log != nil {
			j.Log.WarnContext(ctx, "hot list: redis write failed, getHotClaims reads PostgreSQL", "err", err.Error(),
				"key_dropped", delErr == nil)
		}
		return run, nil
	}
	hotZSetExact[key] = true
	run.Listed, run.Redis = len(top), true
	return run, nil
}

// listPatch decides whether the ZSET can be brought to the top hot.top_n of PostgreSQL after a run over the touched
// claims without rebuilding it, and returns the members whose score to raise in place (none: the ZSET is already
// right). The caller knows the ZSET was exact before this run (hotZSetExact); only Recompute writes hot_score, one run
// at a time; a fold or a restore has its own event, which touches that claim; a new claim scores 0, which cannot enter
// a list whose lowest member scores above 0 (with a lowest score of 0 the answer is always a rebuild). So the list can
// change only through a touched claim. The set of the top hot.top_n stays the same when every touched claim either
//   - is in the ZSET, is normal, and its score did not go down: it was in the top and ranks no lower than before,
//     every other member keeps its score, so no one enters or leaves; its new score is the only difference (raise);
//   - is not in the ZSET, and is not normal or scores strictly below the lowest member of a full list (hot.top_n
//     members): it ranks after all of them (hot_score DESC comes first), so it does not enter and nothing leaves.
//
// Within the set, the ZSET orders by score as PostgreSQL does (equal scores: see HotKey). Anything else, or any Redis
// error, answers ok=false, and the caller rebuilds the ZSET as before.
func (j *HotJob) listPatch(ctx context.Context, cfg HotConfig, touched []hotTouched) (raise []goredis.Z, ok bool) {
	key := HotKey(j.NS)
	var card *goredis.IntCmd
	var lowest *goredis.ZSliceCmd
	scores := make([]*goredis.FloatCmd, len(touched))
	_, err := j.Redis.Pipelined(ctx, func(p goredis.Pipeliner) error {
		card = p.ZCard(ctx, key)
		lowest = p.ZRangeWithScores(ctx, key, 0, 0)
		for i, t := range touched {
			scores[i] = p.ZScore(ctx, key, t.id)
		}
		return nil
	})
	if err != nil && !errors.Is(err, goredis.Nil) { // Nil: a touched claim is not a member, read per command below
		return nil, false
	}
	// Exactly hot.top_n members: fewer is not a full list (any normal claim may enter), more means hot.top_n was
	// lowered since the last rebuild (a rebuild writes fewer members).
	if card.Err() != nil || lowest.Err() != nil || card.Val() != int64(cfg.TopN) || len(lowest.Val()) != 1 {
		return nil, false
	}
	floor := lowest.Val()[0].Score
	if floor <= 0 {
		// A claim created since the last rebuild scores 0 without any run (claim.created is not an event of this
		// group) and, being the newest, ranks above every older 0 member: a rebuild would list it. Only while the
		// lowest member scores above 0 can no untouched claim enter.
		return nil, false
	}
	for i, t := range touched {
		zscore, err := scores[i].Result()
		switch {
		case err == nil:
			if !t.normal || t.score < zscore {
				return nil, false
			}
			if t.score != zscore {
				raise = append(raise, goredis.Z{Score: t.score, Member: t.id})
			}
		case errors.Is(err, goredis.Nil):
			if t.normal && t.score >= floor {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	return raise, true
}

// read loads the inputs in one read-only REPEATABLE READ transaction (votes and the claim's own rows from one
// snapshot, the vote read on the same transaction) and returns the claims whose derived columns changed, in id order,
// and every claim read with its status and new score (listPatch).
func (j *HotJob) read(ctx context.Context, cfg HotConfig, now time.Time, claimIDs []string) (changed []hotRow, touched []hotTouched, err error) {
	since := now.Add(-cfg.Window)
	tx, err := j.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return nil, nil, fmt.Errorf("hot: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	votes, err := j.Votes.Activity(ctx, tx, since, claimIDs)
	if err != nil {
		return nil, nil, fmt.Errorf("hot: %w", err)
	}
	ids := claimIDs
	if ids == nil {
		ids = []string{}
	}
	in, err := claimdb.New(tx).HotInputs(ctx, claimdb.HotInputsParams{Since: since, EveryClaim: claimIDs == nil, ClaimIds: ids})
	if err != nil {
		return nil, nil, fmt.Errorf("hot: inputs: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, fmt.Errorf("hot: commit: %w", err)
	}
	for _, r := range in {
		v := votes[r.ID]
		last := latest(r.CreatedAt, v.LastAt, r.CommentLast, r.EvidenceLast, r.SourceLast) // CI-B-009 (2): a binding is participation
		h := hotRow{
			id: r.ID, score: HotScore(cfg, v.Recent, r.CommentRecent, r.EvidenceRecent, last, now),
			votes: clamp32(v.Total), comments: clamp32(r.CommentTotal), evidences: clamp32(r.EvidenceTotal), last: last,
		}
		if h.score != r.HotScore || h.votes != r.VoteCount || h.comments != r.CommentCount ||
			h.evidences != r.EvidenceCount || !h.last.Equal(r.LastActivityAt) {
			changed = append(changed, h)
		}
		touched = append(touched, hotTouched{id: r.ID, normal: r.Status == "normal", score: h.score})
	}
	return changed, touched, nil
}

// writeZSet replaces the ZSET in one MULTI/EXEC, so a reader sees the old list or the new one, never a mix. An empty
// top deletes the key (getHotClaims then reads PostgreSQL, which has no normal claim either).
func (j *HotJob) writeZSet(ctx context.Context, top []claimdb.HotClaimsRow) error {
	key := HotKey(j.NS)
	_, err := j.Redis.TxPipelined(ctx, func(p goredis.Pipeliner) error {
		p.Del(ctx, key)
		if len(top) > 0 {
			m := make([]goredis.Z, len(top))
			for i, r := range top {
				m[i] = goredis.Z{Score: r.HotScore, Member: r.ID}
			}
			p.ZAdd(ctx, key, m...)
		}
		return nil
	})
	return err
}

func latest(ts ...time.Time) time.Time {
	var m time.Time
	for _, t := range ts {
		if t.After(m) {
			m = t
		}
	}
	return m
}

func clamp32(n int64) int32 {
	if n > math.MaxInt32 {
		return math.MaxInt32
	}
	return int32(n) //nolint:gosec // bounded above; counts are never negative
}

// HotPage is one page of getHotClaims.
type HotPage struct {
	Items   []oapi.ClaimSummary
	Total   int // claims in the list (≤ hot.top_n)
	HasMore bool
}

// HotPage returns page (1-based) of the hot list: from the Redis ZSET, or from claims.hot_score when Redis is
// absent, fails or holds no list (E35). A claim folded since the last run is left out of a Redis page. cfg is read
// by the caller before this runs. states is verdict_filter (CI-C-010 (1)), nil = every state: the list (at most
// hot.top_n claims) is filtered before paging, so total and the pages are those of the filtered list.
func (s *Service) HotPage(ctx context.Context, cfg HotConfig, page int, states []string) (HotPage, error) {
	start := (min(page, cfg.MaxPage()+1) - 1) * cfg.PageSize
	n := max(min(cfg.PageSize, cfg.TopN-start), 0) // items this page may hold
	if states != nil {
		return s.hotFiltered(ctx, cfg, start, n, states)
	}
	if p, ok := s.hotFromRedis(ctx, cfg, start, n); ok {
		return s.hotRows(ctx, p)
	}
	return s.hotFromPG(ctx, cfg, start, n)
}

// hotRedisTimeout bounds the ZSET read: Redis is an accelerator, a slow one must not hold the home page (E35).
const hotRedisTimeout = 200 * time.Millisecond

// redisPage is the part of a page that the ZSET answers.
type redisPage struct {
	ids     []string
	total   int
	hasMore bool
}

// hotFromRedis reads a page of the ZSET and counts the read as one hit of hot_list, or one miss when PostgreSQL has
// to answer (Redis absent, failed, or no list built).
func (s *Service) hotFromRedis(ctx context.Context, cfg HotConfig, start, n int) (redisPage, bool) {
	p, ok := s.readHotZSet(ctx, cfg, start, n)
	metrics.CacheResult(CacheNameHot, ok)
	return p, ok
}

func (s *Service) readHotZSet(ctx context.Context, cfg HotConfig, start, n int) (redisPage, bool) {
	if s.Redis == nil {
		return redisPage{}, false
	}
	key := HotKey(s.NS)
	var card *goredis.IntCmd
	var rng *goredis.StringSliceCmd
	err := boundedRedis(ctx, hotRedisTimeout, func(ctx context.Context) error {
		_, err := s.Redis.Pipelined(ctx, func(p goredis.Pipeliner) error {
			card = p.ZCard(ctx, key)
			if n > 0 {
				rng = p.ZRevRange(ctx, key, int64(start), int64(start+n-1))
			}
			return nil
		})
		return err
	})
	if err != nil {
		if s.Log != nil {
			s.Log.WarnContext(ctx, "hot list: redis unavailable, reading PostgreSQL", "err", err.Error())
		}
		return redisPage{}, false
	}
	if card.Val() == 0 { // not built yet (or no normal claim): PostgreSQL answers either way
		return redisPage{}, false
	}
	total := min(int(card.Val()), cfg.TopN)
	p := redisPage{total: total, hasMore: n > 0 && start+n < total}
	if rng != nil {
		p.ids = rng.Val()
	}
	return p, true
}

// hotRows loads the claims of a Redis page in ZSET order, leaving out claims folded since the last run.
func (s *Service) hotRows(ctx context.Context, p redisPage) (HotPage, error) {
	out := HotPage{Items: []oapi.ClaimSummary{}, Total: p.total, HasMore: p.hasMore}
	if len(p.ids) == 0 {
		return out, nil
	}
	rows, err := claimdb.New(s.Pool).ClaimSummariesByIDs(ctx, claimdb.ClaimSummariesByIDsParams{Ids: p.ids, Lim: int32(len(p.ids))}) //nolint:gosec // ≤ page size
	if err != nil {
		return out, fmt.Errorf("hot list: claims: %w", err)
	}
	byID := make(map[string]oapi.ClaimSummary, len(rows))
	for _, r := range rows {
		byID[r.ID] = summary(claimdb.InsertClaimRow(r))
	}
	for _, id := range p.ids {
		if c, ok := byID[id]; ok {
			out.Items = append(out.Items, c)
		}
	}
	return out, nil
}

// hotFiltered is a page of the hot list filtered by verdict_state. From Redis: the whole ZSET (hot.top_n ids at
// most), their rows in one query, the normal claims of those states kept in ZSET order, then the page cut from them.
// From PostgreSQL (Redis absent, failing or empty, E35): the same filter on the top hot.top_n claims in SQL, page and
// total from one snapshot. Either way a folded claim is not in the list and not in total.
func (s *Service) hotFiltered(ctx context.Context, cfg HotConfig, start, n int, states []string) (HotPage, error) {
	all, ok := s.hotFromRedis(ctx, cfg, 0, cfg.TopN)
	if !ok {
		return s.hotFilteredFromPG(ctx, cfg, start, n, states)
	}
	out := HotPage{Items: []oapi.ClaimSummary{}}
	if len(all.ids) == 0 {
		return out, nil
	}
	rows, err := claimdb.New(s.Pool).ClaimSummariesByIDs(ctx, claimdb.ClaimSummariesByIDsParams{Ids: all.ids, Lim: int32(len(all.ids))}) //nolint:gosec // ≤ hot.top_n
	if err != nil {
		return out, fmt.Errorf("hot list: claims: %w", err)
	}
	byID := make(map[string]claimdb.ClaimSummariesByIDsRow, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	var list []oapi.ClaimSummary
	for _, id := range all.ids {
		if r, ok := byID[id]; ok && inStates(states, r.VerdictState) {
			list = append(list, summary(claimdb.InsertClaimRow(r)))
		}
	}
	out.Total = len(list)
	if n > 0 && start < len(list) {
		end := min(start+n, len(list))
		out.Items = append(out.Items, list[start:end]...)
		out.HasMore = end < len(list)
	}
	return out, nil
}

func (s *Service) hotFilteredFromPG(ctx context.Context, cfg HotConfig, start, n int, states []string) (HotPage, error) {
	out := HotPage{Items: []oapi.ClaimSummary{}}
	err := s.readTx(ctx, func(tx pgx.Tx) error {
		q := claimdb.New(tx)
		top := int32(cfg.TopN) //nolint:gosec // TopN ≤ 1000
		total, err := q.CountHotClaimsFiltered(ctx, claimdb.CountHotClaimsFilteredParams{Top: top, States: states})
		if err != nil {
			return fmt.Errorf("hot list: count: %w", err)
		}
		out.Total = int(total)
		if n == 0 {
			return nil
		}
		rows, err := q.HotClaimsFiltered(ctx, claimdb.HotClaimsFilteredParams{
			Top: top, States: states, Off: int32(start), Lim: int32(n), //nolint:gosec // ≤ TopN
		})
		if err != nil {
			return fmt.Errorf("hot list: %w", err)
		}
		for _, r := range rows {
			out.Items = append(out.Items, summary(claimdb.InsertClaimRow(r)))
		}
		out.HasMore = start+n < out.Total
		return nil
	})
	return out, err
}

// hotFromPG reads the page and the total from one snapshot (REPEATABLE READ), as searchClaims does.
func (s *Service) hotFromPG(ctx context.Context, cfg HotConfig, start, n int) (HotPage, error) {
	out := HotPage{Items: []oapi.ClaimSummary{}}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return out, fmt.Errorf("hot list: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := claimdb.New(tx)
	total, err := q.CountHotClaims(ctx, int32(cfg.TopN)) //nolint:gosec // TopN ≤ 1000
	if err != nil {
		return out, fmt.Errorf("hot list: count: %w", err)
	}
	out.Total = int(total)
	if n > 0 {
		rows, err := q.HotClaims(ctx, claimdb.HotClaimsParams{Off: int32(start), Lim: int32(n)}) //nolint:gosec // ≤ TopN
		if err != nil {
			return out, fmt.Errorf("hot list: %w", err)
		}
		for _, r := range rows {
			out.Items = append(out.Items, summary(claimdb.InsertClaimRow(r)))
		}
		out.HasMore = start+n < out.Total
	}
	return out, nil
}
