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
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Favourites (FR-CL-7): a user saves a claim or a bounty; it shows under 我的收藏 on the profile page. A second save of
// the same target writes nothing and answers the first row (uq_favourites), whatever its Idempotency-Key.

// maxFavouriteBody bounds addFavourite: two short fields.
const maxFavouriteBody = 1 << 10

var (
	// errFavouriteNotFound: removeFavourite of an unknown id or of another user's row (no difference, so ids of other
	// users' favourites cannot be probed).
	errFavouriteNotFound = yterr.New(http.StatusNotFound, oapi.NOTFOUND, "收藏不存在")
	// errFavouriteTarget: addFavourite of a target that does not exist or that the caller cannot see (a folded claim of
	// someone else). addFavourite declares no 404, so this is 400 on target_id (docs/contract-issues.md CI-B-023 (1)).
	errFavouriteTarget = yterr.Validation("收藏对象不存在", yterr.FieldError{Field: "target_id", Rule: "exists", Message: "说法或悬赏不存在或已被删除"})
)

// BountyChecker tells whether a bounty exists, on the caller's transaction (never a second pool connection, AGENTS.md
// §8). cmd/api implements it with module bounty's exported function; nil = NoBounties (every bounty is unknown).
type BountyChecker interface {
	BountyExists(ctx context.Context, tx pgx.Tx, bountyID string) (bool, error)
}

// NoBounties is BountyChecker when module bounty is not wired (module tests): no bounty exists.
type NoBounties struct{}

// BountyExists reports false.
func (NoBounties) BountyExists(context.Context, pgx.Tx, string) (bool, error) { return false, nil }

func bounties(b BountyChecker) BountyChecker {
	if b == nil {
		return NoBounties{}
	}
	return b
}

// FavouriteInput is a parsed addFavourite body.
type FavouriteInput struct {
	TargetType string
	TargetID   string
}

// ParseFavourite validates an addFavourite body: target_type claim or bounty, target_id a ULID.
func ParseFavourite(body []byte) (FavouriteInput, error) {
	obj, ok := jsonx.Object(body)
	if !ok {
		return FavouriteInput{}, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	var fields []yterr.FieldError
	t, _ := jsonx.String(obj["target_type"])
	if t != FavouriteClaim && t != FavouriteBounty {
		fields = append(fields, yterr.FieldError{Field: "target_type", Rule: "enum", Message: "收藏对象类型须为 claim 或 bounty"})
	}
	id, _ := jsonx.String(obj["target_id"])
	if !ids.ValidULID(id) {
		fields = append(fields, yterr.FieldError{Field: "target_id", Rule: "ulid", Message: "收藏对象 id 格式不正确"})
	}
	if len(fields) > 0 {
		return FavouriteInput{}, yterr.Validation("收藏参数不正确", fields...)
	}
	return FavouriteInput{TargetType: t, TargetID: id}, nil
}

// AddFavourite saves in for userID on tx (the idempotency transaction) and returns the favourite: the new row, or the
// caller's existing row of that target. A claim must be visible to the caller (getClaim's rule: a folded claim only to
// its creator) and is locked FOR SHARE until the commit, so a fold cannot slip in between; a bounty must exist.
func (s *Service) AddFavourite(ctx context.Context, tx pgx.Tx, userID string, in FavouriteInput) (oapi.Favourite, error) {
	q := claimdb.New(tx)
	switch in.TargetType {
	case FavouriteClaim:
		t, err := q.FavouriteClaimTarget(ctx, in.TargetID)
		if errors.Is(err, pgx.ErrNoRows) {
			return oapi.Favourite{}, errFavouriteTarget
		}
		if err != nil {
			return oapi.Favourite{}, fmt.Errorf("favourite target claim: %w", err)
		}
		if !visible(Viewer{LoggedIn: true, UserID: userID}, t.Status, t.CreatorID) {
			return oapi.Favourite{}, errFavouriteTarget
		}
	case FavouriteBounty:
		ok, err := s.Bounties.BountyExists(ctx, tx, in.TargetID)
		if err != nil {
			return oapi.Favourite{}, fmt.Errorf("favourite target bounty: %w", err)
		}
		if !ok {
			return oapi.Favourite{}, errFavouriteTarget
		}
	}
	r, err := q.InsertFavourite(ctx, claimdb.InsertFavouriteParams{
		ID: ids.NewULID(), UserID: userID, TargetType: in.TargetType, TargetID: in.TargetID, Now: s.Clock.Now(),
	})
	if err == nil {
		return favourite(r.ID, r.TargetType, r.TargetID, r.CreatedAt), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return oapi.Favourite{}, fmt.Errorf("insert favourite: %w", err)
	}
	// Already saved: ON CONFLICT waited for any concurrent insert to commit, and this new statement sees it.
	e, err := q.GetFavouriteByTarget(ctx, claimdb.GetFavouriteByTargetParams{UserID: userID, TargetType: in.TargetType, TargetID: in.TargetID})
	if err != nil {
		return oapi.Favourite{}, fmt.Errorf("existing favourite: %w", err)
	}
	return favourite(e.ID, e.TargetType, e.TargetID, e.CreatedAt), nil
}

// RemoveFavourite deletes the caller's favourite id. Unknown, already removed or another user's → 404.
func (s *Service) RemoveFavourite(ctx context.Context, userID, id string) error {
	if !ids.ValidULID(id) {
		return errFavouriteNotFound
	}
	n, err := claimdb.New(s.Pool).DeleteFavourite(ctx, claimdb.DeleteFavouriteParams{ID: id, UserID: userID})
	if err != nil {
		return fmt.Errorf("delete favourite: %w", err)
	}
	if n == 0 {
		return errFavouriteNotFound
	}
	return nil
}

// Favourites lists userID's favourites, newest first. A target that was folded or removed later stays listed: the
// client opens it and gets getClaim's or getBounty's answer.
func (s *Service) Favourites(ctx context.Context, userID string, pq PageQuery) (oapi.FavouritePage, error) {
	page := oapi.FavouritePage{Page: pq.Page, PageSize: pq.PageSize}
	err := s.readTx(ctx, func(tx pgx.Tx) error {
		q := claimdb.New(tx)
		total, err := q.CountFavourites(ctx, userID)
		if err != nil {
			return fmt.Errorf("count favourites: %w", err)
		}
		rows, err := q.ListFavourites(ctx, claimdb.ListFavouritesParams{
			UserID: userID, Lim: int32(pq.PageSize), Off: int32((pq.Page - 1) * pq.PageSize), //nolint:gosec // bounded by parsePage
		})
		if err != nil {
			return fmt.Errorf("list favourites: %w", err)
		}
		page.Items = sized(page.Items, len(rows)) // the generated item type is anonymous; items is [] when empty
		for i, r := range rows {
			it := &page.Items[i]
			it.CreatedAt, it.Id, it.TargetId = r.CreatedAt.UTC(), r.ID, r.TargetID
			it.TargetType = oapi.FavouritePageItemsTargetType(r.TargetType)
		}
		n := int(total)
		page.Total = &n
		page.HasMore = hasMore(pq.Page, pq.PageSize, total)
		return nil
	})
	return page, err
}

// MyFavouriteID is ClaimDetail.my_favourite_id: the caller's favourite of claimID, or nil. q is the pool.
func (s *Service) MyFavouriteID(ctx context.Context, q claimdb.DBTX, userID, claimID string) (*string, error) {
	return FavouriteID(ctx, q, userID, FavouriteClaim, claimID)
}

// sized returns a non-nil slice of n zero elements of S's element type (for generated anonymous item types).
func sized[S ~[]E, E any](_ S, n int) S { return make(S, n) }

func favourite(id, targetType, targetID string, at time.Time) oapi.Favourite {
	return oapi.Favourite{Id: id, TargetType: oapi.FavouriteTargetType(targetType), TargetId: targetID, CreatedAt: at.UTC()}
}

// listFavourites: GET /favourites → 200 FavouritePage, the caller's favourites newest first.
func (h *handlers) listFavourites(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	pq, err := parsePage(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	page, err := h.svc.Favourites(c.Request.Context(), p.UserID, pq)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.JSON(http.StatusOK, page)
}

// addFavourite: POST /favourites (x-idempotent) → 201 Favourite. The body is checked before the idempotency run, the
// target inside it. Saving a target already saved answers 201 with the first row (no second row, FR-CL-7).
func (h *handlers) addFavourite(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	body, err := idempotency.ReadBody(c, maxFavouriteBody+1)
	if err != nil || len(body) > maxFavouriteBody {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"}))
		return
	}
	in, err := ParseFavourite(body)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	h.idem.Handle(c, p.UserID, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		f, err := h.svc.AddFavourite(ctx, tx, p.UserID, in)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, f, nil
	})
}

// removeFavourite: DELETE /favourites/{favourite_id} → 200 Ok. Not the caller's, unknown or already removed → 404.
func (h *handlers) removeFavourite(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	if err := h.svc.RemoveFavourite(c.Request.Context(), p.UserID, c.Param("favourite_id")); err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, oapi.Ok{Ok: true})
}
