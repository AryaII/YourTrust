package main

// Agent B: the hot-list job (FR-CL-1). Registered from init; main.go is not edited for new jobs.

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
	ytredis "github.com/AryaII/yourtrust/server/internal/platform/redis"
	"github.com/AryaII/yourtrust/server/internal/vote"
)

// hotFallbackEvery is the period when hot.recompute_seconds cannot be read (the seed is 60 s, spec: ≤ 1 minute).
const hotFallbackEvery = time.Minute

func init() {
	register(Job{Name: "hot-list", Run: runHotList})
}

// runHotList recomputes claims.hot_score and the Redis ZSET every hot.recompute_seconds until ctx ends. A failed run
// is logged and retried on the next tick; the list keeps its last good state meanwhile.
func runHotList(ctx context.Context, d Deps) error {
	rdb := ytredis.New(ytredis.Options{Addr: d.Cfg.RedisAddr, Username: d.Cfg.RedisUsername, Password: d.Cfg.RedisPassword})
	defer func() { _ = rdb.Close() }()
	clk := clock.Real{}
	p := params.New(d.Pool, clk)
	log := d.Log.With("job", "hot-list")
	j := &claim.HotJob{Pool: d.Pool, Redis: rdb, NS: ns.NS(d.Cfg.NS), Clock: clk, Votes: hotVotes{}, Params: p, Log: log}
	for {
		run, err := j.Recompute(ctx, nil)
		if err != nil && ctx.Err() == nil {
			log.ErrorContext(ctx, "hot list recompute failed", "err", err.Error())
		} else if err == nil {
			log.DebugContext(ctx, "hot list recomputed", "scanned", run.Scanned, "updated", run.Updated, "listed", run.Listed, "redis", run.Redis)
		}
		every := hotFallbackEvery
		if cfg, err := claim.LoadHotConfig(ctx, p); err == nil {
			every = cfg.Every
		}
		t := time.NewTimer(every)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// hotVotes adapts vote.Reader (module vote owns the votes table) to claim.HotVotes. It lives in cmd/ (the composition
// root), so neither module imports the other. The read runs on the job's transaction.
type hotVotes struct{ r vote.Reader }

var _ claim.HotVotes = hotVotes{}

func (v hotVotes) Activity(ctx context.Context, tx pgx.Tx, since time.Time, claimIDs []string) (map[string]claim.VoteActivity, error) {
	m, err := v.r.Activity(ctx, tx, since, claimIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]claim.VoteActivity, len(m))
	for id, a := range m {
		out[id] = claim.VoteActivity{Total: a.Total, Recent: a.Recent, LastAt: a.LastAt}
	}
	return out, nil
}
