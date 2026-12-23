package claim

// snapshot.go: the evidence snapshot of a claim for the AI summary (FR-PL-3, CI-D-001) and its evidence_hash.
// ai-service reads it through the internal API (api/internal.openapi.yaml, getClaimEvidenceSnapshot) with the hash
// its task was created for; the server answers only while the claim's evidence still has that hash. Read-only.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// SnapshotItem is one active evidence item of the snapshot (EvidenceSnapshot.items). Every text is user-written and
// untrusted: ai-service hands it to the model as data.
type SnapshotItem struct {
	EvidenceID string  `json:"evidence_id"`
	Stance     string  `json:"stance"`
	Body       string  `json:"body"`
	SourceURL  *string `json:"source_url"`
}

// EvidenceSnapshot is the body of getClaimEvidenceSnapshot (components.schemas.EvidenceSnapshot): the claim's active
// evidence, id ascending, and the hash computed over exactly these items.
type EvidenceSnapshot struct {
	ClaimID      string         `json:"claim_id"`
	EvidenceHash string         `json:"evidence_hash"`
	Items        []SnapshotItem `json:"items"`
}

// EvidenceHash is components.schemas.EvidenceHash: lower-case hex SHA-256 of the records
// `<id> 0x1F <stance> 0x1F <hex SHA-256 of body> 0x0A` of the given (active) items, ordered by id in byte order.
// No items: the SHA-256 of the empty string. Source links, materials, tips and times are not part of it. The items
// are sorted here as well, so the result never depends on the order the caller read them in.
func EvidenceHash(items []SnapshotItem) string {
	sorted := slices.Clone(items)
	slices.SortFunc(sorted, func(a, b SnapshotItem) int { return strings.Compare(a.EvidenceID, b.EvidenceID) })
	var buf bytes.Buffer
	for _, it := range sorted {
		body := sha256.Sum256([]byte(it.Body))
		buf.WriteString(it.EvidenceID)
		buf.WriteByte(0x1F)
		buf.WriteString(it.Stance)
		buf.WriteByte(0x1F)
		buf.WriteString(hex.EncodeToString(body[:]))
		buf.WriteByte(0x0A)
	}
	sum := sha256.Sum256(buf.Bytes())
	return hex.EncodeToString(sum[:])
}

// errUnknownClaim: no claim has the id (404 NOT_FOUND of the internal API).
var errUnknownClaim = errors.New("claim: unknown id")

// SnapshotOn reads the evidence snapshot of claimID on q (a pool, or the caller's transaction: the FR-PL-3 request
// path computes the hash inside its own transaction, AGENTS.md §8). A claim in any state is served; an unknown id is
// errUnknownClaim. Two statements: call it on a REPEATABLE READ transaction when they must see one snapshot.
func SnapshotOn(ctx context.Context, q claimdb.DBTX, claimID string) (EvidenceSnapshot, error) {
	db := claimdb.New(q)
	ok, err := db.ClaimExists(ctx, claimID)
	if err != nil {
		return EvidenceSnapshot{}, fmt.Errorf("snapshot: claim: %w", err)
	}
	if !ok {
		return EvidenceSnapshot{}, errUnknownClaim
	}
	rows, err := db.ListEvidenceSnapshot(ctx, claimID)
	if err != nil {
		return EvidenceSnapshot{}, fmt.Errorf("snapshot: evidences: %w", err)
	}
	items := make([]SnapshotItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, SnapshotItem{EvidenceID: r.ID, Stance: r.Stance, Body: r.Body, SourceURL: r.SourceUrl})
	}
	return EvidenceSnapshot{ClaimID: claimID, EvidenceHash: EvidenceHash(items), Items: items}, nil
}

// EvidenceSnapshot reads the snapshot of claimID on one read-only REPEATABLE READ transaction, so the existence
// check and the items come from the same moment.
func (s *Service) EvidenceSnapshot(ctx context.Context, claimID string) (EvidenceSnapshot, error) {
	var snap EvidenceSnapshot
	err := s.readTx(ctx, func(tx pgx.Tx) error {
		var err error
		snap, err = SnapshotOn(ctx, tx, claimID)
		return err
	})
	return snap, err
}

// The internal API's error codes (components.schemas.InternalError). The body is {code, message} only: no request
// id, no details (additionalProperties: false). message is for logs and never shown to a user.
const (
	InternalValidationFailed = "VALIDATION_FAILED"
	InternalUnauthorized     = "UNAUTHORIZED"
	InternalNotFound         = "NOT_FOUND"
	InternalContentChanged   = "CONTENT_CHANGED"
)

// InternalError is components.schemas.InternalError.
type InternalError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// WriteInternalError answers status with an InternalError body and stops the handler chain.
func WriteInternalError(c *gin.Context, status int, code, message string) {
	c.Header("Cache-Control", "no-store")
	c.AbortWithStatusJSON(status, InternalError{Code: code, Message: message})
}

var evidenceHashRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// RegisterInternal mounts the claim module's internal route on g, which cmd/api has already put behind the
// X-Internal-Token check (the group /internal/ai). Never reachable through Nginx.
func RegisterInternal(g gin.IRoutes, d Deps) {
	h := &internalHandlers{svc: NewService(d)}
	g.GET("/evidence/:claim_id", h.getClaimEvidenceSnapshot)
}

type internalHandlers struct{ svc *Service }

// getClaimEvidenceSnapshot: GET /internal/ai/evidence/{claim_id}?evidence_hash= → 200 EvidenceSnapshot when the
// claim's current hash equals the parameter; 409 CONTENT_CHANGED when it differs (a new task asks for the new hash);
// 404 for an unknown id; 400 when a parameter does not match its pattern.
func (h *internalHandlers) getClaimEvidenceSnapshot(c *gin.Context) {
	claimID := c.Param("claim_id")
	if !ids.ValidULID(claimID) {
		WriteInternalError(c, http.StatusBadRequest, InternalValidationFailed, "claim_id is not a ULID")
		return
	}
	q := c.Request.URL.Query()["evidence_hash"]
	if len(q) != 1 || !evidenceHashRe.MatchString(q[0]) {
		WriteInternalError(c, http.StatusBadRequest, InternalValidationFailed, "evidence_hash must be one lower-case hex SHA-256")
		return
	}
	snap, err := h.svc.EvidenceSnapshot(c.Request.Context(), claimID)
	switch {
	case errors.Is(err, errUnknownClaim):
		WriteInternalError(c, http.StatusNotFound, InternalNotFound, "unknown claim_id")
		return
	case err != nil:
		httpx.WriteError(c, err) // 500, logged by the access log; ai-service retries any 5xx (CI-D-001 (3))
		return
	}
	if snap.EvidenceHash != q[0] {
		WriteInternalError(c, http.StatusConflict, InternalContentChanged, "the claim's evidence no longer matches evidence_hash")
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, snap)
}
