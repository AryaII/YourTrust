package account

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/account/accountdb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// The public profile (getUserProfile, FR-AC-7): nickname, the score in every domain, the counts of what a visitor can
// open, and the approved certification types. Guests may read it (conventions §7). Never: contact data, roles,
// status, balance.

var errUserNotFound = yterr.New(http.StatusNotFound, oapi.NOTFOUND, "用户不存在")

// AuthorCounts gives the public counts of an author (module claim's AuthorCounts, through cmd/api). It runs on the
// pool with no transaction open. nil in Deps = NoAuthorCounts.
type AuthorCounts interface {
	AuthorCounts(ctx context.Context, userID string) (claims, evidences int64, err error)
}

// NoAuthorCounts is AuthorCounts when module claim is not wired (module tests): 0 and 0.
type NoAuthorCounts struct{}

// AuthorCounts returns 0, 0.
func (NoAuthorCounts) AuthorCounts(context.Context, string) (int64, int64, error) { return 0, 0, nil }

// Profile returns the public profile of userID; unknown or malformed → 404. A banned account's profile is still
// shown: its content stays readable, and the ban is not public data.
func (s *Service) Profile(ctx context.Context, userID string) (oapi.PublicProfile, error) {
	if !ids.ValidULID(userID) {
		return oapi.PublicProfile{}, errUserNotFound
	}
	u, err := s.Q.GetUserByID(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return oapi.PublicProfile{}, errUserNotFound
	}
	if err != nil {
		return oapi.PublicProfile{}, fmt.Errorf("profile user: %w", err)
	}
	reps, err := s.Q.ListReputation(ctx, userID)
	if err != nil {
		return oapi.PublicProfile{}, fmt.Errorf("profile reputation: %w", err)
	}
	certs, err := s.Q.ListApprovedCertifications(ctx, userID)
	if err != nil {
		return oapi.PublicProfile{}, fmt.Errorf("profile certifications: %w", err)
	}
	claims, evidences, err := s.Authors.AuthorCounts(ctx, userID)
	if err != nil {
		return oapi.PublicProfile{}, err
	}
	types, details := profileCertifications(certs)
	return oapi.PublicProfile{
		Id: u.ID, Nickname: u.Nickname, Reputation: allDomains(reps),
		ClaimsCount: int(claims), EvidencesCount: int(evidences), Certifications: types, CertificationDetails: &details,
		ServiceRating: s.serviceRating(ctx, userID),
	}, nil
}

// serviceRating is PublicProfile.service_rating (FR-BT-8, CI-O-008): nil (absent) when module bounty is not wired or
// its read failed (logged; the rest of the profile is still shown).
func (s *Service) serviceRating(ctx context.Context, userID string) *oapi.ServiceRatingSummary {
	if s.Ratings == nil {
		return nil
	}
	r, err := s.Ratings.ServiceRating(ctx, userID)
	if err != nil {
		if s.Log != nil {
			s.Log.WarnContext(ctx, "service rating unavailable", "user_id", userID, "err", err.Error())
		}
		return nil
	}
	return &r
}

// profileCertification is one item of PublicProfile.certification_details (the generated type is anonymous).
type profileCertification = struct {
	Domain *oapi.Domain `json:"domain"`
	Type   string       `json:"type"`
}

// profileCertifications maps the approved certifications (in the order applied for) to the two fields of
// PublicProfile (CI-B-025 (2)): certification_details, each distinct (type, domain) once, a domain certification
// with its domain and the others with domain null (the shape of UserMe.certifications); and the deprecated
// certifications, each distinct type once, filled until the owner deletes it (docs/deferred.md row 42). Both are []
// (never null) when nothing is approved.
func profileCertifications(certs []accountdb.ListApprovedCertificationsRow) ([]string, []profileCertification) {
	types, details := []string{}, []profileCertification{}
	seenType, seenDetail := map[string]bool{}, map[string]bool{}
	for _, c := range certs {
		if !seenType[c.Type] {
			seenType[c.Type] = true
			types = append(types, c.Type)
		}
		if k := c.Type + "|" + c.Domain; !seenDetail[k] {
			seenDetail[k] = true
			var d *oapi.Domain
			if c.Domain != "" {
				v := oapi.Domain(c.Domain)
				d = &v
			}
			details = append(details, profileCertification{Domain: d, Type: c.Type})
		}
	}
	return types, details
}

// getUserProfile: GET /users/{user_id} → 200 PublicProfile. Optional: guests allowed, a sent token is checked.
func (h *handlers) getUserProfile(c *gin.Context) {
	p, err := h.svc.Profile(c.Request.Context(), c.Param("user_id"))
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}
