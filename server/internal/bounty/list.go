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
	Status   *Status                      // nil: every status (CI-C-004 (5))
	Domain   *string                      // nil: every domain; otherwise a yt_domain code
	Mode     *string                      // nil: both modes; otherwise "human" or "ai" (CI-C-011 (1))
	Mine     *oapi.ListBountiesParamsMine // nil: the public hall; posted or taken: the caller's own (CI-O-004)
	Sort     oapi.ListBountiesParamsSort  // newest (the default), reward_desc or deadline_asc (CI-C-011 (2))
	Page     int                          // 1-based
	PageSize int                          // 1–50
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
	f := ListFilter{Sort: oapi.Newest, Page: 1, PageSize: listDefaultSize}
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
	if v, ok := c.GetQuery("mode"); ok {
		if m := oapi.ListBountiesParamsMode(v); m == oapi.Human || m == oapi.Ai {
			f.Mode = &v
		} else {
			fields = append(fields, yterr.FieldError{Field: "mode", Rule: "enum", Message: "核实方式不正确"})
		}
	}
	if v, ok := c.GetQuery("mine"); ok {
		if m := oapi.ListBountiesParamsMine(v); m == oapi.Posted || m == oapi.Taken {
			f.Mine = &m
		} else {
			fields = append(fields, yterr.FieldError{Field: "mine", Rule: "enum", Message: "筛选条件不正确"})
		}
	}
	if v, ok := c.GetQuery("sort"); ok {
		if o := oapi.ListBountiesParamsSort(v); o == oapi.Newest || o == oapi.RewardDesc || o == oapi.DeadlineAsc {
			f.Sort = o
		} else {
			fields = append(fields, yterr.FieldError{Field: "sort", Rule: "enum", Message: "排序方式不正确"})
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

// List is the bounty hall (listBounties): bounty cards filtered by status, domain, mode and mine, in the order of
// f.Sort (CI-C-011, CI-O-004); every status when f.Status is nil (CI-C-004 (5)). total and the pages are those of the
// filtered list. Without f.Mine, guests and logged-in callers see the same cards. f.Mine needs a caller: viewerID ""
// (a guest) gets 401 LOGIN_REQUIRED (docs/conventions.md §7). posted lists the bounties viewerID published, taken
// those whose current taker is viewerID (a taker that B8 excluded no longer sees that bounty).
//
// tx should be a read-only REPEATABLE READ transaction, so that total and the page come from one snapshot. Every read
// runs on tx, the Directory's included: no second pool connection (AGENTS.md §8).
func (s *Service) List(ctx context.Context, tx pgx.Tx, viewerID string, f ListFilter) (oapi.BountyPage, error) {
	if f.Page < 1 || f.Page > listMaxPage || f.PageSize < 1 || f.PageSize > listMaxPageSize {
		return oapi.BountyPage{}, fmt.Errorf("paging out of range: page %d size %d", f.Page, f.PageSize)
	}
	p := bountydb.ListBountiesNewestParams{
		Mode: f.Mode, ByClaim: f.Domain != nil,
		Lim: int32(f.PageSize), Off: int32((f.Page - 1) * f.PageSize), //nolint:gosec // bounded by the checks above
	}
	if f.Status != nil {
		v := string(*f.Status)
		p.Status = &v
	}
	if f.Mine != nil {
		if viewerID == "" {
			return oapi.BountyPage{}, yterr.ErrLoginRequired
		}
		switch *f.Mine {
		case oapi.Posted:
			p.PosterID = &viewerID
		case oapi.Taken:
			p.TakerID = &viewerID
		default:
			return oapi.BountyPage{}, fmt.Errorf("unknown mine %q", *f.Mine)
		}
	}
	out := oapi.BountyPage{Items: []oapi.BountySummary{}, Page: f.Page, PageSize: f.PageSize}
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
		p.ClaimIds = ids
	}
	q := bountydb.New(tx)
	total, err := q.CountBounties(ctx, bountydb.CountBountiesParams{
		Status: p.Status, Mode: p.Mode, PosterID: p.PosterID, TakerID: p.TakerID, ByClaim: p.ByClaim, ClaimIds: p.ClaimIds,
	})
	if err != nil {
		return oapi.BountyPage{}, fmt.Errorf("count bounties: %w", err)
	}
	// One query per order, so each can use its own index; the three take the same parameters and return the same
	// columns.
	var rows []bountydb.ListBountiesNewestRow
	switch f.Sort {
	case oapi.Newest, "":
		rows, err = q.ListBountiesNewest(ctx, p)
	case oapi.RewardDesc:
		var rs []bountydb.ListBountiesRewardDescRow
		rs, err = q.ListBountiesRewardDesc(ctx, bountydb.ListBountiesRewardDescParams(p))
		for _, r := range rs {
			rows = append(rows, bountydb.ListBountiesNewestRow(r))
		}
	case oapi.DeadlineAsc:
		var rs []bountydb.ListBountiesDeadlineAscRow
		rs, err = q.ListBountiesDeadlineAsc(ctx, bountydb.ListBountiesDeadlineAscParams(p))
		for _, r := range rs {
			rows = append(rows, bountydb.ListBountiesNewestRow(r))
		}
	default:
		return oapi.BountyPage{}, fmt.Errorf("unknown sort %q", f.Sort)
	}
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
