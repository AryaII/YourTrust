package arbitration

// list.go: listMyArbitrations (GET /api/v1/arbitrations?role=arbitrator|party, ArbitrationPage; CI-B-025 (1), owner
// brief 2026-12-28 (3)): the caller's cases, those with something for the caller to do first, then newest first. It is
// how an arbitrator finds an assigned case until notifications exist. PendingCount in api.go counts the same rows for
// UserMe.pending_arbitrations.

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/arbitration/arbitrationdb"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Roles of listMyArbitrations.
const (
	ListRoleArbitrator = "arbitrator"
	ListRoleParty      = "party"
)

// Paging of listMyArbitrations (api/openapi.yaml Page, PageSize; the page cap is the bounty hall's).
const (
	listDefaultSize = 20
	listMaxPageSize = 50
	listMaxPage     = 10000
)

// ListFilter is the parsed query of listMyArbitrations.
type ListFilter struct {
	Role     string // ListRoleArbitrator | ListRoleParty
	Page     int    // 1-based
	PageSize int    // 1–50
}

// ParseListFilter reads role, page and page_size. role is required and must be arbitrator or party; page and
// page_size as in the bounty hall. Every bad field is reported in one 400 VALIDATION_FAILED.
func ParseListFilter(c *gin.Context) (ListFilter, error) {
	f := ListFilter{Page: 1, PageSize: listDefaultSize}
	var fields []yterr.FieldError
	switch r := c.Query("role"); r {
	case ListRoleArbitrator, ListRoleParty:
		f.Role = r
	default:
		fields = append(fields, yterr.FieldError{Field: "role", Rule: "oneof", Message: "role 须为 arbitrator 或 party"})
	}
	if v, ok := c.GetQuery("page"); ok {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= listMaxPage {
			f.Page = n
		} else {
			fields = append(fields, yterr.FieldError{Field: "page", Rule: "min_1", Message: "页码须为正整数"})
		}
	}
	if v, ok := c.GetQuery("page_size"); ok {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= listMaxPageSize {
			f.PageSize = n
		} else {
			fields = append(fields, yterr.FieldError{Field: "page_size", Rule: "range_1_50", Message: "每页条数须为 1 到 50"})
		}
	}
	if len(fields) > 0 {
		return ListFilter{}, yterr.Validation("请求参数不正确", fields...)
	}
	return f, nil
}

// listRow is one case of either list before the title is joined.
type listRow struct {
	ID, Kind, Status, MyRole string
	BountyID, ClaimID        *string
	DueAt                    *time.Time
	CreatedAt                time.Time
	Pending                  bool
}

// List is listMyArbitrations for callerID. tx should be a read-only REPEATABLE READ transaction, so total and the page
// come from one snapshot; every read runs on it, module bounty's and the claim titles included (AGENTS.md §8).
//
//   - role arbitrator: every case callerID is or was a member of. A recused member sees the row (my_role arbitrator,
//     pending false) but not the case: getArbitration refuses a recused member (A8). pending = an active member who
//     has not voted while the case is deciding (the vote allowed_action).
//   - role party: the cases callerID requested (the taker of kind bounty, the dissenter of kind review) and the
//     kind=bounty cases of the bounties callerID published (the poster; module bounty's ArbitratedPostedBy). pending =
//     a statement still owed before the deadline, or an answer owed to the current mediation round (the statement and
//     mediation_* allowed_actions).
//
// Order: pending first, then created_at and id descending. title is the title of the claim the case is about (kind
// review: the case's claim; kind bounty: the bounty's claim).
func (s *Service) List(ctx context.Context, tx pgx.Tx, callerID string, f ListFilter, now time.Time) (oapi.ArbitrationPage, error) {
	if f.Page < 1 || f.Page > listMaxPage || f.PageSize < 1 || f.PageSize > listMaxPageSize {
		return oapi.ArbitrationPage{}, fmt.Errorf("paging out of range: page %d size %d", f.Page, f.PageSize)
	}
	lim, off := int32(f.PageSize), int32((f.Page-1)*f.PageSize) //nolint:gosec // bounded by the check above
	q := arbitrationdb.New(tx)
	var rows []listRow
	var total int64
	switch f.Role {
	case ListRoleArbitrator:
		n, err := q.CountArbitratorCases(ctx, callerID)
		if err != nil {
			return oapi.ArbitrationPage{}, fmt.Errorf("count arbitrator cases: %w", err)
		}
		total = n
		page, err := q.ListArbitratorCases(ctx, arbitrationdb.ListArbitratorCasesParams{UserID: callerID, Lim: lim, Off: off})
		if err != nil {
			return oapi.ArbitrationPage{}, fmt.Errorf("list arbitrator cases: %w", err)
		}
		for _, r := range page {
			rows = append(rows, listRow{ID: r.ID, Kind: r.Kind, Status: r.Status, MyRole: string(oapi.ArbitrationViewMyRoleArbitrator),
				BountyID: r.BountyID, ClaimID: r.ClaimID, DueAt: r.DueAt, CreatedAt: r.CreatedAt, Pending: r.Pending})
		}
	case ListRoleParty:
		posted, err := bounty.ArbitratedPostedBy(ctx, tx, callerID)
		if err != nil {
			return oapi.ArbitrationPage{}, err
		}
		n, err := q.CountPartyCases(ctx, arbitrationdb.CountPartyCasesParams{UserID: callerID, Posted: posted})
		if err != nil {
			return oapi.ArbitrationPage{}, fmt.Errorf("count party cases: %w", err)
		}
		total = n
		page, err := q.ListPartyCases(ctx, arbitrationdb.ListPartyCasesParams{UserID: callerID, Posted: posted, Now: now, Lim: lim, Off: off})
		if err != nil {
			return oapi.ArbitrationPage{}, fmt.Errorf("list party cases: %w", err)
		}
		for _, r := range page {
			rows = append(rows, listRow{ID: r.ID, Kind: r.Kind, Status: r.Status, MyRole: partyRole(r.Kind, r.RequestedBy, callerID),
				BountyID: r.BountyID, ClaimID: r.ClaimID, DueAt: r.DueAt, CreatedAt: r.CreatedAt, Pending: r.Pending})
		}
	default:
		return oapi.ArbitrationPage{}, fmt.Errorf("unknown role %q", f.Role)
	}

	titles, err := s.titles(ctx, tx, rows)
	if err != nil {
		return oapi.ArbitrationPage{}, err
	}
	out := oapi.ArbitrationPage{Page: f.Page, PageSize: f.PageSize, Total: int(total)}
	out.Items = make([]struct {
		BountyId  *oapi.Ulid `json:"bounty_id"`
		ClaimId   *oapi.Ulid `json:"claim_id"`
		CreatedAt time.Time  `json:"created_at"`
		DueAt     *time.Time `json:"due_at"`
		Id        oapi.Ulid  `json:"id"`
		Kind      string     `json:"kind"`
		MyRole    string     `json:"my_role"`
		Pending   bool       `json:"pending"`
		Status    string     `json:"status"`
		Title     string     `json:"title"`
	}, len(rows)) // never nil: an empty page is [] in JSON
	for i, r := range rows {
		it := &out.Items[i]
		it.Id, it.Kind, it.BountyId, it.ClaimId = r.ID, r.Kind, r.BountyID, r.ClaimID
		it.Status, it.MyRole, it.Pending = r.Status, r.MyRole, r.Pending
		it.DueAt, it.CreatedAt = utcPtr(r.DueAt), r.CreatedAt.UTC()
		title, ok := titles[r.ID]
		if !ok {
			return oapi.ArbitrationPage{}, fmt.Errorf("arbitration %s: claim title not found", r.ID)
		}
		it.Title = title
	}
	return out, nil
}

// partyRole is my_role of a party: the dissenter of kind review, the taker (the applicant) or the poster of kind
// bounty.
func partyRole(kind string, requestedBy *string, callerID string) string {
	switch {
	case kind == KindReview:
		return string(oapi.ArbitrationViewMyRoleDissenter)
	case requestedBy != nil && *requestedBy == callerID:
		return string(oapi.ArbitrationViewMyRoleTaker)
	default:
		return string(oapi.ArbitrationViewMyRolePoster)
	}
}

// titles returns the claim title of each row, keyed by the arbitration id: the claim of kind review directly, that of
// kind bounty through module bounty. One read for the bounties and one for the claims, both on tx.
func (s *Service) titles(ctx context.Context, tx pgx.Tx, rows []listRow) (map[string]string, error) {
	out := make(map[string]string, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	var bountyIDs []string
	for _, r := range rows {
		if r.Kind == KindBounty && r.BountyID != nil {
			bountyIDs = append(bountyIDs, *r.BountyID)
		}
	}
	bountyClaims, err := bounty.ClaimIDsOf(ctx, tx, bountyIDs)
	if err != nil {
		return nil, err
	}
	claimOf := make(map[string]string, len(rows))
	var claimIDs []string
	for _, r := range rows {
		var c string
		switch {
		case r.Kind == KindReview && r.ClaimID != nil:
			c = *r.ClaimID
		case r.Kind == KindBounty && r.BountyID != nil:
			c = bountyClaims[*r.BountyID]
		}
		if c == "" {
			return nil, fmt.Errorf("arbitration %s: no claim", r.ID)
		}
		claimOf[r.ID] = c
		claimIDs = append(claimIDs, c)
	}
	if s.Claims == nil {
		return nil, fmt.Errorf("arbitration: no Claims reader")
	}
	t, err := s.Claims.Titles(ctx, tx, claimIDs)
	if err != nil {
		return nil, fmt.Errorf("claim titles: %w", err)
	}
	for id, c := range claimOf {
		if title, ok := t[c]; ok {
			out[id] = title
		}
	}
	return out, nil
}
