package account

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
)

// testIPPerMinute is the auth.ip_per_minute value of these tests: not the seed (10), so a test passes only when the
// number comes from config_params.
const testIPPerMinute = 7

// fakeParams serves config_params values from a map; a missing key is an error, as in params.Reader.
type fakeParams map[string]int64

func (p fakeParams) Int(_ context.Context, key string) (int64, error) {
	n, ok := p[key]
	if !ok {
		return 0, fmt.Errorf("config_params %q missing", key)
	}
	return n, nil
}

// countingLimiter admits limit requests per (action, subject) and records what it was asked.
type countingLimiter struct {
	mu   sync.Mutex
	n    map[string]int64
	seen []string
}

func (l *countingLimiter) Allow(_ context.Context, action, subject string, limit int64, window time.Duration) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if window != time.Minute || limit != testIPPerMinute {
		panic("unexpected limit")
	}
	k := action + "|" + subject
	l.seen = append(l.seen, k)
	if l.n[k] >= limit {
		return false, 42500 * time.Millisecond
	}
	l.n[k]++
	return true, 0
}

// TestNfrSec_RegisterLoginIPLimit: register and login each admit auth.ip_per_minute requests per client address in a
// minute (PRD 13.3, CI-B-011 (3): counted separately); one more gets 429 RATE_LIMITED "请求过于频繁，请稍后再试" with
// Retry-After in whole seconds, rounded up. The refusal happens before the handler: the service here has no database,
// so a request that reached it would panic (500 through Recovery). Another address and the other endpoint have their
// own count; refresh is not limited here (Nginx limits it).
func TestNfrSec_RegisterLoginIPLimit(t *testing.T) {
	lim := &countingLimiter{n: map[string]int64{}}
	e := httpx.NewEngine(logging.NewTo(&strings.Builder{}, "api-server", "error"))
	h := &handlers{svc: &Service{}, ipLimit: lim, params: fakeParams{IPPerMinuteKey: testIPPerMinute}}
	httpx.Mount(e, []httpx.Module{{Name: "account", Register: func(r *httpx.Routes) { h.routes(r, nil, nil, authtest.Gates(&authtest.Accounts{})) }}})
	send := func(path, addr string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		r.RemoteAddr = addr
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		return w
	}
	// register first, then login from the same address: login still has its own count
	for _, path := range []string{"/api/v1/auth/register", "/api/v1/auth/login"} {
		for i := 0; i < testIPPerMinute; i++ {
			w := send(path, "198.51.100.7:4000")
			require.NotEqual(t, http.StatusTooManyRequests, w.Code, "%s #%d", path, i+1)
		}
		w := send(path, "198.51.100.7:4001")
		require.Equal(t, http.StatusTooManyRequests, w.Code, path)
		var b struct{ Code, Message, RequestID string }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &b))
		require.Equal(t, "RATE_LIMITED", b.Code)
		require.Equal(t, "请求过于频繁，请稍后再试", b.Message)
		require.Equal(t, "43", w.Header().Get("Retry-After"), "42.5 s rounds up")
		require.NotEqual(t, http.StatusTooManyRequests, send(path, "198.51.100.8:4000").Code, "%s: another address", path)
	}
	require.NotEqual(t, http.StatusTooManyRequests, send("/api/v1/auth/refresh", "198.51.100.7:4000").Code)
	for _, k := range lim.seen {
		require.False(t, strings.HasPrefix(k, "refresh"), "refresh must not use the per-address limit")
	}
}

// TestNfrSec_RegisterLoginIPLimitSubject: the limit key of an address. IPv4 and IPv4-in-IPv6 are the address; IPv6 is
// its /64 network, so a client cannot get a new bucket by changing the low 64 bits.
func TestNfrSec_RegisterLoginIPLimitSubject(t *testing.T) {
	for in, want := range map[string]string{
		"198.51.100.7":                  "198.51.100.7",
		"::ffff:198.51.100.7":           "198.51.100.7",
		"2001:db8:1:2:aaaa:bbbb:cccc:1": "2001:db8:1:2::/64",
		"2001:db8:1:2::ffff":            "2001:db8:1:2::/64",
		"fe80::1%eth0":                  "fe80::/64",
		"":                              "",
		"not-an-ip":                     "not-an-ip",
	} {
		require.Equal(t, want, clientSubject(in), in)
	}
}
