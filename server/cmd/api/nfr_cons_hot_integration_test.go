//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	kgo "github.com/segmentio/kafka-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
	"github.com/AryaII/yourtrust/server/internal/vote"
)

// NFR-CONS part (b) (PRD 9 一致性: 热度、统计最终一致，延迟 ≤ 5 秒; CI-A-008 (1)): after a burst of votes of every kind
// (like, dislike, the three credibility values, changes between them, removeLike), the claim statistics and the hot
// list agree with the PostgreSQL rows within 5 seconds. The path is the production one: castVote and removeLike on the
// cmd/api wiring write vote rows and vote.cast outbox rows; the outbox relay publishes them to Kafka; the
// hot-score-updater handler (claim.HotUpdater, as cmd/worker runs it) recomputes the touched claim into claims.hot_score
// and the Redis ZSET; getClaim and getHotClaims answer through their caches. The expected values are counted here from
// the rows with SQL of this test, not taken from the code under test.

// consHotLockKey is the advisory lock every test that drives the outbox relay takes (same number as in
// internal/platform/kafka and cmd/worker): a relay pass claims every pending row, so two such tests must not overlap.
const consHotLockKey int64 = 0x79742d72656c7474 // "yt-reltt"

// consNoSend acknowledges every message without sending it: it clears the backlog other test packages left pending,
// so this test's rows are not queued behind thousands of unrelated ones.
type consNoSend struct{}

func (consNoSend) Produce(_ context.Context, m []kafka.Message) []error { return make([]error, len(m)) }
func (consNoSend) Close() error                                         { return nil }

// partitionFetcher reads one partition from a fixed offset without a consumer group (a new group would start at the
// first offset and replay the whole topic); Commit is a no-op.
type partitionFetcher struct{ r *kgo.Reader }

func (f partitionFetcher) Fetch(ctx context.Context) (kafka.Record, error) {
	m, err := f.r.ReadMessage(ctx)
	if err != nil {
		return kafka.Record{}, err
	}
	return kafka.Record{Topic: m.Topic, Partition: m.Partition, Offset: m.Offset, Key: m.Key, Value: m.Value}, nil
}
func (partitionFetcher) Commit(context.Context, kafka.Record) error { return nil }
func (f partitionFetcher) Close() error                             { return f.r.Close() }

// hotVotesForTest is cmd/worker's hotVotes adapter (vote.Reader on the job's transaction); cmd/api cannot import it.
type hotVotesForTest struct{}

func (hotVotesForTest) Activity(ctx context.Context, tx pgx.Tx, since time.Time, claimIDs []string) (map[string]claim.VoteActivity, error) {
	m, err := vote.Reader{}.Activity(ctx, tx, since, claimIDs)
	out := make(map[string]claim.VoteActivity, len(m))
	for id, a := range m {
		out[id] = claim.VoteActivity{Total: a.Total, Recent: a.Recent, LastAt: a.LastAt}
	}
	return out, err
}

func consEndOffsets(t *testing.T, broker, topic string) map[int]int64 {
	t.Helper()
	conn, err := kgo.Dial("tcp", broker)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	parts, err := conn.ReadPartitions(topic)
	require.NoError(t, err)
	out := map[int]int64{}
	for _, p := range parts {
		lc, err := kgo.DialLeader(context.Background(), "tcp", broker, topic, p.ID)
		require.NoError(t, err)
		out[p.ID], err = lc.ReadLastOffset()
		_ = lc.Close()
		require.NoError(t, err)
	}
	return out
}

// consTruth is what the rows say about one claim.
type consTruth struct {
	stats oapi.ClaimStats
	rows  int     // vote rows (ClaimSummary.vote_count)
	score float64 // spec 13.2 from the rows
}

// truth counts the claim's vote, comment and evidence rows with this test's own SQL and applies the hot formula.
func consTruthOf(t *testing.T, pool *pgxpool.Pool, cfg claim.HotConfig, now time.Time, claimID string) consTruth {
	t.Helper()
	var s oapi.ClaimStats
	var dislike, partly, rows, recentVotes, recentComments, recentEvidence int
	var last time.Time
	since := now.Add(-cfg.Window)
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT count(*) FILTER (WHERE kind = 'like' AND value = 'like'),
		       count(*) FILTER (WHERE kind = 'like' AND value = 'dislike'),
		       count(*) FILTER (WHERE kind = 'credibility' AND value = 'credible'),
		       count(*) FILTER (WHERE kind = 'credibility' AND value = 'partly_credible'),
		       count(*) FILTER (WHERE kind = 'credibility' AND value = 'not_credible'),
		       count(DISTINCT user_id), count(*), count(*) FILTER (WHERE created_at >= $2),
		       (SELECT count(*) FROM comments WHERE claim_id = $1 AND status = 'visible' AND created_at >= $2),
		       (SELECT count(*) FROM evidences WHERE claim_id = $1 AND status = 'active' AND created_at >= $2),
		       GREATEST((SELECT created_at FROM claims WHERE id = $1), max(updated_at),
		                (SELECT max(created_at) FROM comments WHERE claim_id = $1 AND status = 'visible'),
		                (SELECT max(created_at) FROM evidences WHERE claim_id = $1 AND status = 'active'),
		                (SELECT max(created_at) FROM claim_sources WHERE claim_id = $1))
		FROM votes WHERE claim_id = $1`, claimID, since).
		Scan(&s.LikeCount, &dislike, &s.CredibleCount, &partly, &s.NotCredibleCount, &s.ParticipantCount, &rows,
			&recentVotes, &recentComments, &recentEvidence, &last))
	s.DislikeCount, s.PartlyCredibleCount = &dislike, &partly
	return consTruth{stats: s, rows: rows,
		score: claim.HotScore(cfg, int64(recentVotes), int64(recentComments), int64(recentEvidence), last, now)}
}

// TestNfrCons_HotAndStatsWithin5sAfterVotes_Integration: concurrent likes, dislikes and the three credibility values,
// with changes and removals, on two claims whose hot-list order the votes reverse. From the last vote's answer, within
// 5 s: getClaim's stats (through the claim-page cache, filled before the votes) equal the row counts;
// claims.hot_score, claims.vote_count, the ZSET score and getHotClaims' items equal the formula over the rows, and the
// list shows the new order. Then every received event is handled a second time (at-least-once delivery): nothing
// changes and no row is updated.
func TestNfrCons_HotAndStatsWithin5sAfterVotes_Integration(t *testing.T) {
	brokers := kafka.Brokers(os.Getenv("YT_TEST_KAFKA_BROKERS"))
	if len(brokers) == 0 {
		t.Skip("YT_TEST_KAFKA_BROKERS not set")
	}
	pool := testenv.PG(t)
	rdb, n := testenv.Redis(t)
	if rdb == nil {
		t.Skip("YT_TEST_REDIS_ADDR not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	// Serialise with the other relay tests, then clear the backlog of other packages.
	lockConn, err := pool.Acquire(ctx)
	require.NoError(t, err)
	_, err = lockConn.Exec(ctx, `SELECT pg_advisory_lock($1)`, consHotLockKey)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, consHotLockKey)
		lockConn.Release()
	})
	quiet := logging.NewTo(io.Discard, "test", "error")
	sinkRelay := &kafka.Relay{Pool: pool, Producer: consNoSend{}, NS: n, Log: quiet}
	for {
		res, err := sinkRelay.Pass(ctx)
		require.NoError(t, err)
		if res.Leader && res.Sent+res.Failed < kafka.MaxBatchMessages {
			break
		}
	}

	// One fake clock for the API and the job: vote rows, comments and the recompute share one instant, so the decay
	// factor is exactly 1 and the expected score is exact.
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
	now := clk.Now()
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	bearer := func(u string) string {
		pair, err := tok.Issue(u, "human", 0, time.Hour)
		require.NoError(t, err)
		return "Bearer " + pair.Access
	}
	do := func(method, path, body, authz string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "k-"+ids.NewULID())
		if authz != "" {
			req.Header.Set("Authorization", authz)
		}
		req.RemoteAddr = randomAddr() + ":1234"
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w
	}

	// Two claims whose scores lie above anything other tests write (they set at most a few thousand), A ahead of B by
	// 4; the votes below give B 11 vote rows and A 2, so B ends ahead.
	creator := testenv.NewUser(t, pool, "human")
	creatorAuthz := bearer(creator)
	newClaim := func(comments int) string {
		id := testenv.NewClaim(t, pool, creator, false).ID
		_, err := pool.Exec(ctx, `UPDATE claims SET created_at = $2, last_activity_at = $2 WHERE id = $1`, id, now)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO comments (id, claim_id, user_id, body, status, created_at, updated_at)
		        SELECT $1 || lpad(g::text, 6, '0'), $2, $3, '评论', 'visible', $4, $4 FROM generate_series(1, $5::int) g`,
			ids.NewULID()[:20], id, creator, now, comments)
		require.NoError(t, err)
		t.Cleanup(func() { // fold and zero them, so no later hot list of the shared database is topped by them
			_, _ = pool.Exec(context.Background(), `UPDATE claims SET status = 'folded', hot_score = 0 WHERE id = $1`, id)
		})
		return id
	}
	a, b := newClaim(10000), newClaim(9998)

	job := &claim.HotJob{Pool: pool, Redis: rdb, NS: n, Clock: clk, Votes: hotVotesForTest{}, Params: params.New(pool, clk), Log: quiet}
	cfg, err := claim.LoadHotConfig(ctx, job.Params)
	require.NoError(t, err)
	_, err = job.Recompute(ctx, []string{a, b})
	require.NoError(t, err)
	hot := func() []string {
		w := do(http.MethodGet, "/api/v1/claims/hot", "", "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var p oapi.ClaimPage
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
		return positions(p.Items, a, b)
	}
	require.Equal(t, []string{a, b}, hot(), "before the votes A is ahead")
	stats := func(c string) *oapi.ClaimStats {
		w := do(http.MethodGet, "/api/v1/claims/"+c, "", creatorAuthz) // the creator sees the stats (CI-B-004 (7))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var d oapi.ClaimDetail
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))
		return d.Stats
	}
	require.Equal(t, wantStats(oapi.ClaimStats{}), stats(b), "fills the claim-page cache before the votes")
	require.Equal(t, wantStats(oapi.ClaimStats{}), stats(a))

	// The pipeline: the relay (real Kafka) and the hot-score-updater handler on every partition of claim.events from
	// the current end, each record also kept for the redelivery check.
	topic := ns.NS(os.Getenv("YT_NS")).Topic(claim.TopicClaim)
	starts := consEndOffsets(t, brokers[0], topic)
	live := kafka.NewWriter(brokers)
	run, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	t.Cleanup(func() { stop(); wg.Wait(); _ = live.Close() })
	relay := &kafka.Relay{Pool: pool, Producer: live, NS: ns.NS(os.Getenv("YT_NS")), Log: quiet, Idle: 50 * time.Millisecond}
	wg.Add(1)
	go func() { defer wg.Done(); _ = relay.Run(run) }()
	updater := &claim.HotUpdater{Job: job, Clock: clk, Log: quiet} // the outbox rows carry the same fake time: age 0
	var recMu sync.Mutex
	var received []kafka.Record
	for p, off := range starts {
		r := kgo.NewReader(kgo.ReaderConfig{Brokers: brokers, Topic: topic, Partition: p, MaxWait: 50 * time.Millisecond})
		require.NoError(t, r.SetOffset(off))
		c := &kafka.Consumer{Group: claim.GroupHotScoreUpdater, Fetcher: partitionFetcher{r}, Log: quiet,
			Handle: func(ctx context.Context, rec kafka.Record) error {
				err := updater.Handle(ctx, rec)
				if err == nil {
					recMu.Lock()
					received = append(received, rec)
					recMu.Unlock()
				}
				return err
			}}
		wg.Add(1)
		go func() { defer wg.Done(); defer func() { _ = r.Close() }(); _ = c.Run(run) }()
	}

	// The votes: one goroutine per user, all users at once.
	type step struct{ method, kind, value string } // method DELETE = removeLike
	like := func(v string) step { return step{http.MethodPost, "like", v} }
	cred := func(v string) step { return step{http.MethodPost, "credibility", v} }
	unlike := step{method: http.MethodDelete}
	plans := map[string][][]step{
		b: {
			{like("like")}, {like("like")}, {like("like")}, {like("like")},
			{like("like"), like("dislike")}, {like("like"), like("dislike")}, // like → dislike
			{like("dislike"), unlike}, // a dislike removed
			{cred("credible")}, {cred("partly_credible")}, {cred("not_credible")},
			{cred("credible"), cred("partly_credible"), cred("not_credible")}, // three values, each replacing the last
			{like("like"), cred("credible"), unlike},                          // the like removed, credibility stays
		},
		a: {{like("dislike")}, {cred("partly_credible")}},
	}
	var votes sync.WaitGroup
	failures := make(chan string, 64)
	for c, users := range plans {
		for _, steps := range users {
			authz := bearer(testenv.NewUser(t, pool, "human"))
			votes.Add(1)
			go func() {
				defer votes.Done()
				for _, s := range steps {
					var w *httptest.ResponseRecorder
					if s.method == http.MethodDelete {
						w = do(http.MethodDelete, "/api/v1/claims/"+c+"/votes/like", "", authz)
					} else {
						w = do(http.MethodPost, "/api/v1/claims/"+c+"/votes", fmt.Sprintf(`{"kind":%q,"value":%q}`, s.kind, s.value), authz)
					}
					if w.Code != http.StatusOK {
						failures <- fmt.Sprintf("%s %s %s: %d %s", s.method, s.kind, s.value, w.Code, w.Body.String())
					}
				}
			}()
		}
	}
	votes.Wait()
	lastVote := time.Now()
	close(failures)
	for f := range failures {
		t.Error(f)
	}
	require.False(t, t.Failed())

	// The truth, from the rows. The scenario pins it too, so a wrong plan cannot pass unnoticed.
	tb, ta := consTruthOf(t, pool, cfg, now, b), consTruthOf(t, pool, cfg, now, a)
	two, one := 2, 1
	require.Equal(t, oapi.ClaimStats{LikeCount: 4, DislikeCount: &two, CredibleCount: 2, PartlyCredibleCount: &one,
		NotCredibleCount: 2, ParticipantCount: 11}, tb.stats)
	require.Equal(t, oapi.ClaimStats{DislikeCount: &one, PartlyCredibleCount: &one, ParticipantCount: 2}, ta.stats)
	require.Equal(t, [2]int{11, 2}, [2]int{tb.rows, ta.rows})
	require.Equal(t, [2]float64{2*9998 + 11, 2*10000 + 2}, [2]float64{tb.score, ta.score}, "weights 1 and 2, no decay")

	// Poll until every projection agrees with the rows; it must happen within 5 s of the last vote's answer.
	consistent := func() error {
		for _, x := range []struct {
			id string
			tr consTruth
		}{{a, ta}, {b, tb}} {
			if got := stats(x.id); !assert.ObjectsAreEqual(wantStats(x.tr.stats), got) {
				return fmt.Errorf("claim %s: getClaim stats %+v", x.id, got)
			}
			var score float64
			var rows int
			require.NoError(t, pool.QueryRow(ctx, `SELECT hot_score, vote_count FROM claims WHERE id = $1`, x.id).Scan(&score, &rows))
			if score != x.tr.score || rows != x.tr.rows {
				return fmt.Errorf("claim %s: claims.hot_score %v vote_count %d", x.id, score, rows)
			}
			z, err := rdb.ZScore(ctx, claim.HotKey(n), x.id).Result()
			if err != nil || z != x.tr.score {
				return fmt.Errorf("claim %s: ZSET score %v (%w)", x.id, z, err)
			}
		}
		w := do(http.MethodGet, "/api/v1/claims/hot", "", "")
		var p oapi.ClaimPage
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &p) != nil {
			return fmt.Errorf("getHotClaims: %d", w.Code)
		}
		if got := positions(p.Items, a, b); !assert.ObjectsAreEqual([]string{b, a}, got) {
			return fmt.Errorf("getHotClaims order %v", got)
		}
		for _, it := range p.Items {
			want := map[string]consTruth{a: ta, b: tb}[it.Id]
			if (it.Id == a || it.Id == b) && (it.HotScore == nil || float64(*it.HotScore) != float64(float32(want.score)) || it.VoteCount != want.rows) {
				return fmt.Errorf("getHotClaims item %s: hot_score %v vote_count %d", it.Id, it.HotScore, it.VoteCount)
			}
		}
		return nil
	}
	var lag time.Duration
	for {
		err := consistent()
		lag = time.Since(lastVote)
		if err == nil {
			break
		}
		if lag > 5*time.Second {
			require.NoError(t, err, "not consistent with PostgreSQL 5 s after the last vote")
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("NFR-CONS (b): stats and hot list consistent with PostgreSQL %v after the last vote", lag.Round(time.Millisecond))
	require.LessOrEqual(t, lag, 5*time.Second)

	// Consistency can come before the last event is consumed (an earlier event's recompute already read the later
	// rows). Wait until every outbox row of the two claims (one vote.cast per changed vote: 21) has come through Kafka.
	var outboxRows int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events WHERE topic = $1 AND partition_key IN ($2, $3)`,
		claim.TopicClaim, a, b).Scan(&outboxRows))
	require.Equal(t, 21, outboxRows, "19 vote writes on B, 2 on A; a repeated value writes none")
	mine := func() int {
		recMu.Lock()
		defer recMu.Unlock()
		k := 0
		for _, rec := range received {
			if key := string(rec.Key); key == a || key == b {
				k++
			}
		}
		return k
	}
	require.Eventually(t, func() bool { return mine() == outboxRows }, 20*time.Second, 50*time.Millisecond,
		"every vote.cast of the two claims arrived through Kafka")

	// At-least-once delivery: handling every received event again changes nothing.
	stop()
	wg.Wait()
	recMu.Lock()
	again := append([]kafka.Record(nil), received...)
	recMu.Unlock()
	for _, rec := range again {
		require.NoError(t, updater.Handle(ctx, rec))
	}
	res, err := job.Recompute(ctx, []string{a, b})
	require.NoError(t, err)
	require.Zero(t, res.Updated, "a redelivered event leaves the same values")
	require.NoError(t, consistent())
}

// positions returns the order in which the wanted ids appear in items (others ignored).
func positions(items []oapi.ClaimSummary, want ...string) []string {
	in := map[string]bool{}
	for _, id := range want {
		in[id] = true
	}
	got := []string{}
	for _, it := range items {
		if in[it.Id] {
			got = append(got, it.Id)
		}
	}
	return got
}
