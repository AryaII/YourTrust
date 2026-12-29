//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/notification"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestFR_AC_5_ProductionWiring_Integration: on the production wiring (the worker's handler over
// adapters.NotificationFacts, i.e. bounty.PartiesOf and claim.Directory.Heads; the API as cmd/api mounts
// it), arbitration.status_changed to awaiting_statements on a real bounty tells the three arbitrators and both
// parties, with the claim's title. An arbitrator's getMe shows unread_notifications 1 (the red dot); the list matches
// the contract and links to the case; after markNotificationsRead all=true getMe shows 0 and the dot is gone.
func TestFR_AC_5_ProductionWiring_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	rdb, n := testenv.Redis(t)
	clk := clock.Real{}
	e := newEngine(config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}, pool, rdb, n, clk)
	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	c := loadContract(t)

	poster, taker := testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human")
	cl := testenv.NewClaim(t, pool, poster, false)
	bountyID := ids.NewULID()
	_, err := pool.Exec(ctx, `INSERT INTO bounties (id, claim_id, poster_id, taker_id, mode, reward, fee, compensation_hold,
		hold_state, acceptance_criteria, status, deadline)
		VALUES ($1, $2, $3, $4, 'human', 100, 1, 20, 'released', '请提供原始报道的链接和发布时间', 'completed', now() + interval '2 days')`,
		bountyID, cl.ID, poster, taker)
	require.NoError(t, err)
	arbs := []string{testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human")}
	arbID := ids.NewULID()
	raw, err := json.Marshal(map[string]any{"event_id": uuid.NewString(), "event_type": "arbitration.status_changed",
		"payload": map[string]any{"arbitration_id": arbID, "bounty_id": bountyID, "from_status": "accepted",
			"to_status": "awaiting_statements", "round": 0, "arbitrator_ids": arbs}})
	require.NoError(t, err)
	h := &notification.Handler{Group: notification.GroupBounties, DB: pool, Facts: adapters.NotificationFacts{}, Clock: clk}
	require.NoError(t, h.Handle(ctx, kafka.Record{Value: raw}))

	access := func(user string) string {
		pair, err := tok.Issue(user, "human", 0, time.Hour)
		require.NoError(t, err)
		return pair.Access
	}
	call := func(method, path, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w
	}
	unread := func(token string) *int {
		w := call(http.MethodGet, "/api/v1/me", token, "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var raw any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
		schema := c.ids["getMe"].Op.Responses.Status(http.StatusOK).Value.Content["application/json"].Schema.Value
		require.NoError(t, schema.VisitJSON(raw), "getMe matches the contract")
		var me struct {
			Unread  *int `json:"unread_notifications"`
			Pending *int `json:"pending_arbitrations"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &me))
		require.NotNil(t, me.Pending, "pending_arbitrations is wired (arbitration.PendingCount through accountPending)")
		return me.Unread
	}

	a := access(arbs[0])
	require.NotNil(t, unread(a))
	require.Equal(t, 1, *unread(a), "the red dot")
	w := call(http.MethodGet, "/api/v1/notifications", a, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var raw2 any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw2))
	schema := c.ids["listNotifications"].Op.Responses.Status(http.StatusOK).Value.Content["application/json"].Schema.Value
	require.NoError(t, schema.VisitJSON(raw2), "200 body matches the contract")
	var page struct {
		Items []struct {
			Type  string `json:"type"`
			Title string `json:"title"`
			Body  string `json:"body"`
			Link  struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"link"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.Len(t, page.Items, 1)
	require.Equal(t, "arbitration.assigned", page.Items[0].Type)
	require.Equal(t, "你被指派为仲裁员", page.Items[0].Title)
	require.Contains(t, page.Items[0].Body, "「"+cl.Title+"」")
	require.Equal(t, "arbitration", page.Items[0].Link.Kind)
	require.Equal(t, arbID, page.Items[0].Link.ID)
	require.Equal(t, 1, *unread(access(taker)), "the taker is asked for a statement")
	require.Equal(t, 1, *unread(access(poster)), "so is the poster")

	require.Equal(t, http.StatusOK, call(http.MethodPost, "/api/v1/notifications/read", a, `{"all":true}`).Code)
	require.Equal(t, 0, *unread(a), "read: the red dot is gone")
}

// TestFR_AC_5_BountyWithoutTakerWiring_Integration (CI-B-028 (3)): on the production wiring (adapters.NotificationFacts
// over bounty.PartiesOf), real bounty rows: an open bounty refunded with no_taker tells its poster; a bounty reopened
// and taken again before a precheck_failed message is read tells the taker the event names, not the current one.
func TestFR_AC_5_BountyWithoutTakerWiring_Integration(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	poster, oldTaker, nextTaker := testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human")
	cl := testenv.NewClaim(t, pool, poster, false)
	insert := func(taker *string, status, holdState string) string {
		id := ids.NewULID()
		_, err := pool.Exec(ctx, `INSERT INTO bounties (id, claim_id, poster_id, taker_id, mode, reward, fee, compensation_hold,
			hold_state, acceptance_criteria, status, deadline)
			VALUES ($1, $2, $3, $4, 'human', 100, 1, 20, $5, '请提供原始报道的链接和发布时间', $6, now() + interval '2 days')`,
			id, cl.ID, poster, taker, holdState, status)
		require.NoError(t, err)
		// The row has no ledger postings: delete it, so a reconcile over every user of the shared database does not
		// see a fee or a reward without postings (review finding).
		t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM bounties WHERE id = $1`, id) })
		return id
	}
	// Both rows are in a terminal state (PartiesOf reads any state): an in_progress row without frozen points would be
	// picked up by the expiry scan of other tests on the shared database (TestNfrCons_MixedLoadReconciles_Integration).
	untaken, retaken := insert(nil, "refunded", "released"), insert(&nextTaker, "completed", "released")
	h := &notification.Handler{Group: notification.GroupBounties, DB: pool, Facts: adapters.NotificationFacts{}, Clock: clock.Real{}}
	send := func(payload map[string]any) {
		raw, err := json.Marshal(map[string]any{"event_id": uuid.NewString(), "event_type": "bounty.status_changed", "payload": payload})
		require.NoError(t, err)
		require.NoError(t, h.Handle(ctx, kafka.Record{Value: raw}))
	}
	send(map[string]any{"bounty_id": untaken, "from_status": "open", "to_status": "refunded", "reason": "no_taker", "actor_type": "system"})
	send(map[string]any{"bounty_id": retaken, "from_status": "ai_precheck", "to_status": "in_progress", "reason": "precheck_failed",
		"actor_type": "system", "taker_id": oldTaker})

	titles := func(user string) []string {
		rows, err := pool.Query(ctx, `SELECT payload->>'title' FROM notifications WHERE user_id = $1`, user)
		require.NoError(t, err)
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return out
	}
	require.Equal(t, []string{"悬赏无人接单"}, titles(poster))
	require.Equal(t, []string{"核实结果未通过 AI 初审"}, titles(oldTaker))
	require.Empty(t, titles(nextTaker), "never the taker read at consume time")
}
