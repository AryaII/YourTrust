package bounty

import (
	"context"
	"fmt"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Paging bounds of listBounties (docs/conventions.md §5). The handler answers 400 outside them.
const (
	listMaxPage     = 10000
	listMaxPageSize = 50
	listDefaultSize = 20
)

// ListFilter is a validated listBounties query.
type ListFilter struct {
	Status   *Status // nil: every status (CI-C-004 (5))
	Domain   *string // nil: every domain; otherwise a yt_domain code
	Page     int     // 1-based
	PageSize int     // 1–50
}

// domains are the yt_domain codes (api/openapi.yaml Domain).
var domains = map[oapi.Domain]bool{
	oapi.DomainCultureSports: true, oapi.DomainEducation: true, oapi.DomainFinance: true, oapi.DomainHealth: true,
	oapi.DomainLivelihood: true, oapi.DomainOther: true, oapi.DomainPolitics: true, oapi.DomainRuleOfLaw: true,
	oapi.DomainTechnology: true,
}

// ParseListQuery validates the listBounties query parameters. Anything malformed is 400 VALIDATION_FAILED with one
// field error per bad parameter.
func ParseListQuery(c *gin.Context) (ListFilter, error) {
	f := ListFilter{Page: 1, PageSize: listDefaultSize}
	var fields []yterr.FieldError
	if v, ok := c.GetQuery("status"); ok {
		s, valid := Status(v), false
		for _, x := range AllStatuses {
			valid = valid || s == x
		}
		if valid {
			f.Status = &s
		} else {
			fields = append(fields, yterr.FieldError{Field: "status", Rule: "enum", Message: "悬赏状态不正确"})
		}
	}
	if v, ok := c.GetQuery("domain"); ok {
		if domains[oapi.Domain(v)] {
			f.Domain = &v
		} else {
			fields = append(fields, yterr.FieldError{Field: "domain", Rule: "enum", Message: "领域不正确"})
		}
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
		return ListFilter{}, yterr.Validation("查询参数不正确", fields...)
	}
	return f, nil
}

// List is the bounty hall (listBounties): bounty cards, newest first (created_at, then id, descending; CI-C-004 (2)),
// every status when f.Status is nil (CI-C-004 (5)). Guests and logged-in callers see the same cards.
//
// tx should be a read-only REPEATABLE READ transaction, so that total and the page come from one snapshot. Every read
// runs on tx, the Directory's included: no second pool connection (AGENTS.md §8).
func (s *Service) List(ctx context.Context, tx pgx.Tx, f ListFilter) (oapi.BountyPage, error) {
	if f.Page < 1 || f.Page > listMaxPage || f.PageSize < 1 || f.PageSize > listMaxPageSize {
		return oapi.BountyPage{}, fmt.Errorf("paging out of range: page %d size %d", f.Page, f.PageSize)
	}
	out := oapi.BountyPage{Items: []oapi.BountySummary{}, Page: f.Page, PageSize: f.PageSize}
	var status *string
	if f.Status != nil {
		v := string(*f.Status)
		status = &v
	}
	var claimIDs []string
	if f.Domain != nil {
		ids, err := s.Dir.DomainClaimIDs(ctx, tx, *f.Domain)
		if err != nil {
			return oapi.BountyPage{}, err
		}
		if len(ids) == 0 { // no claim in that domain: no bounty either
			zero := 0
			out.Total = &zero
			return out, nil
		}
		claimIDs = ids
	}
	q := bountydb.New(tx)
	total, err := q.CountBounties(ctx, bountydb.CountBountiesParams{Status: status, ByClaim: f.Domain != nil, ClaimIds: claimIDs})
	if err != nil {
		return oapi.BountyPage{}, fmt.Errorf("count bounties: %w", err)
	}
	rows, err := q.ListBounties(ctx, bountydb.ListBountiesParams{
		Status: status, ByClaim: f.Domain != nil, ClaimIds: claimIDs,
		Lim: int32(f.PageSize), Off: int32((f.Page - 1) * f.PageSize), //nolint:gosec // bounded by the checks above
	})
	if err != nil {
		return oapi.BountyPage{}, fmt.Errorf("list bounties: %w", err)
	}
	t := int(total)
	out.Total = &t
	out.HasMore = int64(f.Page)*int64(f.PageSize) < total
	if len(rows) == 0 {
		return out, nil
	}
	claimSet, posterSet := make([]string, 0, len(rows)), make([]string, 0, len(rows))
	seenC, seenP := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		if !seenC[r.ClaimID] {
			seenC[r.ClaimID] = true
			claimSet = append(claimSet, r.ClaimID)
		}
		if !seenP[r.PosterID] {
			seenP[r.PosterID] = true
			posterSet = append(posterSet, r.PosterID)
		}
	}
	claims, err := s.Dir.ClaimRefs(ctx, tx, claimSet)
	if err != nil {
		return oapi.BountyPage{}, err
	}
	nicks, err := s.Dir.Nicknames(ctx, tx, posterSet)
	if err != nil {
		return oapi.BountyPage{}, err
	}
	for _, r := range rows {
		c, ok := claims[r.ClaimID]
		if !ok { // bounties.claim_id is a foreign key: a missing claim is a broken directory, not a user error
			return oapi.BountyPage{}, fmt.Errorf("bounty %s: claim %s not in directory", r.ID, r.ClaimID)
		}
		nick, ok := nicks[r.PosterID]
		if !ok {
			return oapi.BountyPage{}, fmt.Errorf("bounty %s: poster %s not in directory", r.ID, r.PosterID)
		}
		var it oapi.BountySummary
		it.Id = r.ID
		it.Claim = oapi.ClaimRef{Id: c.ID, Title: c.Title, Domain: oapi.Domain(c.Domain)}
		it.CreatedAt = r.CreatedAt.UTC()
		it.Deadline = r.Deadline.UTC()
		it.MinReputation = int(r.MinReputation)
		it.Mode = oapi.BountySummaryMode(r.Mode)
		it.Poster.Id = r.PosterID
		it.Poster.Nickname = nick
		it.Reward = oapi.Points(r.Reward)
		it.Status = oapi.BountySummaryStatus(r.Status)
		out.Items = append(out.Items, it)
	}
	return out, nil
}
