package bounty

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// Config parameter keys read by this module (db/migrations/0002_seed_config.up.sql).
const (
	ParamPublishFee        = "bounty.publish_fee"
	ParamMinReward         = "bounty.min_reward"
	ParamMaxReward         = "bounty.max_reward"
	ParamDeadlineMinHours  = "bounty.deadline_min_hours"
	ParamDeadlineMaxDays   = "bounty.deadline_max_days"
	ParamDailyPublishLimit = "bounty.daily_publish_limit"
	ParamReputationTiers   = "bounty.min_reputation_tiers"
	// The compensation hold T is the sum of the three payout shares (taker 10 + arbitrators 9 + platform 1 = 20 %).
	ParamPctTaker       = "arbitration.compensation_pct_taker"
	ParamPctArbitrators = "arbitration.compensation_pct_arbitrators"
	ParamPctPlatform    = "arbitration.compensation_pct_platform"
)

// Mode is bounties.mode.
const (
	ModeHuman = "human"
	ModeAI    = "ai"
)

// Domain event types of this module (events/schemas/domain-events.v1.json).
const (
	EventPublished = "bounty.published"
	AggregateType  = "bounty"
)

// DayZone is the calendar of the daily publish limit (E47): Beijing time, UTC+8, no daylight saving
// (docs/contract-issues.md CI-041).
var DayZone = time.FixedZone("UTC+8", 8*3600)

// Errors. E1, E34, E47 and E57 wording follows the PRD; the rest are drafts (docs/contract-issues.md CI-041).
var (
	errAIUnavailable = yterr.New(http.StatusServiceUnavailable, oapi.AIUNAVAILABLE, "AI 暂不可用，请选择真人接单")
	errClaimFolded   = yterr.New(http.StatusConflict, oapi.CLAIMFOLDED, "该说法已折叠，不能发布悬赏")
	errDailyLimit    = yterr.New(http.StatusTooManyRequests, oapi.DAILYPUBLISHLIMIT, "今天的发布次数已用完，请明天再发")
	errInsufficient  = yterr.New(http.StatusConflict, oapi.INSUFFICIENTBALANCE, "余额不足")
)

// Service implements the bounty use cases.
type Service struct {
	Poster ledger.Poster
	Params *params.Reader
	Clock  clock.Clock
	Out    outbox.Writer
	Dir    Directory
	// Materials verifies the material keys of a submission (Submit) and signs their download links (Get).
	Materials Materials
	Log       *slog.Logger // optional: object-store trouble (never keys or evidence)
	// Arbs gives Get the arbitration id of a bounty (BountyDetail.arbitration_id); nil leaves it null.
	Arbs Arbitrations
}

// warn logs at WARN when the service has a logger.
func (s *Service) warn(ctx context.Context, msg string, args ...any) {
	if s.Log != nil {
		s.Log.WarnContext(ctx, msg, args...)
	}
}

// PublishInput is a validated createBounty request.
type PublishInput struct {
	ClaimID            string
	Reward             int64
	AcceptanceCriteria string
	Deadline           time.Time
	Mode               string
	MinReputation      *int64
}

// PublishConfig is the snapshot of config_params that one publish uses.
type PublishConfig struct {
	minReward, maxReward     int64
	minDeadline, maxDeadline time.Duration
	fee, holdPct, dailyLimit int64
	tiers                    []reputationTier
}

// PublishConfig reads the parameters of B1. Call it BEFORE opening the transaction: params.Reader queries the pool
// on a cache miss, and a request that holds a transaction connection while it waits for a second one can exhaust
// the pool (every concurrent request does the same).
func (s *Service) PublishConfig(ctx context.Context) (c PublishConfig, err error) {
	var h, d int64
	for _, p := range []struct {
		key string
		dst *int64
	}{
		{ParamMinReward, &c.minReward}, {ParamMaxReward, &c.maxReward}, {ParamDeadlineMinHours, &h},
		{ParamDeadlineMaxDays, &d}, {ParamPublishFee, &c.fee}, {ParamDailyPublishLimit, &c.dailyLimit},
	} {
		if *p.dst, err = s.Params.Int(ctx, p.key); err != nil {
			return PublishConfig{}, err
		}
	}
	c.minDeadline = time.Duration(h) * time.Hour
	c.maxDeadline = time.Duration(d) * 24 * time.Hour
	if c.holdPct, err = s.holdPct(ctx); err != nil {
		return PublishConfig{}, err
	}
	if err = s.Params.JSON(ctx, ParamReputationTiers, &c.tiers); err != nil {
		return PublishConfig{}, err
	}
	return c, nil
}

// ParsePublish validates the raw createBounty body (E45, E46 and the schema rules) against now. Every failing
// field is reported in details.fields; the message is the first failure's.
func (s *Service) ParsePublish(l PublishConfig, body []byte, now time.Time) (PublishInput, error) {
	obj, ok := jsonx.Object(body)
	if !ok {
		return PublishInput{}, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	var in PublishInput
	var fields []yterr.FieldError
	bad := func(field, rule, msg string) {
		fields = append(fields, yterr.FieldError{Field: field, Rule: rule, Message: msg})
	}

	if v, ok := jsonx.String(obj["claim_id"]); !ok || !ids.ValidULID(v) {
		bad("claim_id", "ulid", "请选择要悬赏的说法")
	} else {
		in.ClaimID = v
	}

	// E45: reward must be a bare JSON integer in [min, max]; 10.5, "100" and 1e2 are rejected, not coerced.
	if v, ok := jsonx.IntLiteral(string(obj["reward"])); !ok || v < l.minReward || v > l.maxReward {
		bad("reward", "integer_range", fmt.Sprintf("赏金须为 %d 到 %d 之间的整数积分", l.minReward, l.maxReward))
	} else {
		in.Reward = v
	}

	// Stored trimmed; length in characters as PostgreSQL char_length counts them. Control characters other than
	// line breaks and tabs are refused (U+0000 cannot be stored in text and would otherwise become a 500).
	if v, ok := jsonx.String(obj["acceptance_criteria"]); !ok {
		bad("acceptance_criteria", "length", "验收标准须为 10 到 500 个字")
	} else if v = strings.TrimSpace(v); utf8.RuneCountInString(v) < 10 || utf8.RuneCountInString(v) > 500 {
		bad("acceptance_criteria", "length", "验收标准须为 10 到 500 个字")
	} else if hasControl(v) {
		bad("acceptance_criteria", "charset", "验收标准不能包含控制字符")
	} else {
		in.AcceptanceCriteria = v
	}

	// E46: deadline within [now + min, now + max], both ends inclusive.
	deadlineMsg := fmt.Sprintf("截止时间须在 %d 小时到 %d 天之间", int64(l.minDeadline/time.Hour), int64(l.maxDeadline/(24*time.Hour)))
	if v, ok := jsonx.String(obj["deadline"]); !ok {
		bad("deadline", "date_time_range", deadlineMsg)
	} else if t, err := time.Parse(time.RFC3339Nano, v); err != nil {
		bad("deadline", "date_time_range", deadlineMsg)
	} else if t = t.UTC().Truncate(time.Microsecond); t.Before(now.Add(l.minDeadline)) || t.After(now.Add(l.maxDeadline)) {
		bad("deadline", "date_time_range", deadlineMsg)
	} else {
		in.Deadline = t
	}

	if v, ok := jsonx.String(obj["mode"]); !ok || (v != ModeHuman && v != ModeAI) {
		bad("mode", "enum", "请选择接单方式")
	} else {
		in.Mode = v
	}

	if raw, present := obj["min_reputation"]; present && string(raw) != "null" {
		if v, ok := jsonx.IntLiteral(string(raw)); !ok || v < 0 || v > 100 {
			bad("min_reputation", "integer_range", "接单信誉门槛须为 0 到 100 之间的整数")
		} else {
			in.MinReputation = &v
		}
	}

	if len(fields) > 0 {
		return PublishInput{}, yterr.Validation(fields[0].Message, fields...)
	}
	return in, nil
}

// hasControl reports a Unicode control character other than \n, \r and \t (invalid UTF-8 counts too).
func hasControl(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return true
		}
	}
	return false
}

type reputationTier struct {
	RewardLT      *int64 `json:"reward_lt"`
	RewardGTE     *int64 `json:"reward_gte"`
	MinReputation int64  `json:"min_reputation"`
}

// tierFor returns the default min_reputation for reward: the first tier whose bound matches.
func tierFor(tiers []reputationTier, reward int64) (int64, error) {
	for _, t := range tiers {
		if (t.RewardLT != nil && reward < *t.RewardLT) || (t.RewardGTE != nil && reward >= *t.RewardGTE) {
			return t.MinReputation, nil
		}
	}
	return 0, fmt.Errorf("%s: no tier for reward %d", ParamReputationTiers, reward)
}

func (s *Service) holdPct(ctx context.Context) (int64, error) {
	var sum int64
	for _, k := range []string{ParamPctTaker, ParamPctArbitrators, ParamPctPlatform} {
		v, err := s.Params.Int(ctx, k)
		if err != nil {
			return 0, err
		}
		sum += v
	}
	return sum, nil
}

// DayBounds returns the start and end of now's calendar day in DayZone.
func DayBounds(now time.Time) (start, end time.Time) {
	l := now.In(DayZone)
	start = time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, DayZone)
	return start, start.AddDate(0, 0, 1)
}

// Publish is B1. Everything runs in tx (the idempotency transaction): daily limit, bounty row, bounty_events row,
// P-PUBLISH and the bounty.published outbox row commit together or not at all.
func (s *Service) Publish(ctx context.Context, tx pgx.Tx, cfg PublishConfig, posterID string, in PublishInput, now time.Time) (oapi.BountyDetail, error) {
	rule, _ := Lookup(StatusNone, TrigPublish)

	if in.Mode == ModeAI { // features.json rule 5: the AI taker ships with the ai-agent batch
		return oapi.BountyDetail{}, errAIUnavailable
	}
	claim, err := s.Dir.Claim(ctx, tx, in.ClaimID)
	if errors.Is(err, ErrClaimNotFound) {
		return oapi.BountyDetail{}, yterr.Validation("说法不存在", yterr.FieldError{Field: "claim_id", Rule: "exists", Message: "说法不存在"})
	}
	if err != nil {
		return oapi.BountyDetail{}, fmt.Errorf("claim lookup: %w", err)
	}
	if claim.Folded {
		return oapi.BountyDetail{}, errClaimFolded
	}

	minRep := int64(0)
	if in.MinReputation != nil {
		minRep = *in.MinReputation
	} else if minRep, err = tierFor(cfg.tiers, in.Reward); err != nil {
		return oapi.BountyDetail{}, err
	}
	if minRep < 0 || minRep > 100 {
		return oapi.BountyDetail{}, fmt.Errorf("min_reputation %d out of range", minRep)
	}
	fee := cfg.fee
	hold, holdState := int64(0), "none"
	if in.Mode == ModeHuman {
		hold, holdState = ledger.CompensationHold(in.Reward, cfg.holdPct), "held"
	}

	// E47: count today's publishes under a per-poster lock, in PostgreSQL (money and state never depend on Redis).
	q := bountydb.New(tx)
	if err := q.LockPosterPublish(ctx, posterID); err != nil {
		return oapi.BountyDetail{}, fmt.Errorf("publish lock: %w", err)
	}
	limit := cfg.dailyLimit
	dayStart, dayEnd := DayBounds(now)
	n, err := q.CountPublishedSince(ctx, bountydb.CountPublishedSinceParams{PosterID: posterID, Since: dayStart, Until: dayEnd})
	if err != nil {
		return oapi.BountyDetail{}, fmt.Errorf("daily count: %w", err)
	}
	if n >= limit {
		retry := int64(math.Ceil(dayEnd.Sub(now).Seconds()))
		return oapi.BountyDetail{}, errDailyLimit.WithHeader("Retry-After", strconv.FormatInt(retry, 10))
	}

	b, err := q.InsertBounty(ctx, bountydb.InsertBountyParams{
		ID: ids.NewULID(), ClaimID: claim.ID, PosterID: posterID, Mode: in.Mode, Reward: in.Reward, Fee: fee,
		CompensationHold: hold, HoldState: holdState, AcceptanceCriteria: in.AcceptanceCriteria,
		MinReputation: int16(minRep), Deadline: in.Deadline, Now: now, //nolint:gosec // 0 <= minRep <= 100, checked above
	})
	if err != nil {
		return oapi.BountyDetail{}, fmt.Errorf("insert bounty: %w", err)
	}
	ev, err := q.InsertBountyEvent(ctx, bountydb.InsertBountyEventParams{
		ID: ids.NewULID(), BountyID: b.ID, ToStatus: string(rule.To), ActorType: string(rule.Actor),
		ActorID: &posterID, Reason: rule.Reason, CreatedAt: now,
	})
	if err != nil {
		return oapi.BountyDetail{}, fmt.Errorf("insert bounty event: %w", err)
	}

	_, err = s.Poster.Post(ctx, tx, ledger.PublishPosting(b.ID, posterID, b.Reward, b.Fee, b.CompensationHold))
	var nf *ledger.InsufficientFundsError
	if errors.As(err, &nf) { // E1 / E48: nothing is written, the transaction rolls back
		return oapi.BountyDetail{}, errInsufficient.WithDetails(map[string]int64{"required": nf.Required, "available": nf.Balance})
	}
	if err != nil {
		return oapi.BountyDetail{}, err
	}

	if _, err := s.Out.Write(ctx, tx, outbox.Event{
		Topic: outbox.TopicBounty, EventType: EventPublished, AggregateType: AggregateType, AggregateID: b.ID,
		PartitionKey: b.ID, Payload: publishedPayload{
			BountyID: b.ID, ClaimID: b.ClaimID, PosterID: b.PosterID, Reward: b.Reward, Mode: b.Mode,
			Deadline: b.Deadline.UTC(), CompensationHold: b.CompensationHold,
		},
	}); err != nil {
		return oapi.BountyDetail{}, fmt.Errorf("outbox %s: %w", EventPublished, err)
	}

	nick, err := s.Dir.Nickname(ctx, tx, posterID)
	if err != nil {
		return oapi.BountyDetail{}, fmt.Errorf("poster nickname: %w", err)
	}
	return detail(b, claim, nick, posterID, []bountydb.BountyEvent{ev}), nil
}

// publishedPayload is the bounty.published payload (additionalProperties: false).
type publishedPayload struct {
	BountyID         string    `json:"bounty_id"`
	ClaimID          string    `json:"claim_id"`
	PosterID         string    `json:"poster_id"`
	Reward           int64     `json:"reward"`
	Mode             string    `json:"mode"`
	Deadline         time.Time `json:"deadline"`
	CompensationHold int64     `json:"compensation_hold"`
}

// AllowedActions lists what caller role may do in status (BountyDetail.allowed_actions). Only rules that a party
// triggers count; system and admin triggers are never offered.
func AllowedActions(status Status, role oapi.BountyDetailMyRole) []oapi.BountyDetailAllowedActions {
	type act struct {
		trig Trigger
		role oapi.BountyDetailMyRole
		name oapi.BountyDetailAllowedActions
	}
	acts := []act{
		{TrigTake, oapi.BountyDetailMyRoleOther, oapi.BountyDetailAllowedActionsTake},
		{TrigCancel, oapi.BountyDetailMyRolePoster, oapi.BountyDetailAllowedActionsCancel},
		{TrigSubmit, oapi.BountyDetailMyRoleTaker, oapi.BountyDetailAllowedActionsSubmit},
		{TrigAccept, oapi.BountyDetailMyRolePoster, oapi.BountyDetailAllowedActionsAccept},
		{TrigReject, oapi.BountyDetailMyRolePoster, oapi.BountyDetailAllowedActionsReject},
		{TrigAcceptResult, oapi.BountyDetailMyRoleTaker, oapi.BountyDetailAllowedActionsAcceptResult},
		{TrigRequestArbitration, oapi.BountyDetailMyRoleTaker, oapi.BountyDetailAllowedActionsRequestArbitration},
	}
	out := []oapi.BountyDetailAllowedActions{}
	for _, a := range acts {
		if _, ok := Lookup(status, a.trig); ok && a.role == role {
			out = append(out, a.name)
		}
	}
	return out
}

func detail(b bountydb.Bounty, c ClaimInfo, posterNick, callerID string, events []bountydb.BountyEvent) oapi.BountyDetail {
	role := oapi.BountyDetailMyRoleOther
	switch {
	case callerID == b.PosterID:
		role = oapi.BountyDetailMyRolePoster
	case b.TakerID != nil && callerID == *b.TakerID:
		role = oapi.BountyDetailMyRoleTaker
	}
	d := oapi.BountyDetail{
		AcceptanceCriteria: b.AcceptanceCriteria,
		AiPrecheckSkipped:  &b.AiPrecheckSkipped,
		AllowedActions:     AllowedActions(Status(b.Status), role),
		CompensationHold:   oapi.Points(b.CompensationHold),
		DueAt:              b.DueAt,
		HoldState:          oapi.BountyDetailHoldState(b.HoldState),
		MyRole:             role,
		RejectReason:       b.RejectReason,
		Submissions:        []oapi.Submission{},
		Timeline:           make([]oapi.BountyTimelineItem, 0, len(events)),
	}
	sc := int(b.SubmissionCount)
	d.SubmissionCount = &sc
	d.Bounty.Id = b.ID
	d.Bounty.Claim = oapi.ClaimRef{Id: c.ID, Title: c.Title, Domain: oapi.Domain(c.Domain)}
	d.Bounty.CreatedAt = b.CreatedAt.UTC()
	d.Bounty.Deadline = b.Deadline.UTC()
	d.Bounty.MinReputation = int(b.MinReputation)
	d.Bounty.Mode = oapi.BountySummaryMode(b.Mode)
	d.Bounty.Poster.Id = b.PosterID
	d.Bounty.Poster.Nickname = posterNick
	d.Bounty.Reward = oapi.Points(b.Reward)
	d.Bounty.Status = oapi.BountySummaryStatus(b.Status)
	for _, e := range events {
		it := oapi.BountyTimelineItem{
			ActorType: oapi.BountyTimelineItemActorType(e.ActorType), CreatedAt: e.CreatedAt.UTC(),
			Reason: e.Reason, ToStatus: oapi.BountyTimelineItemToStatus(e.ToStatus),
		}
		if e.FromStatus != nil {
			f := oapi.BountyTimelineItemFromStatus(*e.FromStatus)
			it.FromStatus = &f
		}
		d.Timeline = append(d.Timeline, it)
	}
	return d
}
