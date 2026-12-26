package kafka

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
	kgo "github.com/segmentio/kafka-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
)

// closedAddr returns a local TCP address nothing listens on (a listener opened and closed again).
func closedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	a := l.Addr().String()
	require.NoError(t, l.Close())
	return a
}

// pgDownErr is the error a real pgx pool returns when PostgreSQL refuses connections (the database is down).
func pgDownErr(t *testing.T) error {
	t.Helper()
	host, port, _ := strings.Cut(closedAddr(t), ":")
	pool, err := pgxpool.New(context.Background(), fmt.Sprintf("postgres://u@%s:%s/db?sslmode=disable&connect_timeout=2", host, port))
	require.NoError(t, err)
	defer pool.Close()
	_, err = pool.Exec(context.Background(), "SELECT 1")
	require.Error(t, err)
	return err
}

type redisReply string

func (e redisReply) Error() string { return string(e) }
func (redisReply) RedisError()     {}

type httpStatusErr int

func (e httpStatusErr) Error() string   { return fmt.Sprintf("upstream answered %d", int(e)) }
func (e httpStatusErr) HTTPStatus() int { return int(e) }

// The closed list of events/README.md rule 3 (CI-A-017, CI-D-006 (3)), by type or code, wrapped or not. A deadline
// that passes after the request was sent is not on the list.
func TestNfrMq_InfrastructureList(t *testing.T) {
	readTimeout := &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"plain error", errors.New("db down"), false},
		{"pg connection failure 08006", &pgconn.PgError{Code: "08006"}, true},
		{"pg admin_shutdown 57P01", fmt.Errorf("tx: %w", &pgconn.PgError{Code: "57P01"}), true},
		{"pg crash_shutdown 57P02", &pgconn.PgError{Code: "57P02"}, true},
		{"pg cannot_connect_now 57P03", &pgconn.PgError{Code: "57P03"}, true},
		{"pg statement timeout 57014 counts", &pgconn.PgError{Code: "57014"}, false},
		{"pg unique violation counts", &pgconn.PgError{Code: "23505"}, false},
		{"context deadline after send counts", fmt.Errorf("query: %w", context.DeadlineExceeded), false},
		{"handler's own cancel counts", context.Canceled, false},
		{"read timeout after send counts", fmt.Errorf("x: %w", readTimeout), false},
		{"EOF counts", io.ErrUnexpectedEOF, false},
		{"redis client closed", fmt.Errorf("hot: %w", goredis.ErrClosed), true},
		{"redis LOADING", redisReply("LOADING Redis is loading the dataset in memory"), true},
		{"redis WRONGTYPE counts", redisReply("WRONGTYPE Operation against a key"), false},
		{"kafka leader not available", fmt.Errorf("produce: %w", kgo.LeaderNotAvailable), true},
		{"kafka broker not available", kgo.BrokerNotAvailable, true},
		{"kafka network exception", kgo.NetworkException, true},
		{"kafka request timed out counts", kgo.RequestTimedOut, false},
		{"kafka message too large counts", kgo.MessageSizeTooLarge, false},
		{"dns", &net.DNSError{Err: "no such host", Name: "postgres", IsNotFound: true}, true},
		{"dial refused", &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, true},
		{"dial timeout", &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}, true},
		{"reset while reading", &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}, true},
		{"broken pipe", fmt.Errorf("w: %w", syscall.EPIPE), true},
		{"http 502", httpStatusErr(502), true},
		{"http 503", fmt.Errorf("es: %w", httpStatusErr(503)), true},
		{"http 504", httpStatusErr(504), true},
		{"http 500 counts", httpStatusErr(500), false},
		{"http 429 counts", httpStatusErr(429), false},
		{"Permanent is never infrastructure", Permanent(&pgconn.PgError{Code: "08006"}), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dep, ok := Infrastructure(tc.err)
			assert.Equal(t, tc.want, ok, "dependency %q", dep)
			if tc.want {
				assert.NotEmpty(t, dep)
			}
		})
	}
}

// The errors real clients return when their dependency cannot be reached are recognised through every wrapping.
func TestNfrMq_InfrastructureRealClients(t *testing.T) {
	t.Run("pgx pool, PostgreSQL refuses connections", func(t *testing.T) {
		err := fmt.Errorf("hot-score-updater: %w", fmt.Errorf("begin: %w", pgDownErr(t)))
		dep, ok := Infrastructure(err)
		assert.True(t, ok, err.Error())
		assert.Equal(t, "postgresql (connect)", dep)
	})
	t.Run("pgx, deadline while connecting", func(t *testing.T) {
		// A server that accepts TCP and never answers the startup message: the connection is open, so this is not
		// a dial error; only the connect deadline ends it.
		l, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = l.Close() }()
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				defer func() { _ = c.Close() }()
			}
		}()
		host, port, _ := strings.Cut(l.Addr().String(), ":")
		_, err = pgconn.Connect(context.Background(),
			fmt.Sprintf("postgres://u@%s:%s/db?sslmode=disable&connect_timeout=1", host, port))
		require.Error(t, err)
		var connErr *pgconn.ConnectError
		require.ErrorAs(t, err, &connErr)
		var opErr *net.OpError
		if errors.As(err, &opErr) {
			assert.NotEqual(t, "dial", opErr.Op, "the dial succeeded; the deadline came while connecting")
		}
		dep, ok := Infrastructure(err)
		assert.True(t, ok, err.Error())
		assert.Equal(t, "postgresql (connect)", dep)
	})
	t.Run("go-redis, connection refused", func(t *testing.T) {
		c := goredis.NewClient(&goredis.Options{Addr: closedAddr(t), MaxRetries: -1})
		defer func() { _ = c.Close() }()
		err := c.Ping(context.Background()).Err()
		require.Error(t, err)
		dep, ok := Infrastructure(fmt.Errorf("rate: %w", err))
		assert.True(t, ok, err.Error())
		assert.Contains(t, dep, "network")
	})
	t.Run("go-redis, client closed at shutdown", func(t *testing.T) {
		c := goredis.NewClient(&goredis.Options{Addr: closedAddr(t)})
		require.NoError(t, c.Close())
		_, ok := Infrastructure(c.Get(context.Background(), "k").Err())
		assert.True(t, ok)
	})
	t.Run("net/http, connection refused", func(t *testing.T) {
		resp, err := http.Get("http://" + closedAddr(t) + "/")
		if resp != nil {
			_ = resp.Body.Close()
		}
		require.Error(t, err)
		_, ok := Infrastructure(err)
		assert.True(t, ok, err.Error())
	})
}

// clockSleeps is a Sleep that records each wait and moves a fake clock forward by it.
type clockSleeps struct {
	clk *clock.Fake
	got []time.Duration
}

func (s *clockSleeps) sleep(ctx context.Context, d time.Duration) error {
	s.got = append(s.got, d)
	s.clk.Advance(d)
	return ctx.Err()
}

func infraConsumer(f Fetcher, h Handler, clk *clock.Fake, s *clockSleeps, dlq Producer, logs io.Writer) *Consumer {
	return &Consumer{Group: "hot-score-updater", Fetcher: f, Handle: h, Sleep: s.sleep, Clock: clk, DLQ: dlq,
		Log: slog.New(slog.NewJSONHandler(logs, nil))}
}

func countLines(logs, msg string) int {
	n := 0
	for _, l := range strings.Split(logs, "\n") {
		if strings.Contains(l, msg) {
			n++
		}
	}
	return n
}

// PostgreSQL is down for five minutes (far longer than the 36 s of the counted retries): nothing is dead-lettered,
// the partition waits (backoff 1 s, 5 s, 30 s, then every 30 s, one WARN line per minute), and when the database is
// back every message is applied once and in order.
func TestNfrMq_InfraOutageLongerThanRetriesDeadLettersNothing(t *testing.T) {
	down := pgDownErr(t)
	start := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	clk := clock.NewFake(start)
	s := &clockSleeps{clk: clk}
	p := &dlqSink{}
	f := &fakeFetcher{recs: []Record{rec(1), rec(2), rec(3)}}
	var logs bytes.Buffer
	var applied []int64
	calls := 0
	c := infraConsumer(f, func(_ context.Context, r Record) error {
		calls++
		if clk.Now().Before(start.Add(5 * time.Minute)) {
			return fmt.Errorf("hot-score-updater: %w", down)
		}
		applied = append(applied, r.Offset)
		return nil
	}, clk, s, p, &logs)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for range 3 {
		r, err := f.Fetch(ctx)
		require.NoError(t, err)
		require.NoError(t, c.Process(ctx, r))
	}

	assert.Empty(t, p.got, "nothing dead-lettered")
	assert.Equal(t, []int64{1, 2, 3}, applied, "each message applied once, in order")
	require.Len(t, f.commits, 3)
	for i, r := range f.commits {
		assert.Equal(t, int64(i+1), r.Offset)
	}
	require.Greater(t, len(s.got), 4)
	assert.Equal(t, []time.Duration{time.Second, 5 * time.Second, 30 * time.Second, 30 * time.Second}, s.got[:4])
	for _, d := range s.got[3:] {
		assert.Equal(t, 30*time.Second, d, "every 30 s after the first three")
	}
	assert.Equal(t, len(s.got)+3, calls)
	// 5 minutes of waiting: one WARN line at the start and one per minute after it.
	warns := countLines(logs.String(), "waiting on infrastructure")
	assert.GreaterOrEqual(t, warns, 5)
	assert.LessOrEqual(t, warns, 6)
	assert.Contains(t, logs.String(), `"dependency":"postgresql (connect)"`)
	assert.Contains(t, logs.String(), `"partition":1`)
	assert.Contains(t, logs.String(), `"group":"hot-score-updater"`)
	assert.Zero(t, countLines(logs.String(), "dead-lettered"))
	assert.Equal(t, 1, countLines(logs.String(), "reachable again"))
}

// An error that is not on the list is dead-lettered after 3 retries even while infrastructure errors come in
// between: they are not counted and do not reset the count.
func TestNfrMq_CountedErrorDeadLetteredAfterThreeRetriesDespiteInfraBetween(t *testing.T) {
	down := pgDownErr(t)
	bad := errors.New("handler bug")
	seq := []error{bad, down, bad, down, down, bad, down, bad}
	clk := clock.NewFake(time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC))
	s, p, f := &clockSleeps{clk: clk}, &dlqSink{}, &fakeFetcher{}
	calls := 0
	c := infraConsumer(f, func(context.Context, Record) error {
		err := seq[calls]
		calls++
		return err
	}, clk, s, p, io.Discard)
	require.NoError(t, c.Process(context.Background(), rec(5)))

	assert.Equal(t, len(seq), calls)
	require.Len(t, p.got, 1)
	assert.Equal(t, "4", p.got[0].Headers[HeaderAttempts], "x-attempts counts only the counted runs")
	assert.Equal(t, "handler bug", p.got[0].Headers[HeaderError])
	assert.Equal(t, []time.Duration{
		time.Second,      // bad #1
		time.Second,      // down (new streak)
		5 * time.Second,  // bad #2
		time.Second,      // down
		5 * time.Second,  // down
		30 * time.Second, // bad #3
		time.Second,      // down
	}, s.got)
	require.Len(t, f.commits, 1, "committed after the dead letter")
}

// A deadline that passes after the request was sent counts (CI-D-006 (3)): a query that always runs too long is
// dead-lettered after 3 retries instead of holding the partition for ever.
func TestNfrMq_DeadlineAfterSendCounts(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC))
	s, p, f := &clockSleeps{clk: clk}, &dlqSink{}, &fakeFetcher{}
	calls := 0
	c := infraConsumer(f, func(context.Context, Record) error {
		calls++
		return fmt.Errorf("es-indexer-claims: read claim: %w",
			&net.OpError{Op: "read", Net: "tcp", Err: fmt.Errorf("timeout: %w", context.DeadlineExceeded)})
	}, clk, s, p, io.Discard)
	require.NoError(t, c.Process(context.Background(), rec(6)))
	assert.Equal(t, 4, calls)
	require.Len(t, p.got, 1)
	assert.Equal(t, []time.Duration{time.Second, 5 * time.Second, 30 * time.Second}, s.got)
}

// A handler that returns a wrapped connection error is recognised: it is retried past the 3 counted retries and
// applied once the dependency is back, with nothing dead-lettered.
func TestNfrMq_WrappedConnectionErrorIsRecognised(t *testing.T) {
	wrapped := fmt.Errorf("ai-result-handler: apply: %w", fmt.Errorf("db.InTx: %w", &net.OpError{Op: "dial", Net: "tcp",
		Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}))
	clk := clock.NewFake(time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC))
	s, p, f := &clockSleeps{clk: clk}, &dlqSink{}, &fakeFetcher{}
	calls := 0
	c := infraConsumer(f, func(context.Context, Record) error {
		calls++
		if calls <= 10 {
			return wrapped
		}
		return nil
	}, clk, s, p, io.Discard)
	require.NoError(t, c.Process(context.Background(), rec(8)))
	assert.Equal(t, 11, calls)
	assert.Empty(t, p.got)
	require.Len(t, f.commits, 1)
}

// Without a DLQ (tools, tests) the infrastructure path is the same; and a shutdown during the wait commits nothing.
func TestNfrMq_InfraWaitEndsOnShutdownWithoutCommit(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC))
	s, f := &clockSleeps{clk: clk}, &fakeFetcher{}
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	c := infraConsumer(f, func(context.Context, Record) error {
		calls++
		if calls == 20 {
			cancel()
		}
		return goredis.ErrClosed
	}, clk, s, nil, io.Discard)
	require.ErrorIs(t, c.Process(ctx, rec(9)), context.Canceled)
	assert.Empty(t, f.commits)
}
