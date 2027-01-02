package moderation

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/moderation/moderationdb"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Reports (FR-MD-1, docs/state-machines.md §4): anyone signed in may report a claim, comment, evidence item, bounty
// or user. The first report of a target opens a `report` ticket (pending, stage submitted, due after
// ticket.sla_hours.report); every later report of the same target while that ticket is open joins it
// (reports.merged_into = the first report, E16). The reporter is anonymous to the reported side: nothing the subject
// can read names the reporter, and the ticket log does not carry the reporter's id either.

const (
	maxReportBody   = 16 << 10 // detail is at most 1000 characters; a client that writes \uXXXX surrogate pairs needs 12 bytes each
	maxDetail       = 1000
	keySLAReport    = "ticket.sla_hours.report"
	actionCreated   = "created"
	actionMerged    = "report_merged"
	statusPending   = "pending"
	kindReport      = "report"
	mergeRetryLimit = 3
)

// reportTargets and reportCategories are the enums of ReportRequest.
var (
	reportTargets    = []string{"claim", "comment", "evidence", "bounty", "user"}
	reportCategories = []string{"fake_evidence", "privacy_leak", "vote_manipulation", "violence_incitement", "ad_spam",
		"malicious_report", "other"}
)

// errReportTarget: createReport declares no 404, so an unknown target (or one the caller cannot see) is 400 on
// target_id, as for addFavourite (CI-B-023 (1)).
var errReportTarget = yterr.Validation("举报对象不存在", yterr.FieldError{Field: "target_id", Rule: "exists", Message: "举报对象不存在或已被删除"})

// ReportInput is a parsed createReport body.
type ReportInput struct {
	TargetType string
	TargetID   string
	Category   string
	Detail     *string // trimmed; nil when absent or blank
}

func oneOf(v string, set []string) bool {
	for _, s := range set {
		if v == s {
			return true
		}
	}
	return false
}

// ParseReport validates a createReport body (ReportRequest).
func ParseReport(body []byte) (ReportInput, error) {
	obj, ok := jsonx.Object(body)
	if !ok {
		return ReportInput{}, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	var in ReportInput
	var fields []yterr.FieldError
	in.TargetType, _ = jsonx.String(obj["target_type"])
	if !oneOf(in.TargetType, reportTargets) {
		fields = append(fields, yterr.FieldError{Field: "target_type", Rule: "enum", Message: "举报对象类型须为说法、评论、证据、悬赏或用户"})
	}
	in.TargetID, _ = jsonx.String(obj["target_id"])
	if !ids.ValidULID(in.TargetID) {
		fields = append(fields, yterr.FieldError{Field: "target_id", Rule: "ulid", Message: "举报对象 id 格式不正确"})
	}
	in.Category, _ = jsonx.String(obj["category"])
	if !oneOf(in.Category, reportCategories) {
		fields = append(fields, yterr.FieldError{Field: "category", Rule: "enum", Message: "请选择举报类别"})
	}
	if raw, present := obj["detail"]; present {
		d, ok := jsonx.String(raw)
		switch {
		case !ok:
			fields = append(fields, yterr.FieldError{Field: "detail", Rule: "string", Message: "补充说明须为文字"})
		case utf8.RuneCountInString(d) > maxDetail:
			fields = append(fields, yterr.FieldError{Field: "detail", Rule: "max_1000", Message: "补充说明最多 1000 字"})
		default:
			if d = strings.TrimSpace(d); d != "" {
				in.Detail = &d
			}
		}
	}
	if len(fields) > 0 {
		return ReportInput{}, yterr.Validation("举报参数不正确", fields...)
	}
	return in, nil
}

// CreateReport files in for reporterID on tx (the idempotency transaction) and returns the ticket it belongs to: a new
// one, or the open ticket of the same target (E16). A reporter who already has a report on that open ticket gets the
// ticket back and nothing is written (CI-B-037 (4)). sla is ticket.sla_hours.report, read before the transaction.
func (s *Service) CreateReport(ctx context.Context, tx pgx.Tx, reporterID string, in ReportInput, sla int64) (oapi.TicketView, error) {
	subject, err := s.Targets.Subject(ctx, tx, in.TargetType, in.TargetID, reporterID)
	if errors.Is(err, ErrUnknownTarget) {
		return oapi.TicketView{}, errReportTarget
	}
	if err != nil {
		return oapi.TicketView{}, fmt.Errorf("report target: %w", err)
	}
	var subj *string
	if subject != "" {
		subj = &subject
	}
	q := moderationdb.New(tx)
	now := s.Clock.Now()
	var t ticketRow
	merged := false
	for attempt := 1; ; attempt++ {
		nt, err := q.InsertReportTicket(ctx, moderationdb.InsertReportTicketParams{
			ID: ids.NewULID(), TargetType: &in.TargetType, TargetID: &in.TargetID, SubjectUserID: subj, CreatorID: &reporterID,
			DueAt: now.Add(hours(sla)), Now: now,
		})
		if err == nil {
			t = ticketRow(nt)
			break
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return oapi.TicketView{}, fmt.Errorf("insert report ticket: %w", err)
		}
		// An open ticket of this target exists: merge into it (E16).
		ot, err := q.LockOpenReportTicket(ctx, moderationdb.LockOpenReportTicketParams{TargetType: &in.TargetType, TargetID: &in.TargetID})
		if err == nil {
			t, merged = ticketRow(ot), true
			break
		}
		if !errors.Is(err, pgx.ErrNoRows) || attempt >= mergeRetryLimit {
			return oapi.TicketView{}, fmt.Errorf("open report ticket: %w", err)
		}
		// the open ticket was closed between the two statements: try to open a new one
	}
	var mergedInto *string
	if merged {
		// already reported by this user: answer with the category they stored, as listMyTickets shows it
		cat, err := q.ReporterOnTicket(ctx, moderationdb.ReporterOnTicketParams{TicketID: t.ID, ReporterID: reporterID})
		if err == nil {
			return ticketView(t, in.TargetType, cat), nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return oapi.TicketView{}, fmt.Errorf("reporter on ticket: %w", err)
		}
		first, err := q.FirstReportOfTicket(ctx, t.ID)
		if err != nil {
			return oapi.TicketView{}, fmt.Errorf("first report of ticket: %w", err)
		}
		mergedInto = &first
	}
	if err := q.InsertReport(ctx, moderationdb.InsertReportParams{
		ID: ids.NewULID(), TargetType: in.TargetType, TargetID: in.TargetID, ReporterID: reporterID, Category: in.Category,
		Detail: in.Detail, TicketID: t.ID, MergedInto: mergedInto, Now: now,
	}); err != nil {
		return oapi.TicketView{}, fmt.Errorf("insert report: %w", err)
	}
	action, to := actionCreated, ptr(statusPending)
	if merged {
		action, to = actionMerged, nil
	}
	if err := q.InsertTicketLog(ctx, moderationdb.InsertTicketLogParams{
		ID: ids.NewULID(), TicketID: t.ID, Action: action, ToStatus: to, Now: now,
	}); err != nil {
		return oapi.TicketView{}, fmt.Errorf("insert ticket log: %w", err)
	}
	return ticketView(t, in.TargetType, in.Category), nil
}

func ptr(s string) *string { return &s }

// createReport: POST /reports (Idempotency-Key) → 201 TicketView.
func (h *handlers) createReport(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	body, err := idempotency.ReadBody(c, maxReportBody+1)
	if err != nil || len(body) > maxReportBody {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"}))
		return
	}
	in, err := ParseReport(body)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	// read before the transaction: a params cache miss must not take a second pool connection (AGENTS.md §8)
	sla, err := h.svc.Params.Int(c.Request.Context(), keySLAReport)
	if err != nil {
		httpx.WriteError(c, fmt.Errorf("read %s: %w", keySLAReport, err))
		return
	}
	h.idem.Handle(c, p.UserID, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		v, err := h.svc.CreateReport(ctx, tx, p.UserID, in, sla)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, v, nil
	})
}
