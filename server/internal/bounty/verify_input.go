package bounty

// verify_input.go: GET /internal/ai/verify-input/{bounty_id} (api/internal.openapi.yaml getVerifyInput, CI-D-015 (1)
// (2)). ai-service reads what the AI verifier researches here; the ai.verify_requested task carries ids only.
// Read-only: nothing here changes state, points or reputation. Every text field is user-written (or quoted from the
// web by an earlier attempt) and untrusted; it is served as data and never logged.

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

// VerifyInput is components.schemas.VerifyInput. No code is generated from the internal contract: the struct is
// written by hand and TestFR_BT_11_VerifyInputMatchesContract checks it against the YAML.
type VerifyInput struct {
	BountyID      string       `json:"bounty_id"`
	ClaimID       string       `json:"claim_id"`
	ClaimTitle    string       `json:"claim_title"`
	ClaimText     *string      `json:"claim_text"`
	Requirements  string       `json:"requirements"`
	EvidenceHash  string       `json:"evidence_hash"`
	PreviousItems []VerifyItem `json:"previous_items"`
}

// VerifyItem is one entry of VerifyInput.previous_items, in the order of the returned submission.
type VerifyItem struct {
	Stance    string  `json:"stance"`
	Body      string  `json:"body"`
	SourceURL *string `json:"source_url"`
}

// VerifyClaim is what getVerifyInput needs to know about the bounty's claim.
type VerifyClaim struct {
	Title string
	// Text is the claim's body; nil while claims have none (the claims table has no body column).
	Text *string
	// EvidenceHash is the claim's current evidence_hash (components.schemas.EvidenceHash of api/internal.openapi.yaml).
	EvidenceHash string
}

// VerifyClaims reads the claim of a bounty for getVerifyInput (module claim owns claims and evidences; cmd/api adapts
// it). It runs on tx, the read-only REPEATABLE READ transaction of the request, never on a second pool connection.
type VerifyClaims interface {
	VerifyClaim(ctx context.Context, tx pgx.Tx, claimID string) (VerifyClaim, error)
}

// errUnknownBounty: no bounty has this id (404 NOT_FOUND).
var errUnknownBounty = errors.New("unknown bounty")

// getVerifyInput answers 200 VerifyInput for a known bounty in any state (a late or repeated task still gets an
// answer), 404 NOT_FOUND for an unknown or malformed id. A database error is a 500 with the public error body;
// ai-service treats every 5xx as transient.
func (h *internalHandlers) getVerifyInput(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var in VerifyInput
	err := errUnknownBounty
	if id := c.Param("bounty_id"); ids.ValidULID(id) {
		err = h.readTx(c.Request.Context(), func(tx pgx.Tx) error {
			var err error
			in, err = LoadVerifyInput(c.Request.Context(), tx, h.claims, id)
			return err
		})
	}
	switch {
	case errors.Is(err, errUnknownBounty):
		c.AbortWithStatusJSON(http.StatusNotFound, internalError{Code: internalNotFound, Message: "unknown bounty_id"})
	case err != nil:
		httpx.WriteError(c, err)
	default:
		c.JSON(http.StatusOK, in)
	}
}

// readTx runs fn in a read-only REPEATABLE READ transaction, so the bounty, its submissions and the claim's evidence
// hash come from one moment.
func (h *internalHandlers) readTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := h.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("verify input: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// LoadVerifyInput reads the verify input of bountyID on tx: the bounty's claim and acceptance criteria, the claim's
// title and evidence hash through claims, and the items of the submission the pre-check returned last (B7; empty on
// the first attempt). Unknown id → errUnknownBounty.
func LoadVerifyInput(ctx context.Context, tx pgx.Tx, claims VerifyClaims, bountyID string) (VerifyInput, error) {
	q := bountydb.New(tx)
	b, err := q.GetVerifyInputBounty(ctx, bountyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return VerifyInput{}, errUnknownBounty
	}
	if err != nil {
		return VerifyInput{}, fmt.Errorf("verify input: bounty: %w", err)
	}
	items := []VerifyItem{}
	raw, err := q.LastReturnedSubmissionItems(ctx, b.ID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return VerifyInput{}, fmt.Errorf("verify input: submissions: %w", err)
	default:
		// evidence_refs holds the storedEvidence list Submit wrote; material keys are not for the verifier.
		var refs []oapi.SubmissionEvidence
		if err := json.Unmarshal(raw, &refs); err != nil {
			return VerifyInput{}, fmt.Errorf("verify input %s: evidence_refs: %w", b.ID, err)
		}
		for _, r := range refs {
			items = append(items, VerifyItem{Stance: string(r.Stance), Body: r.Body, SourceURL: r.SourceUrl})
		}
	}
	c, err := claims.VerifyClaim(ctx, tx, b.ClaimID)
	if err != nil {
		return VerifyInput{}, fmt.Errorf("verify input: claim: %w", err)
	}
	return VerifyInput{
		BountyID: b.ID, ClaimID: b.ClaimID, ClaimTitle: c.Title, ClaimText: c.Text, Requirements: b.AcceptanceCriteria,
		EvidenceHash: c.EvidenceHash, PreviousItems: items,
	}, nil
}
