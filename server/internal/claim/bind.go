package claim

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// bindClaimSource (FR-PL-5): the user confirms in the side panel that the current page belongs to a claim (「就是这条」).
// This module owns claim_sources, so the write lives here although the contract tags the operation `lookup`.

// maxBindBody bounds bindClaimSource bodies: a 2048-character url, every character JSON-escaped as \uXXXX.
const maxBindBody = 16 << 10

// BindWindow is the window of lookup.bind_per_hour (E28: the 21st bind in one hour is refused).
const BindWindow = time.Hour

// MaxCandidateRank is BindSourceRequest.candidate_rank's maximum (at most 5 candidates, spec 13.1).
const MaxCandidateRank = 5

// errBindRateLimited is E28: "返回 429，提示稍后再试".
var errBindRateLimited = yterr.New(http.StatusTooManyRequests, oapi.BINDRATELIMITED, "确认次数过多，请稍后再试")

// bindVias is BindSourceRequest.via. It is checked but not stored: neither claim_sources nor claim.source_bound has a
// column for it.
var bindVias = map[string]bool{"manual": true, "ai": true}

// BindConfig is read before the claim check and the transaction (AGENTS.md §8: a params cache miss takes a pool
// connection).
type BindConfig struct {
	StripParams []string // lookup.strip_params
	PerHour     int64    // lookup.bind_per_hour
}

// LoadBindConfig reads lookup.strip_params and lookup.bind_per_hour.
func (s *Service) LoadBindConfig(ctx context.Context) (BindConfig, error) {
	cc, err := s.LoadCreateConfig(ctx)
	if err != nil {
		return BindConfig{}, err
	}
	n, err := s.Params.Int(ctx, "lookup.bind_per_hour")
	if err != nil {
		return BindConfig{}, fmt.Errorf("config lookup.bind_per_hour: %w", err)
	}
	if n < 1 {
		return BindConfig{}, fmt.Errorf("config lookup.bind_per_hour < 1: %d", n)
	}
	return BindConfig{StripParams: cc.StripParams, PerHour: n}, nil
}

// ParseBind validates a BindSourceRequest and normalises its url (testdata/url_normalize.json, the same rules as
// lookupClaims, so the binding is found by the next lookup of the same page however it is written).
func ParseBind(strip []string, body []byte) (lookup.NormalizedURL, error) {
	obj, ok := jsonx.Object(body)
	if !ok {
		return lookup.NormalizedURL{}, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	var fields []yterr.FieldError
	bad := func(field, rule, msg string) {
		fields = append(fields, yterr.FieldError{Field: field, Rule: rule, Message: msg})
	}
	var norm lookup.NormalizedURL
	raw, present := obj["url"]
	if v, isStr := jsonx.String(raw); !present || !isStr || v == "" {
		bad("url", "required", "请提供当前网页的网址")
	} else if len([]rune(v)) > lookup.MaxURLLength {
		bad("url", "max_length", "网址过长")
	} else {
		n, err := lookup.NormalizeURL(v, strip)
		switch {
		case errors.Is(err, lookup.ErrTooLong):
			bad("url", "max_length", "网址过长")
		case errors.Is(err, lookup.ErrUnsupportedScheme):
			bad("url", "scheme", "只能绑定 http 或 https 网页")
		case err != nil:
			bad("url", "url", "网址格式不正确")
		default:
			norm = n
		}
	}
	if v, isStr := jsonx.String(obj["via"]); !isStr || !bindVias[v] {
		bad("via", "enum", "确认方式不正确")
	}
	if raw, present := obj["candidate_rank"]; present && string(raw) != "null" {
		if n, isInt := jsonx.IntLiteral(string(raw)); !isInt || n < 1 || n > MaxCandidateRank {
			bad("candidate_rank", "range", fmt.Sprintf("候选序号须为 1 到 %d", MaxCandidateRank))
		}
	}
	if len(fields) > 0 {
		return lookup.NormalizedURL{}, yterr.Validation(fields[0].Message, fields...)
	}
	return norm, nil
}

// bindable checks, on a pool connection and outside any transaction, that userID may bind to claimID: unknown → 404;
// folded → 409 CLAIM_FOLDED (E34) for its author and 404 for anyone else (a folded claim exists only for its author,
// CI-B-004 (3)). It also reports whether urlHash is already bound to the claim: such a confirm changes nothing and is
// answered 200 at once (E27, "repeated or concurrent confirms all return 200"), without the rate limiter, because E28
// limits new bindings ("绑定第 21 次"). It runs before the rate limiter, so a request that could never bind uses no
// quota. Bind checks again under the row lock.
func (s *Service) bindable(ctx context.Context, claimID, userID, urlHash string) (bound bool, err error) {
	q := claimdb.New(s.Pool)
	row, err := q.GetClaim(ctx, claimID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, errNotFound
	}
	if err != nil {
		return false, fmt.Errorf("get claim: %w", err)
	}
	if err := foldedRule(row.Status == "folded", row.CreatorID, userID); err != nil {
		return false, err
	}
	bound, err = q.ClaimSourceExists(ctx, claimdb.ClaimSourceExistsParams{UrlHash: urlHash, ClaimID: claimID})
	if err != nil {
		return false, fmt.Errorf("claim source exists: %w", err)
	}
	return bound, nil
}

func foldedRule(folded bool, creatorID, userID string) error {
	if !folded {
		return nil
	}
	if creatorID != userID {
		return errNotFound
	}
	return errClaimFolded
}

// Bind binds the normalised URL to claimID for userID in tx (E27): INSERT ... ON CONFLICT (url_hash, claim_id) DO
// NOTHING, so a repeated or concurrent confirm of the same pair, by the same user or another one, leaves one row
// (bound_by = the first) and one claim.source_bound event, and every caller gets the same answer. The claims row is
// read FOR SHARE (Directory.Claim): a fold that runs at the same time waits for this commit, and a bind after the fold
// is refused as in bindable. It reports whether this call inserted the row.
func (s *Service) Bind(ctx context.Context, tx pgx.Tx, claimID, userID string, u lookup.NormalizedURL, now time.Time) (bool, error) {
	c, err := Directory{}.Claim(ctx, tx, claimID)
	if errors.Is(err, ErrNotFound) {
		return false, errNotFound
	}
	if err != nil {
		return false, err
	}
	if err := foldedRule(c.Folded, c.CreatorID, userID); err != nil {
		return false, err
	}
	n, err := claimdb.New(tx).InsertClaimSource(ctx, claimdb.InsertClaimSourceParams{
		ID: ids.NewULID(), ClaimID: claimID, UrlHash: u.URLHash, Url: u.URL, BoundBy: userID, Now: now,
	})
	if err != nil {
		return false, fmt.Errorf("insert claim source: %w", err)
	}
	if n == 0 {
		return false, nil
	}
	if _, err := s.Out.Write(ctx, tx, outbox.Event{
		Topic: TopicClaim, EventType: "claim.source_bound", Version: 1, AggregateType: "claim", AggregateID: claimID, PartitionKey: claimID,
		Payload: sourceBound{ClaimID: claimID, URLHash: u.URLHash, BoundBy: userID},
	}); err != nil {
		return false, fmt.Errorf("outbox claim.source_bound: %w", err)
	}
	return true, nil
}

// bindClaimSource: POST /claims/{claim_id}/sources → 200 BindSourceResponse. Active: a guest gets 401 (E14, the
// client shows the login prompt and binds nothing), a banned account 403 ACCOUNT_BANNED. Not an Idempotency-Key
// endpoint: the natural key (url_hash, claim_id) makes it idempotent (E27). Order: body → config → claim check (404,
// 409) and "already bound?" → rate limit (E28, lookup.bind_per_hour per user per hour, 429 BIND_RATE_LIMITED with
// Retry-After) → one transaction → lookup cache invalidation.
//
// A confirm of a pair that is already bound answers 200 without using quota, so a repeat never turns into a 429
// (E27). A confirm that passes the limiter uses one unit even if the transaction then fails (a fold between the check
// and the transaction → 409, or a 500): giving it back could let parallel requests pass the limit, and both are rare.
// Two parallel first confirms of one pair both pass "already bound?" and both use a unit; only one inserts.
func (h *handlers) bindClaimSource(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	claimID := c.Param("claim_id")
	if !ids.ValidULID(claimID) {
		httpx.WriteError(c, errNotFound)
		return
	}
	body, err := idempotency.ReadBody(c, maxBindBody+1)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"}))
		return
	}
	if len(body) > maxBindBody {
		httpx.WriteError(c, yterr.Validation("请求内容过长", yterr.FieldError{Field: "body", Rule: "max_bytes", Message: "请求内容过长"}))
		return
	}
	ctx := c.Request.Context()
	cfg, err := h.svc.LoadBindConfig(ctx)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	u, err := ParseBind(cfg.StripParams, body)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	bound, err := h.svc.bindable(ctx, claimID, p.UserID, u.URLHash)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	if bound {
		h.forgetSource(ctx, "bindClaimSource", u.URLHash) // as below: this caller's next lookup must see the binding
		h.pages().Forget(ctx, claimID)
		c.JSON(http.StatusOK, oapi.BindSourceResponse{ClaimId: claimID, UrlHash: u.URLHash, Bound: true})
		return
	}
	if ok, wait := h.limit.Allow(ctx, "bind", p.UserID, cfg.PerHour, BindWindow); !ok {
		httpx.WriteError(c, errBindRateLimited.WithHeader("Retry-After", RetryAfter(wait)))
		return
	}
	err = db.InTx(ctx, h.svc.Pool, func(tx pgx.Tx) error {
		_, err := h.svc.Bind(ctx, tx, claimID, p.UserID, u, h.svc.Clock.Now())
		return err
	})
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	// Invalidate on every success, not only when this call inserted: a racing confirm of the same pair waits on the
	// unique index for the first insert's commit and may answer before the first caller has deleted the cache entry;
	// deleting here too means that whoever got 200 sees the binding in their next lookup (architecture 9.6 step 5).
	h.forgetSource(ctx, "bindClaimSource", u.URLHash)
	h.pages().Forget(ctx, claimID) // sources_count of the claim page (NFR-CACHE)
	c.JSON(http.StatusOK, oapi.BindSourceResponse{ClaimId: claimID, UrlHash: u.URLHash, Bound: true})
}
