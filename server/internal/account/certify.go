package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/account/accountdb"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// createCertification (FR-AC-2, CI-B-030). Limits of CertificationRequest.
const (
	certMaterialsMin = 1
	certMaterialsMax = 5
	certKeyMax       = 512  // bytes, the shape rule of evidence material keys
	certDetailMax    = 1000 // characters
	maxCertBody      = 8 << 10
)

var (
	errCertExists = yterr.New(http.StatusConflict, oapi.CERTIFICATIONEXISTS, "你已有相同的认证申请或认证")
	// errCertUnavailable: the module was built without a detail key. cmd/api refuses to start without one, so a
	// running server never answers it; the contract lists no 503 here.
	errCertUnavailable = yterr.New(http.StatusServiceUnavailable, oapi.SERVICEUNAVAILABLE, "暂时不能提交认证申请，请稍后再试")
)

// CertMaterials checks the materials of a certification request against the object store: every key must be an
// object userID uploaded with purpose certification (certification/<user_id>/<ulid>), of an accepted type and size.
// Module claim implements it (claim.CertificationVerifier); cmd/api adapts it, since account may not import claim.
// A key that fails → an error wrapping ErrMaterialInvalid; the store not configured or down → ErrMaterialsUnavailable.
// Implementations never use PostgreSQL (it is called inside the request's transaction, AGENTS.md §8).
type CertMaterials interface {
	VerifyCertification(ctx context.Context, userID string, keys []string) error
}

var (
	// ErrMaterialInvalid: a key names no usable certification object of the caller.
	ErrMaterialInvalid = errors.New("certification material invalid")
	// ErrMaterialsUnavailable: the object store cannot be asked now.
	ErrMaterialsUnavailable = errors.New("certification materials unavailable")
)

// NoCertMaterials refuses every material as unavailable (no object store configured).
type NoCertMaterials struct{}

// VerifyCertification always fails with ErrMaterialsUnavailable.
func (NoCertMaterials) VerifyCertification(context.Context, string, []string) error {
	return ErrMaterialsUnavailable
}

// CertTickets is the seam for the back office (CI-B-030 (3)): when it exists, it opens a certification ticket for a
// new request on the request's transaction and sets certifications.ticket_id. Until then NoCertTickets writes
// nothing, and a pending request is itself the backlog (docs/deferred.md row 56), as arbitration.NoTickets does.
type CertTickets interface {
	CertificationCreated(ctx context.Context, tx pgx.Tx, certID, userID string) error
}

// NoCertTickets writes no ticket.
type NoCertTickets struct{}

// CertificationCreated does nothing.
func (NoCertTickets) CertificationCreated(context.Context, pgx.Tx, string, string) error { return nil }

// CertInput is a validated createCertification body.
type CertInput struct {
	Type   string
	Domain string // "" for real_name and media
	Keys   []string
	Detail string // "" = absent or blank: stored as NULL
}

// ParseCertification validates a createCertification body (CertificationRequest, CI-B-030 (4)): type real_name,
// domain or media; domain a Domain code, required when type is domain and absent otherwise; material_keys 1 to 5
// object keys, each at most once; detail at most 1000 characters. Every field error is listed (400 VALIDATION_FAILED).
func ParseCertification(body []byte) (CertInput, error) {
	obj, ok := jsonx.Object(body)
	if !ok {
		return CertInput{}, badJSON()
	}
	var in CertInput
	var fields []yterr.FieldError
	bad := func(field, rule, msg string) {
		fields = append(fields, yterr.FieldError{Field: field, Rule: rule, Message: msg})
	}
	typ, _ := jsonx.String(obj["type"])
	switch oapi.CertificationRequestType(typ) {
	case oapi.CertificationRequestTypeRealName, oapi.CertificationRequestTypeDomain, oapi.CertificationRequestTypeMedia:
		in.Type = typ
	default:
		bad("type", "enum", "认证类型只能是实名、领域或媒体")
	}
	rawDomain, hasDomain := obj["domain"]
	if hasDomain && string(rawDomain) == "null" {
		hasDomain = false // null is read as absent
	}
	switch {
	case hasDomain:
		d, ok := jsonx.String(rawDomain)
		switch {
		case !ok || !validDomain(d):
			bad("domain", "enum", "领域不正确")
		case in.Type != "" && in.Type != string(oapi.CertificationRequestTypeDomain):
			bad("domain", "absent", "只有领域认证需要选择领域")
		default:
			in.Domain = d
		}
	case in.Type == string(oapi.CertificationRequestTypeDomain):
		bad("domain", "required", "领域认证须选择领域")
	}
	if keys, msg := parseCertKeys(obj["material_keys"]); msg != "" {
		bad("material_keys", "material_key", msg)
	} else {
		in.Keys = keys
	}
	if raw, ok := obj["detail"]; ok && string(raw) != "null" {
		d, ok := jsonx.String(raw)
		switch {
		case !ok:
			bad("detail", "type", "补充说明须为文字")
		case utf8.RuneCountInString(d) > certDetailMax:
			bad("detail", "length", fmt.Sprintf("补充说明最多 %d 个字", certDetailMax))
		case strings.TrimSpace(d) != "":
			in.Detail = d
		}
	}
	if len(fields) > 0 {
		return CertInput{}, yterr.Validation(fields[0].Message, fields...)
	}
	return in, nil
}

// parseCertKeys returns the keys of material_keys, or a message for the field. The object itself is checked by
// CertMaterials; here only the shape (non-empty printable ASCII without spaces or "..", at most certKeyMax bytes).
func parseCertKeys(raw json.RawMessage) ([]string, string) {
	var items []json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &items) != nil || items == nil {
		return nil, "请上传认证材料"
	}
	if len(items) < certMaterialsMin || len(items) > certMaterialsMax {
		return nil, fmt.Sprintf("认证材料须为 %d 到 %d 个", certMaterialsMin, certMaterialsMax)
	}
	keys := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, it := range items {
		v, ok := jsonx.String(it)
		if !ok || !validCertKey(v) {
			return nil, "材料标识无效，请重新上传"
		}
		if seen[v] {
			return nil, "同一材料不能重复添加"
		}
		seen[v] = true
		keys = append(keys, v)
	}
	return keys, ""
}

func validCertKey(v string) bool {
	if v == "" || len(v) > certKeyMax || strings.Contains(v, "..") {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] <= ' ' || v[i] >= 0x7f {
			return false
		}
	}
	return true
}

// certMaterialError maps a CertMaterials error to the 400 of the contract; any other error passes through (500).
func certMaterialError(err error) error {
	switch {
	case errors.Is(err, ErrMaterialsUnavailable):
		return yterr.Validation("暂时不能上传材料，请稍后再试",
			yterr.FieldError{Field: "material_keys", Rule: "unavailable", Message: "暂时不能上传材料，请稍后再试"})
	case errors.Is(err, ErrMaterialInvalid):
		return yterr.Validation("材料无效或已过期，请重新上传",
			yterr.FieldError{Field: "material_keys", Rule: "material_key", Message: "材料无效或已过期，请重新上传"})
	}
	return err
}

// CreateCertification stores userID's request in tx (FR-AC-2, CI-B-030): the user's certification requests are
// serialised by a transaction-scoped advisory lock, then a pending or approved request of the same (type, domain)
// is 409 CERTIFICATION_EXISTS (a rejected one does not count), then the row is inserted as pending with the keys and
// the sealed detail. The materials were verified before (they need the network; nothing is locked yet). No domain
// event; the ticket seam writes nothing today. Nothing here takes a second pool connection.
func (s *Service) CreateCertification(ctx context.Context, tx pgx.Tx, userID string, in CertInput, now time.Time) (oapi.Certification, error) {
	if s.Detail == nil {
		return oapi.Certification{}, errCertUnavailable
	}
	q := accountdb.New(tx)
	if err := q.LockUserCertifications(ctx, userID); err != nil {
		return oapi.Certification{}, fmt.Errorf("lock certifications: %w", err)
	}
	exists, err := q.LiveCertificationExists(ctx, accountdb.LiveCertificationExistsParams{UserID: userID, Type: in.Type, Domain: in.Domain})
	if err != nil {
		return oapi.Certification{}, fmt.Errorf("live certification: %w", err)
	}
	if exists {
		return oapi.Certification{}, errCertExists
	}
	id := ids.NewULID()
	var sealed []byte
	if in.Detail != "" {
		if sealed, err = s.Detail.Seal(id, []byte(in.Detail)); err != nil {
			return oapi.Certification{}, err
		}
	}
	now = now.UTC().Truncate(time.Microsecond) // what PostgreSQL stores, so the answer equals a later read
	if err := q.InsertCertification(ctx, accountdb.InsertCertificationParams{
		ID: id, UserID: userID, Type: in.Type, Domain: in.Domain, MaterialKeys: in.Keys, DetailEnc: sealed, Now: now,
	}); err != nil {
		return oapi.Certification{}, fmt.Errorf("insert certification: %w", err)
	}
	if err := s.Tickets.CertificationCreated(ctx, tx, id, userID); err != nil {
		return oapi.Certification{}, fmt.Errorf("certification ticket: %w", err)
	}
	out := oapi.Certification{Id: id, Type: in.Type, Status: oapi.CertificationStatusPending, CreatedAt: now}
	if in.Domain != "" {
		d := oapi.Domain(in.Domain)
		out.Domain = &d
	}
	return out, nil
}

// createCertification: POST /certifications (x-idempotent) → 201 Certification. Active: a banned account gets 403
// ACCOUNT_BANNED. The order follows "Slow work before the transaction" of the idempotency README (CI-B-032 (a)), as
// createEvidence does: the body (400; nothing stored, the object store not asked), the key; idempotency.Lookup on the
// pool answers a replay (the stored 201) and a reused key (422) without calling the object store; then the materials
// are verified outside any transaction, so no pool connection is held while the store answers; then idempotency.Run
// takes the per-user lock and writes. A refusal of the material check is answered from inside Run, so a retry that
// raced its own first request is replayed. The detail never reaches a log: only the error kinds are logged, never the
// body.
func (h *handlers) createCertification(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	body, err := idempotency.ReadBody(c, maxCertBody+1)
	if err != nil {
		httpx.WriteError(c, badJSON())
		return
	}
	if len(body) > maxCertBody {
		httpx.WriteError(c, yterr.Validation("请求内容过长", yterr.FieldError{Field: "body", Rule: "max_bytes", Message: "请求内容过长"}))
		return
	}
	in, err := ParseCertification(body)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	key := c.GetHeader(idempotency.HeaderKey)
	if !idempotency.ValidKey(key) {
		httpx.WriteError(c, idempotency.ErrKeyRequired)
		return
	}
	hash, err := idempotency.RequestHash(c.Request.Method, c.Request.URL.Path, body)
	if err != nil {
		httpx.WriteError(c, badJSON())
		return
	}
	ctx := c.Request.Context()
	req := idempotency.Request{UserID: p.UserID, Key: key, Hash: hash}
	resp, found, err := h.idem.Lookup(ctx, req) // a replay or a reused key never asks the object store
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	if !found {
		// The object store is asked here, outside any transaction: no pool connection is held while it answers.
		verr := h.svc.CertMaterials.VerifyCertification(ctx, p.UserID, in.Keys)
		if verr != nil {
			if errors.Is(verr, ErrMaterialsUnavailable) && h.svc.Log != nil {
				// The client sees a 400; keep the store's cause for the operator (no keys, no body).
				h.svc.Log.WarnContext(ctx, "certification materials: object store unavailable", "err", verr.Error())
			}
			verr = certMaterialError(verr)
		}
		resp, err = h.idem.Run(ctx, req, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
			if verr != nil {
				// Run decides the refusal too: a retry whose first request committed after our Lookup is replayed (or
				// gets 409 REQUEST_IN_PROGRESS) instead of a 400; nothing is stored for an error.
				return 0, nil, verr
			}
			out, err := h.svc.CreateCertification(ctx, tx, p.UserID, in, h.svc.Clock.Now())
			if err != nil {
				return 0, nil, err
			}
			return http.StatusCreated, out, nil
		})
		if err != nil {
			httpx.WriteError(c, err)
			return
		}
	}
	if resp.Replayed {
		c.Header(idempotency.HeaderReplayed, "true")
	}
	c.Header("Cache-Control", "private, no-store")
	c.Data(resp.Status, "application/json; charset=utf-8", resp.Body)
}
