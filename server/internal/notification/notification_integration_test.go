//go:build integration

package notification

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// fakeFacts is Facts over maps; it reads on the transaction it is given, so a read outside the handler's
// transaction fails the test (AGENTS.md §8).
type fakeFacts struct {
	mu       sync.Mutex
	bounties map[string]BountyFacts
	claims   map[string]ClaimHead
	dissent  map[string]string // claim id + "/" + arbitration id → the dissenter
}

func (f *fakeFacts) ReviewDissenter(ctx context.Context, tx pgx.Tx, claimID, arbitrationID string) (string, error) {
	if _, err := tx.Exec(ctx, `SELECT 1`); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dissent[claimID+"/"+arbitrationID], nil
}

func (f *fakeFacts) Bounty(ctx context.Context, tx pgx.Tx, bountyID string) (BountyFacts, error) {
	if _, err := tx.Exec(ctx, `SELECT 1`); err != nil {
		return BountyFacts{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.bounties[bountyID]
	if !ok {
		return BountyFacts{}, ErrUnknown
	}
	return b, nil
}

func (f *fakeFacts) Claims(ctx context.Context, tx pgx.Tx, claimIDs []string) (map[string]ClaimHead, error) {
	if _, err := tx.Exec(ctx, `SELECT 1`); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]ClaimHead{}
	for _, id := range claimIDs {
		if h, ok := f.claims[id]; ok {
			out[id] = h
		}
	}
	return out, nil
}

type harness struct {
	t     *testing.T
	pool  *pgxpool.Pool
	clk   *clock.Fake
	facts *fakeFacts
	accts *authtest.Accounts
	e     http.Handler
}

func newHarness(t *testing.T, maxConns int32) *harness {
	t.Helper()
	_ = testenv.PG(t)
	cfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	cfg.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Millisecond))
	log := logging.NewTo(io.Discard, "api-server", "debug")
	accts := &authtest.Accounts{}
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{Module(Deps{Pool: pool, Clock: clk, Gates: authtest.Gates(accts), Log: log})})
	return &harness{t: t, pool: pool, clk: clk, accts: accts, e: e,
		facts: &fakeFacts{bounties: map[string]BountyFacts{}, claims: map[string]ClaimHead{}, dissent: map[string]string{}}}
}

func (h *harness) handler(group string) *Handler {
	return &Handler{Group: group, DB: h.pool, Facts: h.facts, Clock: h.clk}
}

func (h *harness) user() string { return testenv.NewUser(h.t, h.pool, "human") }

// event builds a domain envelope with a fresh event_id (or id when given).
func event(id uuid.UUID, typ string, payload any) kafka.Record {
	if id == uuid.Nil {
		id = uuid.New()
	}
	raw, _ := json.Marshal(map[string]any{"event_id": id.String(), "event_type": typ, "event_version": 1, "payload": payload})
	return kafka.Record{Value: raw}
}

type row struct {
	Type    string
	Payload map[string]any
}

func (h *harness) rows(userID string) []row {
	h.t.Helper()
	rs, err := h.pool.Query(context.Background(),
		`SELECT type, payload FROM notifications WHERE user_id = $1 ORDER BY created_at, id`, userID)
	require.NoError(h.t, err)
	out, err := pgx.CollectRows(rs, func(r pgx.CollectableRow) (row, error) {
		var x row
		var raw []byte
		if err := r.Scan(&x.Type, &raw); err != nil {
			return x, err
		}
		return x, json.Unmarshal(raw, &x.Payload)
	})
	require.NoError(h.t, err)
	return out
}

func (h *harness) processed(group string, id uuid.UUID) bool {
	var n int
	require.NoError(h.t, h.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM processed_events WHERE consumer_group = $1 AND event_id = $2`, group, id).Scan(&n))
	return n == 1
}

// arbitrationCase registers a bounty with both parties in the fakes and returns the parties and three arbitrators.
func (h *harness) arbitrationCase() (bountyID, poster, taker string, arbitrators []string) {
	bountyID, claimID := ids.NewULID(), ids.NewULID()
	poster, taker = h.user(), h.user()
	arbitrators = []string{h.user(), h.user(), h.user()}
	h.facts.mu.Lock()
	h.facts.bounties[bountyID] = BountyFacts{ClaimID: claimID, PosterID: poster, TakerID: taker}
	h.facts.claims[claimID] = ClaimHead{Title: "停水的具体范围和时间是什么？", CreatorID: poster}
	h.facts.mu.Unlock()
	return
}

// TestFR_AC_5_ArbitrationAssigned_Integration: arbitration.status_changed to awaiting_statements writes 「你被指派为仲裁员」
// for each arbitrator and 「你的案件请你陈述」 for the poster and the taker, all linking to the case, with its
// processed_events row; the same event again writes nothing (replay → same result); another to_status is skipped
// without a processed row.
func TestFR_AC_5_ArbitrationAssigned_Integration(t *testing.T) {
	h := newHarness(t, 4)
	bountyID, poster, taker, arbs := h.arbitrationCase()
	arbID := ids.NewULID()
	id := uuid.New()
	rec := event(id, "arbitration.status_changed", map[string]any{"arbitration_id": arbID, "bounty_id": bountyID,
		"from_status": "accepted", "to_status": "awaiting_statements", "round": 0, "arbitrator_ids": arbs})
	hd := h.handler(GroupBounties)
	require.NoError(t, hd.Handle(context.Background(), rec))
	for _, a := range arbs {
		rs := h.rows(a)
		require.Len(t, rs, 1)
		assert.Equal(t, TypeArbitrationAssigned, rs[0].Type)
		assert.Equal(t, "你被指派为仲裁员", rs[0].Payload["title"])
		assert.Equal(t, map[string]any{"kind": "arbitration", "id": arbID}, rs[0].Payload["link"])
	}
	for _, p := range []string{poster, taker} {
		rs := h.rows(p)
		require.Len(t, rs, 1)
		assert.Equal(t, TypeArbitrationStatement, rs[0].Type)
		assert.Equal(t, "你的案件请你陈述", rs[0].Payload["title"])
		assert.Contains(t, rs[0].Payload["body"], "「停水的具体范围和时间是什么？」")
	}
	assert.True(t, h.processed(GroupBounties, id))

	require.NoError(t, hd.Handle(context.Background(), rec), "redelivery")
	assert.Len(t, h.rows(arbs[0]), 1, "replay writes nothing")
	assert.Len(t, h.rows(poster), 1)

	other := uuid.New()
	require.NoError(t, hd.Handle(context.Background(), event(other, "arbitration.status_changed", map[string]any{
		"arbitration_id": arbID, "bounty_id": bountyID, "from_status": "awaiting_statements", "to_status": "deciding", "round": 0})))
	assert.False(t, h.processed(GroupBounties, other), "a change nobody is told about is skipped")
	assert.Len(t, h.rows(arbs[0]), 1)

	// the claims group does not read bounty events
	again := uuid.New()
	require.NoError(t, h.handler(GroupClaims).Handle(context.Background(), event(again, "arbitration.status_changed",
		map[string]any{"arbitration_id": arbID, "bounty_id": bountyID, "to_status": "awaiting_statements", "arbitrator_ids": arbs})))
	assert.False(t, h.processed(GroupClaims, again))
}

// TestFR_AC_5_StatusChangesAndAssignment_Integration: a bounty status change (rejected → the taker), a reviewer
// assignment (review.panel_opened → each reviewer) and a claim verdict (final → the creator) each write their rows; an
// unknown bounty, an unknown claim and a bad payload (a malformed taker_id included) are Permanent (dead-lettered) and
// write nothing.
func TestFR_AC_5_StatusChangesAndAssignment_Integration(t *testing.T) {
	h := newHarness(t, 4)
	ctx := context.Background()
	bountyID, poster, taker, reviewers := h.arbitrationCase()
	require.NoError(t, h.handler(GroupBounties).Handle(ctx, event(uuid.Nil, "bounty.status_changed", map[string]any{
		"bounty_id": bountyID, "from_status": "pending_acceptance", "to_status": "rejected", "reason": "rejected", "actor_type": "user"})))
	rs := h.rows(taker)
	require.Len(t, rs, 1)
	assert.Equal(t, TypeBountyStatus, rs[0].Type)
	assert.Equal(t, "你的核实结果被驳回", rs[0].Payload["title"])
	assert.Equal(t, "rejected", rs[0].Payload["reason"])
	assert.Empty(t, h.rows(poster), "the poster rejected: not told")

	claimID, panelID := ids.NewULID(), ids.NewULID()
	creator := h.user()
	h.facts.mu.Lock()
	h.facts.claims[claimID] = ClaimHead{Title: "某路段将封闭一周", CreatorID: creator}
	h.facts.mu.Unlock()
	require.NoError(t, h.handler(GroupClaims).Handle(ctx, event(uuid.Nil, "review.panel_opened", map[string]any{
		"panel_id": panelID, "claim_id": claimID, "reviewer_ids": reviewers})))
	for _, r := range reviewers {
		rs := h.rows(r)
		require.Len(t, rs, 1)
		assert.Equal(t, TypeReviewAssigned, rs[0].Type)
		assert.Equal(t, map[string]any{"kind": "review", "id": panelID}, rs[0].Payload["link"])
	}
	require.NoError(t, h.handler(GroupClaims).Handle(ctx, event(uuid.Nil, "claim.status_changed", map[string]any{
		"claim_id": claimID, "from_status": "provisional", "to_status": "final", "verdict": "refuted", "verdict_seq": 0})))
	rs = h.rows(creator)
	require.Len(t, rs, 1)
	assert.Equal(t, "你发起的说法有了定论", rs[0].Payload["title"])

	for name, rec := range map[string]kafka.Record{
		"unknown bounty": event(uuid.Nil, "bounty.status_changed", map[string]any{"bounty_id": ids.NewULID(), "reason": "rejected"}),
		"bad payload":    event(uuid.Nil, "bounty.status_changed", map[string]any{"bounty_id": "x", "reason": "rejected"}),
		"bad taker_id":   event(uuid.Nil, "bounty.status_changed", map[string]any{"bounty_id": bountyID, "reason": "precheck_failed", "taker_id": "x"}),
		"no arbitrators": event(uuid.Nil, "arbitration.status_changed", map[string]any{"arbitration_id": ids.NewULID(), "bounty_id": bountyID, "to_status": "awaiting_statements"}),
		"not json":       {Value: []byte("{")},
	} {
		err := h.handler(GroupBounties).Handle(ctx, rec)
		assert.True(t, kafka.IsPermanent(err), "%s: %v", name, err)
	}
	err := h.handler(GroupClaims).Handle(ctx, event(uuid.Nil, "review.panel_opened", map[string]any{
		"panel_id": ids.NewULID(), "claim_id": ids.NewULID(), "reviewer_ids": reviewers}))
	assert.True(t, kafka.IsPermanent(err), "unknown claim: %v", err)
	assert.True(t, errors.Is(err, ErrUnknown))
	assert.Len(t, h.rows(reviewers[0]), 1, "a failed message writes nothing")
}

// TestFR_AC_5_BountyWithoutTaker_Integration (CI-B-028 (3)): a bounty with no taker tells its poster for no_taker,
// reopened and ai_failed; precheck_failed tells the event's taker_id, also when the bounty has a new taker by the time
// the message is read (B8 then B2), and nobody when the event names none; a replay writes nothing twice.
func TestFR_AC_5_BountyWithoutTaker_Integration(t *testing.T) {
	h := newHarness(t, 4)
	ctx := context.Background()
	bountyID, poster, oldTaker, _ := h.arbitrationCase()
	nextTaker := h.user()
	h.facts.mu.Lock()
	f := h.facts.bounties[bountyID]
	f.TakerID = nextTaker // the bounty was reopened and taken again before the messages are read
	h.facts.bounties[bountyID] = f
	untaken := ids.NewULID()
	h.facts.bounties[untaken] = BountyFacts{ClaimID: f.ClaimID, PosterID: poster}
	h.facts.mu.Unlock()
	send := func(id uuid.UUID, payload map[string]any) {
		t.Helper()
		require.NoError(t, h.handler(GroupBounties).Handle(ctx, event(id, "bounty.status_changed", payload)))
	}

	precheck := uuid.New()
	send(precheck, map[string]any{"bounty_id": bountyID, "from_status": "ai_precheck", "to_status": "in_progress",
		"reason": "precheck_failed", "actor_type": "system", "taker_id": oldTaker})
	send(precheck, map[string]any{"bounty_id": bountyID, "from_status": "ai_precheck", "to_status": "in_progress",
		"reason": "precheck_failed", "actor_type": "system", "taker_id": oldTaker})
	rs := h.rows(oldTaker)
	require.Len(t, rs, 1, "the taker the event names, once")
	assert.Equal(t, "核实结果未通过 AI 初审", rs[0].Payload["title"])
	assert.Equal(t, "precheck_failed", rs[0].Payload["reason"])
	assert.Empty(t, h.rows(nextTaker), "never the taker read at consume time")

	noTaker := uuid.New()
	send(noTaker, map[string]any{"bounty_id": bountyID, "from_status": "ai_precheck", "to_status": "in_progress",
		"reason": "precheck_failed", "actor_type": "system", "taker_id": nil})
	assert.True(t, h.processed(GroupBounties, noTaker))
	assert.Empty(t, h.rows(nextTaker), "no taker_id: nobody")
	assert.Len(t, h.rows(oldTaker), 1)

	send(uuid.New(), map[string]any{"bounty_id": bountyID, "from_status": "ai_precheck", "to_status": "open",
		"reason": "reopened", "actor_type": "system", "taker_id": oldTaker})
	send(uuid.New(), map[string]any{"bounty_id": untaken, "from_status": "open", "to_status": "refunded",
		"reason": "no_taker", "actor_type": "system"})
	send(uuid.New(), map[string]any{"bounty_id": untaken, "from_status": "open", "to_status": "refunded",
		"reason": "ai_failed", "actor_type": "system"})
	var titles []string
	for _, r := range h.rows(poster) {
		titles = append(titles, r.Payload["title"].(string))
	}
	assert.ElementsMatch(t, []string{"悬赏已重新开放", "悬赏无人接单", "AI 核实未完成"}, titles)
	assert.Len(t, h.rows(oldTaker), 1, "reopened tells the poster only")
}

// TestFR_AC_5_Requested_Integration: notification.requested for moderation.result writes the row from this module's
// template (the producer sends facts, not text); a type without a template is Permanent.
func TestFR_AC_5_Requested_Integration(t *testing.T) {
	h := newHarness(t, 4)
	u, c := h.user(), ids.NewULID()
	require.NoError(t, h.handler(GroupWriter).Handle(context.Background(), event(uuid.Nil, "notification.requested", map[string]any{
		"user_id": u, "type": "moderation.result", "payload": map[string]any{"role": "reporter", "outcome": "kept", "target_type": "evidence", "claim_id": c}})))
	rs := h.rows(u)
	require.Len(t, rs, 1)
	assert.Equal(t, TypeModerationResult, rs[0].Type)
	assert.Equal(t, "你举报的证据经审核未发现违规，予以保留。感谢你的反馈。", rs[0].Payload["body"])
	err := h.handler(GroupWriter).Handle(context.Background(), event(uuid.Nil, "notification.requested", map[string]any{
		"user_id": u, "type": "system.hello", "payload": map[string]any{"title": "客户端写的标题"}}))
	assert.True(t, kafka.IsPermanent(err), "%v", err)
	assert.Len(t, h.rows(u), 1)
}

// TestFR_AC_5_ReviewArbitrationAssigned_Integration (CI-B-028 (2)): review.arbitration_status_changed to
// awaiting_statements, read by notifier-claims, writes 「你被指派为仲裁员」 for each arbitrator and 「你的案件请你陈述」 for
// the dissenter only (the claim's creator is not a party), all linking to the case, once however often it arrives;
// another to_status is skipped without a processed row; a dissenter that cannot be found leaves the arbitrators' notes;
// no arbitrator_ids, a bad id or an unknown claim is Permanent and writes nothing; notifier-bounties does not read it.
func TestFR_AC_5_ReviewArbitrationAssigned_Integration(t *testing.T) {
	h := newHarness(t, 4)
	ctx := context.Background()
	claimID, arbID := ids.NewULID(), ids.NewULID()
	creator, dissenter := h.user(), h.user()
	arbs := []string{h.user(), h.user(), h.user()}
	h.facts.mu.Lock()
	h.facts.claims[claimID] = ClaimHead{Title: "某小区自来水检测不合格", CreatorID: creator}
	h.facts.dissent[claimID+"/"+arbID] = dissenter
	h.facts.mu.Unlock()
	payload := map[string]any{"arbitration_id": arbID, "claim_id": claimID, "from_status": "accepted",
		"to_status": "awaiting_statements", "arbitrator_ids": arbs}
	id := uuid.New()
	hd := h.handler(GroupClaims)
	require.NoError(t, hd.Handle(ctx, event(id, "review.arbitration_status_changed", payload)))
	for _, a := range arbs {
		rs := h.rows(a)
		require.Len(t, rs, 1)
		assert.Equal(t, TypeArbitrationAssigned, rs[0].Type)
		assert.Equal(t, "你被指派为仲裁员", rs[0].Payload["title"])
		assert.Contains(t, rs[0].Payload["body"], "「某小区自来水检测不合格」的评审异议仲裁")
		assert.Equal(t, map[string]any{"kind": "arbitration", "id": arbID}, rs[0].Payload["link"])
		assert.Equal(t, claimID, rs[0].Payload["claim_id"])
	}
	rs := h.rows(dissenter)
	require.Len(t, rs, 1)
	assert.Equal(t, TypeArbitrationStatement, rs[0].Type)
	assert.Equal(t, "你的案件请你陈述", rs[0].Payload["title"])
	assert.Equal(t, map[string]any{"kind": "arbitration", "id": arbID}, rs[0].Payload["link"])
	assert.Empty(t, h.rows(creator), "the claim's creator is not a party of a review arbitration")
	assert.True(t, h.processed(GroupClaims, id))

	require.NoError(t, hd.Handle(ctx, event(id, "review.arbitration_status_changed", payload)), "redelivery")
	assert.Len(t, h.rows(arbs[0]), 1, "replay writes nothing")
	assert.Len(t, h.rows(dissenter), 1)

	other := uuid.New()
	require.NoError(t, hd.Handle(ctx, event(other, "review.arbitration_status_changed", map[string]any{
		"arbitration_id": arbID, "claim_id": claimID, "from_status": "awaiting_statements", "to_status": "deciding"})))
	assert.False(t, h.processed(GroupClaims, other), "a change nobody is told about is skipped")

	// a case whose dissenter cannot be found: the arbitrators are still told
	lone := []string{h.user(), h.user(), h.user()}
	require.NoError(t, hd.Handle(ctx, event(uuid.Nil, "review.arbitration_status_changed", map[string]any{
		"arbitration_id": ids.NewULID(), "claim_id": claimID, "from_status": "accepted", "to_status": "awaiting_statements",
		"arbitrator_ids": lone})))
	assert.Len(t, h.rows(lone[0]), 1)
	assert.Len(t, h.rows(dissenter), 1)

	for name, p := range map[string]map[string]any{
		"no arbitrators": {"arbitration_id": arbID, "claim_id": claimID, "to_status": "awaiting_statements"},
		"bad claim id":   {"arbitration_id": arbID, "claim_id": "x", "to_status": "awaiting_statements", "arbitrator_ids": arbs},
		"unknown claim":  {"arbitration_id": arbID, "claim_id": ids.NewULID(), "to_status": "awaiting_statements", "arbitrator_ids": arbs},
	} {
		err := hd.Handle(ctx, event(uuid.Nil, "review.arbitration_status_changed", p))
		assert.True(t, kafka.IsPermanent(err), "%s: %v", name, err)
	}
	assert.Len(t, h.rows(arbs[0]), 1, "a failed message writes nothing")

	again := uuid.New()
	require.NoError(t, h.handler(GroupBounties).Handle(ctx, event(again, "review.arbitration_status_changed", payload)))
	assert.False(t, h.processed(GroupBounties, again), "the bounties group does not read claim events")
}

// TestFR_AC_5_ReplacementReviewer_Integration (CI-B-028 (4)): notification.requested with type review.assigned (module
// review's request for a replacement reviewer) writes 「你被抽选为评审员」 from this module's template, naming the claim
// and linking to the panel, once per event; without panel_id and claim_id, or for an unknown claim, it is Permanent.
func TestFR_AC_5_ReplacementReviewer_Integration(t *testing.T) {
	h := newHarness(t, 4)
	ctx := context.Background()
	claimID, panelID, u := ids.NewULID(), ids.NewULID(), h.user()
	h.facts.mu.Lock()
	h.facts.claims[claimID] = ClaimHead{Title: "某地明日起限行", CreatorID: h.user()}
	h.facts.mu.Unlock()
	id := uuid.New()
	rec := event(id, "notification.requested", map[string]any{"user_id": u, "type": "review.assigned",
		"payload": map[string]any{"panel_id": panelID, "claim_id": claimID}})
	require.NoError(t, h.handler(GroupWriter).Handle(ctx, rec))
	require.NoError(t, h.handler(GroupWriter).Handle(ctx, rec), "redelivery")
	rs := h.rows(u)
	require.Len(t, rs, 1)
	assert.Equal(t, TypeReviewAssigned, rs[0].Type)
	assert.Equal(t, "你被抽选为评审员", rs[0].Payload["title"])
	assert.Equal(t, "说法「某地明日起限行」需要你评审，请在投票期内给出你的判断。", rs[0].Payload["body"])
	assert.Equal(t, map[string]any{"kind": "review", "id": panelID}, rs[0].Payload["link"])
	assert.True(t, h.processed(GroupWriter, id))

	for name, p := range map[string]map[string]any{
		"no facts":      {},
		"no claim":      {"panel_id": panelID},
		"bad panel":     {"panel_id": "x", "claim_id": claimID},
		"unknown claim": {"panel_id": panelID, "claim_id": ids.NewULID()},
	} {
		err := h.handler(GroupWriter).Handle(ctx, event(uuid.Nil, "notification.requested",
			map[string]any{"user_id": u, "type": "review.assigned", "payload": p}))
		assert.True(t, kafka.IsPermanent(err), "%s: %v", name, err)
	}
	assert.Len(t, h.rows(u), 1)
}

// TestFR_AC_5_ConcurrentRedelivery_PoolOfTwo_Integration: 12 handlers on a pool of 2 connections, four deliveries of
// each of three events at once, all finish; each event writes its rows exactly once (processed_events decides the one
// winner), and the facts are read on the handler's transaction (never a second connection).
func TestFR_AC_5_ConcurrentRedelivery_PoolOfTwo_Integration(t *testing.T) {
	h := newHarness(t, 2)
	type ev struct {
		rec  kafka.Record
		arbs []string
	}
	evs := make([]ev, 3)
	for i := range evs {
		bountyID, _, _, arbs := h.arbitrationCase()
		evs[i] = ev{event(uuid.New(), "arbitration.status_changed", map[string]any{"arbitration_id": ids.NewULID(),
			"bounty_id": bountyID, "to_status": "awaiting_statements", "arbitrator_ids": arbs}), arbs}
	}
	errs := make([]error, 12)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = h.handler(GroupBounties).Handle(context.Background(), evs[i%3].rec)
		}(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("handlers did not finish on a pool of 2 connections")
	}
	for _, err := range errs {
		require.NoError(t, err)
	}
	for _, e := range evs {
		for _, a := range e.arbs {
			assert.Len(t, h.rows(a), 1, "exactly one row per delivery set")
		}
	}
}

// do sends a request as token (the user id, authtest) and returns the recorder.
func (h *harness) do(method, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	return w
}

func checkSchema(t *testing.T, name string, body []byte) {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "..", "api", "openapi.yaml"))
	require.NoError(t, err)
	doc, err := openapi3.NewLoader().LoadFromFile(path)
	require.NoError(t, err)
	var v any
	require.NoError(t, json.Unmarshal(body, &v))
	require.NoError(t, doc.Components.Schemas[name].Value.VisitJSON(v), string(body))
}

type page struct {
	Items []struct {
		ID     string  `json:"id"`
		Type   string  `json:"type"`
		Title  *string `json:"title"`
		ReadAt *string `json:"read_at"`
	} `json:"items"`
	Total   int  `json:"total"`
	HasMore bool `json:"has_more"`
}

// TestFR_AC_5_ListAndMarkRead_Integration: listNotifications is the caller's rows newest first (matches the
// contract), pages with has_more and total, unread_only filters; markNotificationsRead with ids marks only the
// caller's rows (another user's id is ignored), all=true marks the rest, a second call changes nothing; UnreadCount
// follows (the red dot goes away once read). A guest is 401, a banned user may list but not mark (403), bad
// parameters are 400.
func TestFR_AC_5_ListAndMarkRead_Integration(t *testing.T) {
	h := newHarness(t, 4)
	ctx := context.Background()
	bountyID, poster, _, arbs := h.arbitrationCase()
	me := arbs[0]
	for i := 0; i < 3; i++ { // three cases for me, one second apart
		bid, _, _, _ := h.arbitrationCase()
		h.facts.mu.Lock()
		h.facts.bounties[bid] = BountyFacts{ClaimID: h.facts.bounties[bountyID].ClaimID, PosterID: poster, TakerID: h.user()}
		h.facts.mu.Unlock()
		require.NoError(t, h.handler(GroupBounties).Handle(ctx, event(uuid.Nil, "arbitration.status_changed", map[string]any{
			"arbitration_id": ids.NewULID(), "bounty_id": bid, "to_status": "awaiting_statements", "arbitrator_ids": arbs})))
		h.clk.Advance(time.Second)
	}
	n, err := UnreadCount(ctx, h.pool, me)
	require.NoError(t, err)
	require.Equal(t, int64(3), n)

	w := h.do(http.MethodGet, "/api/v1/notifications?page_size=2", me, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	checkSchema(t, "NotificationPage", w.Body.Bytes())
	var p page
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	require.Len(t, p.Items, 2)
	assert.True(t, p.HasMore)
	assert.Equal(t, 3, p.Total)
	assert.Equal(t, "你被指派为仲裁员", *p.Items[0].Title)
	newest := p.Items[0].ID

	theirs := h.rows(poster)
	require.NotEmpty(t, theirs)
	var posterRow string
	require.NoError(t, h.pool.QueryRow(ctx, `SELECT id FROM notifications WHERE user_id = $1 LIMIT 1`, poster).Scan(&posterRow))
	w = h.do(http.MethodPost, "/api/v1/notifications/read", me, `{"ids":["`+newest+`","`+posterRow+`"]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	checkSchema(t, "Ok", w.Body.Bytes())
	var posterRead *time.Time
	require.NoError(t, h.pool.QueryRow(ctx, `SELECT read_at FROM notifications WHERE id = $1`, posterRow).Scan(&posterRead))
	assert.Nil(t, posterRead, "another user's row is not touched")

	w = h.do(http.MethodGet, "/api/v1/notifications?unread_only=true", me, "")
	require.Equal(t, http.StatusOK, w.Code)
	checkSchema(t, "NotificationPage", w.Body.Bytes())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	require.Len(t, p.Items, 2)
	assert.Equal(t, 2, p.Total)
	for _, it := range p.Items {
		assert.NotEqual(t, newest, it.ID)
		assert.Nil(t, it.ReadAt)
	}

	h.clk.Advance(time.Minute)
	require.Equal(t, http.StatusOK, h.do(http.MethodPost, "/api/v1/notifications/read", me, `{"all":true}`).Code)
	n, err = UnreadCount(ctx, h.pool, me)
	require.NoError(t, err)
	assert.Zero(t, n, "read: the red dot goes away")
	var firstRead time.Time
	require.NoError(t, h.pool.QueryRow(ctx, `SELECT read_at FROM notifications WHERE id = $1`, newest).Scan(&firstRead))
	h.clk.Advance(time.Minute)
	require.Equal(t, http.StatusOK, h.do(http.MethodPost, "/api/v1/notifications/read", me, `{"all":true}`).Code)
	var again time.Time
	require.NoError(t, h.pool.QueryRow(ctx, `SELECT read_at FROM notifications WHERE id = $1`, newest).Scan(&again))
	assert.True(t, firstRead.Equal(again), "marking again keeps the first read_at")

	assert.Equal(t, http.StatusUnauthorized, h.do(http.MethodGet, "/api/v1/notifications", "", "").Code)
	assert.Equal(t, http.StatusUnauthorized, h.do(http.MethodPost, "/api/v1/notifications/read", "", `{"all":true}`).Code)
	for _, q := range []string{"unread_only=yes", "page=0", "page_size=51", "page=500&page_size=50"} {
		w := h.do(http.MethodGet, "/api/v1/notifications?"+q, me, "")
		assert.Equal(t, http.StatusBadRequest, w.Code, q)
		assert.Contains(t, w.Body.String(), "VALIDATION_FAILED", q)
	}
	assert.Equal(t, http.StatusBadRequest, h.do(http.MethodPost, "/api/v1/notifications/read", me, `{}`).Code)

	h.accts.Ban(poster)
	assert.Equal(t, http.StatusOK, h.do(http.MethodGet, "/api/v1/notifications", poster, "").Code, "a banned user may read")
	w = h.do(http.MethodPost, "/api/v1/notifications/read", poster, `{"all":true}`)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), "ACCOUNT_BANNED")
}

// TestFR_AC_5_MarkRead_PoolOfTwo_Integration: 12 concurrent markNotificationsRead calls (ids and all) by four users on
// a pool of 2 connections all answer 200 within the deadline, and every row of those users ends read.
func TestFR_AC_5_MarkRead_PoolOfTwo_Integration(t *testing.T) {
	h := newHarness(t, 2)
	ctx := context.Background()
	users := make([]string, 4)
	rowIDs := map[string]string{}
	for i := range users {
		bountyID, _, _, arbs := h.arbitrationCase()
		require.NoError(t, h.handler(GroupBounties).Handle(ctx, event(uuid.Nil, "arbitration.status_changed", map[string]any{
			"arbitration_id": ids.NewULID(), "bounty_id": bountyID, "to_status": "awaiting_statements", "arbitrator_ids": arbs})))
		users[i] = arbs[0]
		var id string
		require.NoError(t, h.pool.QueryRow(ctx, `SELECT id FROM notifications WHERE user_id = $1`, users[i]).Scan(&id))
		rowIDs[users[i]] = id
	}
	codes := make([]int, 12)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			u := users[i%4]
			body := `{"all":true}`
			if i%2 == 0 {
				body = `{"ids":["` + rowIDs[u] + `"]}`
			}
			codes[i] = h.do(http.MethodPost, "/api/v1/notifications/read", u, body).Code
		}(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("markNotificationsRead did not finish on a pool of 2 connections")
	}
	for _, c := range codes {
		require.Equal(t, http.StatusOK, c)
	}
	for _, u := range users {
		n, err := UnreadCount(ctx, h.pool, u)
		require.NoError(t, err)
		require.Zero(t, n)
	}
}
