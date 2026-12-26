package kafka

import (
	"errors"
	"fmt"
	"net"
	"syscall"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"
	kgo "github.com/segmentio/kafka-go"
)

// HTTPStatusError is implemented by an adapter error that carries the HTTP status of a dependency's answer. A 502,
// 503 or 504 (a gateway or the dependency saying it is unavailable) is an infrastructure error.
type HTTPStatusError interface {
	error
	HTTPStatus() int
}

// Infrastructure reports whether err (or an error it wraps) means the consumer could not reach its own dependency at
// all, so every message would fail the same way right now (events/README.md rule 3, CI-A-017, narrowed by CI-D-006
// (3)). dep names the dependency for the WARN line. The list is closed; everything else counts:
//
//   - PostgreSQL (pgx v5): *pgconn.ConnectError (refused, DNS, a timeout while connecting, refused login, the
//     server starting), and a server error of class 08 (connection exception), 57P01 admin_shutdown,
//     57P02 crash_shutdown or 57P03 cannot_connect_now;
//   - Redis (go-redis v9): redis.ErrClosed (the client is shut down) and a LOADING reply (the server is loading its
//     data set; the Redis error code, read with redis.HasErrorPrefix);
//   - Kafka (kafka-go): the broker error codes LeaderNotAvailable, NotLeaderForPartition, BrokerNotAvailable,
//     NetworkException and GroupCoordinatorNotAvailable;
//   - network (any client): *net.DNSError, a *net.OpError whose Op is "dial" (connection refused, host unreachable,
//     a timeout while connecting), and ECONNREFUSED, ECONNRESET, ECONNABORTED, EPIPE (the connection was refused
//     or reset by the other side);
//   - HTTP: an HTTPStatusError with 502, 503 or 504.
//
// Not on the list, so they count: context.DeadlineExceeded and any timeout after the request was sent (a query
// that runs too long, 57014 query_canceled from statement_timeout), context.Canceled from the handler's own context
// (the consumer's shutdown is its ctx ending, handled before this), go-redis's pool timeout (waiting for a free
// connection of our own pool), kafka-go RequestTimedOut, a read that times out (*net.OpError with Op "read"),
// io.EOF. A Permanent error is never infrastructure.
//
// Use it only for errors of clients of the consumer's own dependencies: a DNS or dial error for a host taken from
// the message (a user's URL) is that message's problem, and the handler must return it as Permanent or as its own
// error type. EPIPE and ECONNABORTED are treated as "reset" (rule 3 says "connection refused or reset"); a reset
// counts as infrastructure even after the request was sent.
func Infrastructure(err error) (dep string, ok bool) {
	if err == nil || IsPermanent(err) {
		return "", false
	}
	var connErr *pgconn.ConnectError
	if errors.As(err, &connErr) {
		return "postgresql (connect)", true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case len(pgErr.Code) == 5 && pgErr.Code[:2] == "08",
			pgErr.Code == "57P01", pgErr.Code == "57P02", pgErr.Code == "57P03":
			return "postgresql (" + pgErr.Code + ")", true
		}
		return "", false
	}
	if errors.Is(err, redis.ErrClosed) {
		return "redis (client closed)", true
	}
	if redis.HasErrorPrefix(err, "LOADING") {
		return "redis (loading)", true
	}
	var kErr kgo.Error
	if errors.As(err, &kErr) {
		switch kErr {
		case kgo.LeaderNotAvailable, kgo.NotLeaderForPartition, kgo.BrokerNotAvailable, kgo.NetworkException,
			kgo.GroupCoordinatorNotAvailable:
			return "kafka (" + kErr.Title() + ")", true
		}
		return "", false
	}
	var httpErr HTTPStatusError
	if errors.As(err, &httpErr) {
		switch s := httpErr.HTTPStatus(); s {
		case 502, 503, 504:
			return fmt.Sprintf("http (%d)", s), true
		}
		return "", false
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "dns (" + dnsErr.Name + ")", true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return "network (dial " + addr(opErr) + ")", true
	}
	for _, e := range []syscall.Errno{syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.ECONNABORTED, syscall.EPIPE} {
		if errors.Is(err, e) {
			return "network (" + e.Error() + ")", true
		}
	}
	return "", false
}

func addr(e *net.OpError) string {
	if e.Addr != nil {
		return e.Addr.String()
	}
	return e.Net
}
