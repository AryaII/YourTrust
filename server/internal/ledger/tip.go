package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/ledger/ledgerdb"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Config parameter keys of tipEvidence (db/migrations/0002_seed_config.up.sql; TipRequest.amount in the OpenAPI).
const (
	ParamTipMinPoints = "tip.min_points"
	ParamTipMaxPoints = "tip.max_points"
)

// ReasonAuthorNotTippable is details.reason of the 403 for an author who is banned or an AI account (CI-A-016 (4)).
const ReasonAuthorNotTippable = "author_not_tippable"

// Errors of tipEvidence.
var (
	errTipOwnEvidence  = yterr.New(http.StatusForbidden, oapi.FORBIDDEN, "不能打赏自己的证据")
	errTipInsufficient = yterr.New(http.StatusConflict, oapi.INSUFFICIENTBALANCE, "余额不足")
	// CI-A-016 (4): a folded evidence or an evidence of a folded claim, and an author who is banned or an AI account.
	errTipEvidenceFolded = yterr.New(http.StatusConflict, oapi.CLAIMFOLDED, "该证据已折叠")
	errTipClaimFolded    = yterr.New(http.StatusConflict, oapi.CLAIMFOLDED, "该说法已折叠")
	errTipNotTippable    = yterr.New(http.StatusForbidden, oapi.FORBIDDEN, "该证据的作者不能接受打赏").
				WithDetails(map[string]string{"reason": ReasonAuthorNotTippable})
	errNoEvidences = errors.New("ledger: tipEvidence and Reconcile need an Evidences")
)

// TipConfig is the snapshot of config_params one tip uses.
type TipConfig struct{ min, max int64 }

// TipConfig reads the amount limits. Call it BEFORE opening the transaction (params.Reader may query the pool on a
// cache miss; inside a transaction that would be a second connection, AGENTS.md §8).
func (s *Service) TipConfig(ctx context.Context) (TipConfig, error) {
	lo, err := s.Params.Int(ctx, ParamTipMinPoints)
	if err != nil {
		return TipConfig{}, err
	}
	hi, err := s.Params.Int(ctx, ParamTipMaxPoints)
	if err != nil {
		return TipConfig{}, err
	}
	return TipConfig{min: lo, max: hi}, nil
}

func errTipAmount(lo, hi int64) *yterr.Error {
	msg := fmt.Sprintf("打赏积分须为 %d 到 %d 之间的整数", lo, hi)
	return yterr.Validation(msg, yterr.FieldError{Field: "amount", Rule: "integer_range", Message: msg})
}

// Tip is FR-CL-6 inside tx (the transaction of the Idempotency-Key flow): the tipper pays amount points from
// available to the evidence author's available (P-TIP). Nothing else changes: no reputation, no state machine.
//
//   - unknown evidence → 404; the tipper's own evidence → 403 FORBIDDEN (the trigger trg_tips_not_self is the backstop);
//   - the evidence or its claim is folded → 409 CLAIM_FOLDED; its author is banned or an AI account → 403 FORBIDDEN,
//     details.reason author_not_tippable (CI-A-016 (4)). Evidences.ForTip keeps the evidence, claim and author rows
//     locked FOR SHARE until commit, so a fold or ban cannot commit between this check and the posting;
//   - amount not an integer literal or outside [tip.min_points, tip.max_points] → 400 VALIDATION_FAILED;
//   - available < amount → 409 INSUFFICIENT_BALANCE with required/available; nothing is written.
//
// The tips row and the posting share one key, tip:{TipIdem}:pay. The Idempotency-Key flow already replays a repeated
// request; if its stored response is gone (kept 7 days), the unique tips.idem_key still finds the first tip, and the
// posting replays as a no-op, so a key never pays twice. The same key with another evidence or amount → 422.
// That late retry answers 201 with the first tip_id but without Idempotent-Replayed, and available_after is the
// tipper's balance now (it may differ from the first answer if points moved since); no point moves again.
//
// Checks run in this order: amount (400), then evidence (404, own evidence 403), then the key (a tip already paid
// under it replays, or 422), then the refusals (folded 409, author 403), then balance (409). An unknown evidence with
// a bad amount is therefore 400: the amount check needs no database read. A paid tip's late retry is not refused
// when the evidence was folded or the author banned since: the same key gives the same result.
func (s *Service) Tip(ctx context.Context, tx pgx.Tx, cfg TipConfig, tipperID, idemKey, evidenceID, rawAmount string) (oapi.TipResult, error) {
	if s.Evidences == nil {
		return oapi.TipResult{}, errNoEvidences
	}
	amount, ok := parseIntLiteral(rawAmount)
	if !ok || amount < cfg.min || amount > cfg.max {
		return oapi.TipResult{}, errTipAmount(cfg.min, cfg.max)
	}
	ev, err := s.Evidences.ForTip(ctx, tx, evidenceID) // locks the evidence, its claim and its author until commit
	if errors.Is(err, ErrEvidenceNotFound) {
		return oapi.TipResult{}, yterr.ErrNotFound
	}
	if err != nil {
		return oapi.TipResult{}, err
	}
	authorID := ev.AuthorID
	if authorID == tipperID {
		return oapi.TipResult{}, errTipOwnEvidence
	}

	q := ledgerdb.New(tx)
	idem := TipIdem(tipperID, idemKey)
	tipID, err := sameTip(ctx, q, idem, evidenceID, amount)
	switch {
	case err != nil:
		return oapi.TipResult{}, err
	case tipID != "": // a late retry of a tip that was paid: it replays even if the evidence was folded since
	default:
		if err := tipRefusal(ev); err != nil {
			return oapi.TipResult{}, err
		}
		tipID, err = q.InsertTip(ctx, ledgerdb.InsertTipParams{
			ID: ids.NewULID(), EvidenceID: evidenceID, FromUser: tipperID, Amount: amount, IdemKey: idem,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows): // the same key won a race since sameTip: replay it, or 422
			if tipID, err = sameTip(ctx, q, idem, evidenceID, amount); err != nil {
				return oapi.TipResult{}, err
			}
			if tipID == "" {
				return oapi.TipResult{}, fmt.Errorf("tip %s: conflict without a row", idem)
			}
		case db.HasCode(err, db.CodeCheckViolation): // trg_tips_not_self
			return oapi.TipResult{}, errTipOwnEvidence
		case err != nil:
			return oapi.TipResult{}, fmt.Errorf("insert tip: %w", err)
		}
	}

	_, err = s.Poster.Post(ctx, tx, TipPosting(tipID, idem, tipperID, authorID, amount))
	var nf *InsufficientFundsError
	if errors.As(err, &nf) {
		return oapi.TipResult{}, errTipInsufficient.WithDetails(map[string]int64{"required": nf.Required, "available": nf.Balance})
	}
	if err != nil {
		return oapi.TipResult{}, err
	}
	after, err := q.UserAvailable(ctx, &tipperID)
	if err != nil {
		return oapi.TipResult{}, fmt.Errorf("tipper balance: %w", err)
	}
	return oapi.TipResult{TipId: tipID, Amount: int(amount), AvailableAfter: oapi.Points(after)}, nil
}

// sameTip looks up the tip of idem: none → "", the same evidence and amount → its id (a replay), anything else →
// 422 IDEMPOTENCY_KEY_REUSED.
func sameTip(ctx context.Context, q *ledgerdb.Queries, idem, evidenceID string, amount int64) (string, error) {
	prev, err := q.GetTipByIdemKey(ctx, idem)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("tip %s: %w", idem, err)
	}
	if prev.EvidenceID != evidenceID || prev.Amount != amount {
		return "", idempotency.ErrKeyReused
	}
	return prev.ID, nil
}

// tipRefusal is CI-A-016 (4): a folded evidence or claim → 409 CLAIM_FOLDED; an author who is banned or an AI
// account → 403 FORBIDDEN with details.reason author_not_tippable. nil = the tip may go ahead.
func tipRefusal(ev EvidenceFacts) error {
	switch {
	case ev.EvidenceFolded:
		return errTipEvidenceFolded
	case ev.ClaimFolded:
		return errTipClaimFolded
	case ev.AuthorBanned, ev.AuthorAI:
		return errTipNotTippable
	}
	return nil
}

// tipEvidence: POST /evidences/{evidence_id}/tips (x-idempotent). A malformed id is 404 before anything else
// (docs/conventions.md §1).
func (h *handlers) tipEvidence(c *gin.Context) {
	evidenceID := c.Param("evidence_id")
	if !ids.ValidULID(evidenceID) {
		httpx.WriteError(c, yterr.ErrNotFound)
		return
	}
	body, err := idempotency.ReadBody(c, maxBody)
	if err != nil {
		httpx.WriteError(c, badJSON())
		return
	}
	uid, key := userID(c), c.GetHeader(idempotency.HeaderKey)
	if !idempotency.ValidKey(key) { // Handle answers the same; checked first so a keyless request reads no params
		httpx.WriteError(c, idempotency.ErrKeyRequired)
		return
	}
	cfg, err := h.svc.TipConfig(c.Request.Context()) // before the transaction (AGENTS.md §8)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	h.idem.Handle(c, uid, body, func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		var req map[string]json.RawMessage
		if err := json.Unmarshal(body, &req); err != nil {
			return 0, nil, badJSON()
		}
		r, err := h.svc.Tip(ctx, tx, cfg, uid, key, evidenceID, string(req["amount"]))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, r, nil
	})
}
