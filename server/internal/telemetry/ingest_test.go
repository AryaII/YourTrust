package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
)

// fakeProducer records messages; fail makes every message fail.
type fakeProducer struct {
	mu   sync.Mutex
	msgs []kafka.Message
	fail error
	ctxs []bool // whether the context had a deadline
}

func (p *fakeProducer) Produce(ctx context.Context, msgs []kafka.Message) []error {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, dl := ctx.Deadline()
	p.ctxs = append(p.ctxs, dl)
	errs := make([]error, len(msgs))
	for i, m := range msgs {
		if p.fail != nil {
			errs[i] = p.fail
			continue
		}
		p.msgs = append(p.msgs, m)
	}
	return errs
}

func (p *fakeProducer) Close() error { return nil }

var testNow = time.Date(2026, 12, 27, 15, 4, 5, 0, time.UTC)

func newIngest(p kafka.Producer, logBuf *bytes.Buffer) *Ingest {
	var w = &bytes.Buffer{}
	if logBuf != nil {
		w = logBuf
	}
	return &Ingest{Producer: p, NS: "a3", Clock: clock.NewFake(testNow), Params: fakeParams{days: 90},
		Log: slog.New(slog.NewJSONHandler(w, nil))}
}

func rawItems(t *testing.T, evs ...any) []json.RawMessage {
	t.Helper()
	out := make([]json.RawMessage, len(evs))
	for i, e := range evs {
		b, err := json.Marshal(e)
		require.NoError(t, err)
		out[i] = b
	}
	return out
}

func panelOpened(id string) map[string]any {
	return map[string]any{"event_id": id, "event_name": "panel_opened", "event_time": "2026-12-27T15:00:00Z",
		"client": "plugin", "anon_id": "3f2b8c1e-4d5a-4b6c-8d7e-9f0a1b2c3d4e", "props": map[string]any{"domain_hash": "0123456789abcdef"}}
}

func uuidN(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// A bad TelemetryBatch shape is 400 VALIDATION_FAILED; 1 and 50 events are fine.
func TestNfrEvt_ParseBatchShape(t *testing.T) {
	for name, body := range map[string]string{
		"not json":       `{`,
		"array":          `[]`,
		"no events":      `{}`,
		"events null":    `{"events":null}`,
		"events object":  `{"events":{}}`,
		"empty":          `{"events":[]}`,
		"51 events":      `{"events":[` + strings.Repeat(`{},`, 50) + `{}]}`,
		"trailing data":  `{"events":[{}]} x`,
		"over the limit": `{"events":["` + strings.Repeat("x", MaxBody) + `"]}`,
	} {
		_, err := ParseBatch([]byte(body))
		require.Error(t, err, name)
		require.Contains(t, err.Error(), "VALIDATION_FAILED", name)
	}
	items, err := ParseBatch([]byte(`{"events":[` + strings.Repeat(`{},`, 49) + `{}]}`))
	require.NoError(t, err)
	require.Len(t, items, MaxBatch)
	items, err = ParseBatch([]byte(`{"events":[1]}`))
	require.NoError(t, err) // items are judged one by one by Accept (dropped, not 400)
	require.Len(t, items, 1)
}

// Valid client events are produced to <ns>.telemetry.events keyed by event_id; user_id comes from the token (a body
// user_id is replaced, a guest has none) and received_at is the server's clock.
func TestNfrEvt_AcceptProducesValidEvents(t *testing.T) {
	p := &fakeProducer{}
	in := newIngest(p, nil)
	a := panelOpened(uuidN(1))
	a["user_id"] = "01JFZ8Q4W3T2V9X7Y6Z5A4B3C2" // forged: replaced by the token's user
	a["received_at"] = "2020-01-01T00:00:00Z"   // forged: replaced by the server's time
	b := map[string]any{"event_id": uuidN(2), "event_name": "search_submitted", "event_time": "2026-12-27T15:00:01.5+08:00",
		"client": "web", "session_id": "s1", "app_version": "1.0.0", "props": map[string]any{"keyword_length": 4, "result_count": 0}}
	uid := "01JG0000000000000000000000"
	res := in.Accept(context.Background(), rawItems(t, a, b), &uid)
	require.Equal(t, 2, res.Accepted)
	require.Equal(t, 0, res.Dropped)
	require.Len(t, p.msgs, 2)
	require.Equal(t, []bool{true}, p.ctxs) // one bounded produce call
	for i, id := range []string{uuidN(1), uuidN(2)} {
		m := p.msgs[i]
		require.Equal(t, "a3.telemetry.events", m.Topic)
		require.Equal(t, id, m.Key)
		var got map[string]any
		require.NoError(t, json.Unmarshal(m.Value, &got))
		require.Equal(t, uid, got["user_id"])
		require.Equal(t, "2026-12-27T15:04:05Z", got["received_at"])
		require.NoError(t, Contract().Validate(clone(got)))
	}

	// a guest: no user_id at all, even when the body sends one
	p2 := &fakeProducer{}
	res = newIngest(p2, nil).Accept(context.Background(), rawItems(t, a), nil)
	require.Equal(t, 1, res.Accepted)
	var got map[string]any
	require.NoError(t, json.Unmarshal(p2.msgs[0].Value, &got))
	_, has := got["user_id"]
	require.False(t, has)
}

// Unknown names, invalid events, server-only events and non-objects are dropped and counted, never an error, and
// the valid events of the same batch still go through. The log names counts and reasons, never values.
func TestNfrEvt_AcceptDropsAndCounts(t *testing.T) {
	p := &fakeProducer{}
	var logs bytes.Buffer
	in := newIngest(p, &logs)
	unknown := panelOpened(uuidN(3))
	unknown["event_name"] = "page_scrolled"
	badProps := panelOpened(uuidN(4))
	badProps["props"] = map[string]any{"domain_hash": "secret-snippet-value"}
	extra := panelOpened(uuidN(5))
	extra["page_url"] = "https://example.com/private-path"
	serverOnly := map[string]any{"event_id": uuidN(6), "event_name": "topup_completed", "event_time": "2026-12-27T15:00:00Z",
		"client": "server", "props": map[string]any{"points": 100}}
	serverAsWeb := clone(serverOnly).(map[string]any)
	serverAsWeb["client"] = "web"
	adminClient := panelOpened(uuidN(7))
	adminClient["client"] = "admin"
	items := rawItems(t, panelOpened(uuidN(8)), unknown, badProps, extra, serverOnly, serverAsWeb, adminClient, 42, "x", nil)
	res := in.Accept(context.Background(), items, nil)
	require.Equal(t, 1, res.Accepted)
	require.Equal(t, 9, res.Dropped)
	require.Equal(t, map[string]int{DropUnknownEvent: 1, DropInvalid: 7, DropServerOnly: 1}, res.Reasons)
	require.Len(t, p.msgs, 1)
	require.Equal(t, uuidN(8), p.msgs[0].Key)
	for _, secret := range []string{"secret-snippet-value", "private-path", "3f2b8c1e", "0123456789abcdef"} {
		require.NotContains(t, logs.String(), secret)
	}
	require.Contains(t, logs.String(), `"dropped":9`)
}

// Kafka down or not configured: the events are dropped as queue_unavailable, Accept still answers (202 upstream).
func TestNfrEvt_AcceptQueueUnavailable(t *testing.T) {
	p := &fakeProducer{fail: errors.New("dial tcp: connection refused")}
	res := newIngest(p, nil).Accept(context.Background(), rawItems(t, panelOpened(uuidN(1)), panelOpened(uuidN(2))), nil)
	require.Equal(t, Result{Accepted: 0, Dropped: 2, Reasons: map[string]int{DropQueue: 2}}, res)

	res = newIngest(nil, nil).Accept(context.Background(), rawItems(t, panelOpened(uuidN(1))), nil)
	require.Equal(t, Result{Accepted: 0, Dropped: 1, Reasons: map[string]int{DropQueue: 1}}, res)
}

// fakeVerifier accepts the token "good" as user U.
type fakeVerifier struct{}

func (fakeVerifier) Verify(_ context.Context, tok string) (auth.Principal, error) {
	if tok == "good" {
		return auth.Principal{UserID: "01JG0000000000000000000000", Kind: "human"}, nil
	}
	return auth.Principal{}, errors.New("bad token")
}

func newRouter(p kafka.Producer) *gin.Engine {
	log := slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{Module(Deps{Producer: p, NS: "", Clock: clock.NewFake(testNow),
		Gates: auth.Gates{User: fakeVerifier{}}, Params: fakeParams{days: 90}, Log: log})})
	return e
}

func post(e *gin.Engine, body, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/events", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	return w
}

// POST /api/v1/events: 202 {accepted, dropped} for a guest and a user, 400 for a bad batch, 401 for a bad token.
func TestNfrEvt_PostEvents(t *testing.T) {
	p := &fakeProducer{}
	e := newRouter(p)
	unknown := panelOpened(uuidN(2))
	unknown["event_name"] = "page_scrolled"
	body, _ := json.Marshal(map[string]any{"events": []any{panelOpened(uuidN(1)), unknown}})

	w := post(e, string(body), "")
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	require.JSONEq(t, `{"accepted":1,"dropped":1}`, w.Body.String())

	w = post(e, string(body), "good")
	require.Equal(t, http.StatusAccepted, w.Code)
	var got map[string]any
	require.NoError(t, json.Unmarshal(p.msgs[1].Value, &got))
	require.Equal(t, "01JG0000000000000000000000", got["user_id"])
	require.Equal(t, "telemetry.events", p.msgs[1].Topic)

	w = post(e, `{"events":[]}`, "")
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), `"code":"VALIDATION_FAILED"`)

	w = post(e, string(body), "bad")
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Len(t, p.msgs, 2) // nothing produced for the 400 and the 401
}
