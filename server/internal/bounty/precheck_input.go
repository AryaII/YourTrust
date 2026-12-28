package bounty

// precheck_input.go: GET /internal/ai/precheck-input/{submission_id} (api/internal.openapi.yaml getPrecheckInput,
// CI-D-001 (1)). ai-service reads the text of one submission here; the ai.precheck_requested task carries ids only.
// Read-only: nothing here changes state, points or reputation. Every text field is user-written and untrusted; it is
// served as data and never logged.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// InternalError codes of api/internal.openapi.yaml (components.schemas.InternalError.code) that this route uses.
const internalNotFound = "NOT_FOUND"

// PrecheckInput is components.schemas.PrecheckInput. No code is generated from the internal contract: the struct is
// written by hand and TestFR_BT_5_PrecheckInputMatchesContract checks it against the YAML.
type PrecheckInput struct {
	BountyID     string         `json:"bounty_id"`
	SubmissionID string         `json:"submission_id"`
	Seq          int16          `json:"seq"`
	Requirements string         `json:"requirements"`
	Note         *string        `json:"note"`
	Items        []PrecheckItem `json:"items"`
}

// PrecheckItem is one entry of PrecheckInput.items, in the order the taker gave them.
type PrecheckItem struct {
	Stance        string  `json:"stance"`
	Body          string  `json:"body"`
	SourceURL     *string `json:"source_url"`
	MaterialCount int     `json:"material_count"`
}

// internalError is components.schemas.InternalError.
type internalError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// errUnknownSubmission: no submission has this id (404 NOT_FOUND).
var errUnknownSubmission = errors.New("unknown submission")

// InternalPool is the pool the internal routes read from (*pgxpool.Pool satisfies it).
type InternalPool interface {
	bountydb.DBTX
	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
}

// InternalDeps are what RegisterInternal needs.
type InternalDeps struct {
	Pool InternalPool
	// Claims gives getVerifyInput the claim's title and evidence hash (module claim's data, adapted in cmd/api).
	Claims VerifyClaims
}

// RegisterInternal mounts getPrecheckInput and getVerifyInput on g, which cmd/api has already put behind the X-Internal-Token check
// (the group /internal/ai). Nginx answers 404 for /internal/, so this is never reachable from a browser.
func RegisterInternal(g gin.IRoutes, d InternalDeps) {
	h := &internalHandlers{pool: d.Pool, claims: d.Claims}
	g.GET("/precheck-input/:submission_id", h.getPrecheckInput)
	g.GET("/verify-input/:bounty_id", h.getVerifyInput)
}

type internalHandlers struct {
	pool   InternalPool
	claims VerifyClaims
}

// getPrecheckInput answers 200 PrecheckInput for a known submission in any state (a late or repeated task still gets
// an answer), 404 NOT_FOUND for an unknown or malformed id. A database error is a 500 with the public error body;
// ai-service treats every 5xx as transient (CI-D-001 (3), CI-B-012 (1)).
func (h *internalHandlers) getPrecheckInput(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	in, err := LoadPrecheckInput(c.Request.Context(), h.pool, c.Param("submission_id"))
	switch {
	case errors.Is(err, errUnknownSubmission):
		c.AbortWithStatusJSON(http.StatusNotFound, internalError{Code: internalNotFound, Message: "unknown submission_id"})
	case err != nil:
		httpx.WriteError(c, err)
	default:
		c.JSON(http.StatusOK, in)
	}
}

// LoadPrecheckInput reads the pre-check input of submissionID with one query on q (a pool or a transaction).
func LoadPrecheckInput(ctx context.Context, q bountydb.DBTX, submissionID string) (PrecheckInput, error) {
	if !ids.ValidULID(submissionID) {
		return PrecheckInput{}, errUnknownSubmission
	}
	row, err := bountydb.New(q).GetPrecheckInput(ctx, submissionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return PrecheckInput{}, errUnknownSubmission
	}
	if err != nil {
		return PrecheckInput{}, fmt.Errorf("precheck input: %w", err)
	}
	// evidence_refs holds the storedEvidence list Submit wrote: the items as ParseSubmit validated them plus
	// material_meta, which this decoding ignores (only the number of material keys goes to the AI).
	var refs []oapi.SubmissionEvidence
	if err := json.Unmarshal(row.EvidenceRefs, &refs); err != nil {
		return PrecheckInput{}, fmt.Errorf("precheck input %s: evidence_refs: %w", submissionID, err)
	}
	items := make([]PrecheckItem, 0, len(refs))
	for _, r := range refs {
		n := 0
		if r.MaterialKeys != nil {
			n = len(*r.MaterialKeys)
		}
		items = append(items, PrecheckItem{Stance: string(r.Stance), Body: r.Body, SourceURL: r.SourceUrl, MaterialCount: n})
	}
	return PrecheckInput{
		BountyID: row.BountyID, SubmissionID: row.ID, Seq: row.Seq, Requirements: row.AcceptanceCriteria,
		Note: row.Note, Items: items,
	}, nil
}
