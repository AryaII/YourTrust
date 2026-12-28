package account

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/account/accountdb"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// The reviewer and arbitrator switches (FR-AC-6; PRD 3.7: 不满足资格时不能开启，并说明差距；退出评审员时仲裁员一并关闭).
//
// Turning a switch on checks the eligibility the draws use (docs/state-machines.md C1 and A2), as far as it does not
// depend on a claim: a reviewer needs review.min_reputation (60) in at least one domain; an arbitrator must already be
// a reviewer and needs arbitration.min_reputation (80) in at least one domain and arbitration.min_reviews (5)
// completed reviews. The draws still check the claim's own domain. Every missing requirement is listed in the 403
// (details.gaps, CI-B-024 (1)). Turning a switch off is always allowed; reviewer off turns arbitrator off too. A panel
// the user already sits on is not changed by a switch (CI-B-024 (2)).

// Parameter keys (seed 0002).
const (
	keyReviewMinReputation      = "review.min_reputation"
	keyArbitrationMinReputation = "arbitration.min_reputation"
	keyArbitrationMinReviews    = "arbitration.min_reviews"
)

// Gap requirements (details.gaps[].requirement).
const (
	GapReputation = "reputation" // highest domain score below the threshold
	GapReviews    = "reviews"    // completed reviews below arbitration.min_reviews
	GapReviewer   = "reviewer"   // the arbitrator switch needs the reviewer switch on first
)

// Gap is one unmet requirement of a switch. Required, Current and Missing are set for reputation and reviews; Domain
// is the domain of the highest score (nil when the user has no reputation row).
type Gap struct {
	Requirement string  `json:"requirement"`
	Domain      *string `json:"domain,omitempty"`
	Required    *int64  `json:"required,omitempty"`
	Current     *int64  `json:"current,omitempty"`
	Missing     *int64  `json:"missing,omitempty"`
}

// ReviewCounts gives the number of completed reviews (module review's CompletedReviews, through cmd/api) on the
// caller's transaction, never a second pool connection (AGENTS.md §8). nil in Deps = NoReviewCounts.
type ReviewCounts interface {
	CompletedReviews(ctx context.Context, tx pgx.Tx, userID string) (int64, error)
}

// NoReviewCounts is ReviewCounts when module review is not wired: nobody has a completed review.
type NoReviewCounts struct{}

// CompletedReviews returns 0.
func (NoReviewCounts) CompletedReviews(context.Context, pgx.Tx, string) (int64, error) { return 0, nil }

var errAIRole = yterr.New(http.StatusForbidden, oapi.FORBIDDEN, "AI 账号不能担任评审员或仲裁员")

// ParseRoleSwitch reads RoleSwitchRequest: {"enabled": true|false}, required.
func ParseRoleSwitch(body []byte) (bool, error) {
	obj, ok := jsonx.Object(body)
	if !ok {
		return false, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	v, ok := obj["enabled"]
	if ok {
		switch string(v) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	}
	return false, yterr.Validation("开关参数不正确", yterr.FieldError{Field: "enabled", Rule: "boolean", Message: "enabled 须为 true 或 false"})
}

type roleLimits struct{ reviewerRep, arbitratorRep, arbitratorReviews int64 }

// limits reads the thresholds before any transaction opens (a params cache miss takes a pool connection).
func (s *Service) limits(ctx context.Context) (roleLimits, error) {
	var v [3]int64
	for i, k := range []string{keyReviewMinReputation, keyArbitrationMinReputation, keyArbitrationMinReviews} {
		n, err := s.Params.Int(ctx, k)
		if err != nil {
			return roleLimits{}, err
		}
		if n < 0 {
			return roleLimits{}, fmt.Errorf("config_params %q must not be negative, got %d", k, n)
		}
		v[i] = n
	}
	return roleLimits{reviewerRep: v[0], arbitratorRep: v[1], arbitratorReviews: v[2]}, nil
}

// SwitchReviewer turns userID's reviewer switch on or off and returns the settings.
func (s *Service) SwitchReviewer(ctx context.Context, userID string, enabled bool) (oapi.Settings, error) {
	return s.switchRole(ctx, userID, false, enabled)
}

// SwitchArbitrator turns userID's arbitrator switch on or off and returns the settings.
func (s *Service) SwitchArbitrator(ctx context.Context, userID string, enabled bool) (oapi.Settings, error) {
	return s.switchRole(ctx, userID, true, enabled)
}

func (s *Service) switchRole(ctx context.Context, userID string, arbitrator, enabled bool) (oapi.Settings, error) {
	lim, err := s.limits(ctx)
	if err != nil {
		return oapi.Settings{}, err
	}
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		q := accountdb.New(tx)
		u, err := q.LockUserRoles(ctx, userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return yterr.ErrUnauthenticated
		}
		if err != nil {
			return fmt.Errorf("lock user roles: %w", err)
		}
		reviewer, arb := u.IsReviewer, u.IsArbitrator
		switch {
		case !arbitrator && !enabled:
			reviewer, arb = false, false // 退出评审员时仲裁员一并关闭
		case arbitrator && !enabled:
			arb = false
		case (!arbitrator && u.IsReviewer) || (arbitrator && u.IsArbitrator):
			return nil // already on: 200, no write, no re-check (a score that fell since does not refuse it)
		default: // turning on
			if u.Kind != "human" {
				return errAIRole
			}
			gaps, err := s.gaps(ctx, tx, userID, u.IsReviewer, arbitrator, lim)
			if err != nil {
				return err
			}
			if len(gaps) > 0 {
				return gapError(arbitrator, gaps)
			}
			if arbitrator {
				arb = true
			} else {
				reviewer = true
			}
		}
		if reviewer == u.IsReviewer && arb == u.IsArbitrator {
			return nil // nothing changes: no write, no version bump
		}
		if err := q.SetUserRoles(ctx, accountdb.SetUserRolesParams{ID: userID, IsReviewer: reviewer, IsArbitrator: arb, Now: s.Clock.Now()}); err != nil {
			return fmt.Errorf("set user roles: %w", err)
		}
		return nil
	})
	if err != nil {
		return oapi.Settings{}, err
	}
	// After the commit, on the pool (no transaction is open). Under concurrent switches of one user this is the state
	// at the time of the read, which may already include a later switch; each request's own write is serialised by
	// the row lock.
	return s.Settings(ctx, userID)
}

// condition is one requirement the switch checks, met or not (CI-O-005): reviewer → reputation; arbitrator →
// reviewer, reputation, reviews. Required and Current are set for reputation and reviews; Domain is the best domain
// for reputation (nil when the user has no reputation row).
type condition struct {
	Requirement       string
	Met               bool
	Domain            *string
	Required, Current *int64
}

// conditions lists every condition of turning the switch on, on tx. It is the one place the eligibility is computed:
// the switch refuses with the unmet ones (gaps), and getRoleEligibility shows all of them, so the two cannot disagree.
func (s *Service) conditions(ctx context.Context, tx pgx.Tx, userID string, isReviewer, arbitrator bool, lim roleLimits) ([]condition, error) {
	var domain *string
	var best int64
	r, err := accountdb.New(tx).BestReputation(ctx, userID)
	switch {
	case errors.Is(err, pgx.ErrNoRows): // no reputation yet: 0 everywhere
	case err != nil:
		return nil, fmt.Errorf("best reputation: %w", err)
	default:
		d := r.Domain
		domain, best = &d, int64(r.Score)
	}
	need := lim.reviewerRep
	if arbitrator {
		need = lim.arbitratorRep
	}
	var out []condition
	if arbitrator {
		out = append(out, condition{Requirement: GapReviewer, Met: isReviewer})
	}
	out = append(out, numCondition(GapReputation, domain, need, best))
	if arbitrator {
		n, err := s.Reviews.CompletedReviews(ctx, tx, userID)
		if err != nil {
			return nil, fmt.Errorf("completed reviews: %w", err)
		}
		out = append(out, numCondition(GapReviews, nil, lim.arbitratorReviews, n))
	}
	return out, nil
}

func numCondition(req string, domain *string, required, current int64) condition {
	return condition{Requirement: req, Met: current >= required, Domain: domain, Required: &required, Current: &current}
}

// gaps lists every unmet condition of turning the switch on, on tx (details.gaps of the 403).
func (s *Service) gaps(ctx context.Context, tx pgx.Tx, userID string, isReviewer, arbitrator bool, lim roleLimits) ([]Gap, error) {
	conds, err := s.conditions(ctx, tx, userID, isReviewer, arbitrator, lim)
	if err != nil {
		return nil, err
	}
	return unmet(conds), nil
}

// unmet turns the conditions with Met false into gaps, in their order.
func unmet(conds []condition) []Gap {
	var gaps []Gap
	for _, c := range conds {
		if c.Met {
			continue
		}
		g := Gap{Requirement: c.Requirement, Domain: c.Domain, Required: c.Required, Current: c.Current}
		if c.Required != nil && c.Current != nil {
			missing := *c.Required - *c.Current
			g.Missing = &missing
		}
		gaps = append(gaps, g)
	}
	return gaps
}

// Eligibility is getRoleEligibility (CI-O-005): for each role every condition its switch checks, from conditions (the
// switch's own code), with eligible = every condition met. An AI account is eligible for neither (the switch refuses
// it before any condition). Read-only, no lock: the thresholds are read before the transaction opens (a params cache
// miss takes a pool connection), then the user row, the best reputation and the review count on one read-only
// REPEATABLE READ transaction, so the two roles see the same moment.
func (s *Service) Eligibility(ctx context.Context, userID string) (oapi.RoleEligibility, error) {
	lim, err := s.limits(ctx)
	if err != nil {
		return oapi.RoleEligibility{}, err
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return oapi.RoleEligibility{}, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	u, err := accountdb.New(tx).GetUserByID(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return oapi.RoleEligibility{}, yterr.ErrUnauthenticated
	}
	if err != nil {
		return oapi.RoleEligibility{}, fmt.Errorf("user: %w", err)
	}
	var out oapi.RoleEligibility
	for _, arbitrator := range []bool{false, true} {
		conds, err := s.conditions(ctx, tx, userID, u.IsReviewer, arbitrator, lim)
		if err != nil {
			return oapi.RoleEligibility{}, err
		}
		// AI accounts never; a banned user cannot call the switch (Gates.Active → 403 ACCOUNT_BANNED), so eligible=true
		// would promise a switch that fails.
		d := oapi.RoleEligibilityDetail{Eligible: u.Kind == "human" && u.Status != "banned", Conditions: make([]oapi.RoleCondition, 0, len(conds))}
		for _, c := range conds {
			d.Eligible = d.Eligible && c.Met
			rc := oapi.RoleCondition{Requirement: c.Requirement, Met: c.Met, Required: intPtr(c.Required), Current: intPtr(c.Current)}
			if c.Domain != nil {
				dom := oapi.Domain(*c.Domain)
				rc.Domain = &dom
			}
			d.Conditions = append(d.Conditions, rc)
		}
		if arbitrator {
			out.Arbitrator = d
		} else {
			out.Reviewer = d
		}
	}
	return out, nil
}

func intPtr(v *int64) *int {
	if v == nil {
		return nil
	}
	n := int(*v)
	return &n
}

// gapError is 403 FORBIDDEN with a message that names each gap and details {gaps: [...]}.
func gapError(arbitrator bool, gaps []Gap) error {
	msg := "暂不满足评审员资格："
	if arbitrator {
		msg = "暂不满足仲裁员资格："
	}
	for i, g := range gaps {
		if i > 0 {
			msg += "；"
		}
		switch g.Requirement {
		case GapReviewer:
			msg += "需要先开启评审员"
		case GapReputation:
			msg += "需要至少一个领域信誉达到 " + strconv.FormatInt(*g.Required, 10) + "，目前最高 " +
				strconv.FormatInt(*g.Current, 10) + "，还差 " + strconv.FormatInt(*g.Missing, 10)
		case GapReviews:
			msg += "需要完成 " + strconv.FormatInt(*g.Required, 10) + " 次评审，目前 " +
				strconv.FormatInt(*g.Current, 10) + " 次，还差 " + strconv.FormatInt(*g.Missing, 10) + " 次"
		}
	}
	return yterr.New(http.StatusForbidden, oapi.FORBIDDEN, msg).WithDetails(map[string]any{"gaps": gaps})
}
