package moderation

import (
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// The ticket as its user sees it (TicketView): shared by createReport (FR-MD-1) and listMyTickets (FR-MD-3).

// Service holds the moderation operations.
type Service struct {
	Pool    *pgxpool.Pool
	Clock   clock.Clock
	Params  *params.Reader
	Targets Targets
}

type handlers struct {
	svc  *Service
	idem *idempotency.Service
}

// ticketRow is the part of a tickets row a TicketView is made of.
type ticketRow struct {
	ID         string
	Kind       string
	Stage      string
	Status     string
	Resolution []byte
	DueAt      time.Time
	CreatedAt  time.Time
}

func hours(h int64) time.Duration { return time.Duration(h) * time.Hour }

var targetLabels = map[string]string{
	"claim": "说法", "comment": "评论", "evidence": "证据", "bounty": "悬赏", "user": "用户",
}

// categoryLabels follow the penalty table of PRD FR-MD-4.
var categoryLabels = map[string]string{
	"fake_evidence": "虚假证据", "privacy_leak": "泄露隐私", "vote_manipulation": "刷分刷票",
	"violence_incitement": "暴力煽动", "ad_spam": "广告灰产", "malicious_report": "恶意举报", "other": "其他违规",
}

var kindLabels = map[string]string{
	"report": "举报", "appeal": "申诉", "inquiry": "咨询", "certification": "认证审核", "arbitration_request": "仲裁申请",
}

// summary is the one line the caller sees for a ticket. A report names the target type and the caller's own category
// (never another reporter's); other kinds name the kind (CI-B-037 (3)).
func summary(kind, targetType, category string) string {
	if kind == kindReport && targetLabels[targetType] != "" {
		s := "举报" + targetLabels[targetType]
		if l := categoryLabels[category]; l != "" {
			s += "：" + l
		}
		return s
	}
	if l := kindLabels[kind]; l != "" {
		return l
	}
	return kind
}

// result is the outcome shown to the caller: the action of tickets.resolution once resolved, else null.
func result(raw []byte) *string {
	if len(raw) == 0 {
		return nil
	}
	var r struct {
		Action string `json:"action"`
	}
	if json.Unmarshal(raw, &r) != nil || r.Action == "" {
		return nil
	}
	return &r.Action
}

// ticketView builds a TicketView. can_appeal is false: an appeal needs a resolved ticket, and nothing resolves a
// ticket before the admin console (FR-MD-5 comes with PR 2 and the admin side).
func ticketView(t ticketRow, targetType, category string) oapi.TicketView {
	return oapi.TicketView{
		Id: t.ID, Kind: oapi.TicketViewKind(t.Kind), Stage: oapi.TicketViewStage(t.Stage), Status: oapi.TicketViewStatus(t.Status),
		Summary: summary(t.Kind, targetType, category), Result: result(t.Resolution),
		CreatedAt: t.CreatedAt, DueAt: t.DueAt, CanAppeal: false,
	}
}
