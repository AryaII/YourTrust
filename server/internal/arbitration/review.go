package arbitration

// review.go: FR-RV-8, review-dissent arbitration (kind review). R2 requestReviewArbitration (A1 for kind review with
// C7, the observation paused); the outcomes R4 (dismissed: C8) and R5 (upheld: C9) that a vote (R3v) or the statement
// deadline (R3d, E64) reaches; the events review.arbitration_* on claim.events. The draw (R3), the statement (R3a),
// the votes, the recusal (A8) and the deciding expiry are the bounty functions, which branch on the kind.
// docs/state-machines.md §2.1 R1–R5, §3 C7–C9; api/openapi.yaml requestReviewArbitration; PRD 3.3 FR-RV-8, E63, E64.
// No points move for kind review, no hold, no mediation (ck_arbitrations_kind, ck_arbitrations_review_no_mediation).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/arbitration/arbitrationdb"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// Outcomes of kind review (arbitrations.outcome) and the verdicts of a claim (claims.verdict).
const (
	OutcomeUpheld    = "upheld"    // R5: the verdict becomes the dissenter's vote
	OutcomeDismissed = "dismissed" // R4: the verdict stays

	VerdictSupported = "supported"
	VerdictRefuted   = "refuted"
)

// Events of kind review (topic claim.events, aggregate the claim; events/schemas/domain-events.v1.json).
const (
	EventReviewOpened        = "review.arbitration_opened"
	EventReviewStatusChanged = "review.arbitration_status_changed"
	EventReviewClosed        = "review.arbitration_closed"

	topicClaim     = "claim.events"
	aggregateClaim = "claim"
)

type reviewOpenedPayload struct {
	ArbitrationID string `json:"arbitration_id"`
	ClaimID       string `json:"claim_id"`
	PanelID       string `json:"panel_id"`
}

// reviewStatusChangedPayload: ArbitratorIDs are the three assigned arbitrators, only when ToStatus is
// awaiting_statements (R3 through A2), as in arbitration.status_changed, so the notification consumer knows whom to
// tell; absent otherwise (docs/contract-issues.md CI-A-027 (2)).
type reviewStatusChangedPayload struct {
	ArbitrationID string   `json:"arbitration_id"`
	ClaimID       string   `json:"claim_id"`
	FromStatus    string   `json:"from_status"`
	ToStatus      string   `json:"to_status"`
	ArbitratorIDs []string `json:"arbitrator_ids,omitempty"`
}

// reviewClosedPayload: verdict is the claim's verdict after the case (R5: the dissenter's vote; R4: the one it had).
type reviewClosedPayload struct {
	ArbitrationID string `json:"arbitration_id"`
	ClaimID       string `json:"claim_id"`
	PanelID       string `json:"panel_id"`
	Outcome       string `json:"outcome"`
	ClosedBy      string `json:"closed_by"`
	Verdict       string `json:"verdict"`
}

// constraintOnePerPanel is PostgreSQL's default name of the UNIQUE on arbitrations.panel_id (migration 0001).
const constraintOnePerPanel = "arbitrations_panel_id_key"

// The answers of R2 (E63). PRD 11.1 E63: "拒绝申请，提示「已过申请期或无申请资格」；重复申请返回“已申请”".
const msgNoDissent = "已过申请期或无申请资格"

var (
	// errNotDissenter: the caller is not the lone reviewer of the claim's newest closed panel (or it has none).
	errNotDissenter = yterr.New(http.StatusForbidden, oapi.FORBIDDEN, msgNoDissent)
	// errDissentClosed: after dissent_until, or the claim is no longer provisional, or a newer panel closed since
	// (DISSENT_WINDOW_CLOSED: "or the claim/panel is no longer eligible").
	errDissentClosed = yterr.New(http.StatusConflict, oapi.DISSENTWINDOWCLOSED, msgNoDissent)
	// errPanelArbitrated: one arbitration per panel.
	errPanelArbitrated = yterr.New(http.StatusConflict, oapi.ARBITRATIONALREADYREQUESTED, "已申请过异议仲裁，不能重复申请")
	// errClaimMoved: module B refused a C7–C9 because the claim is not in the state it needs.
	errClaimMoved = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "说法状态已变化，请刷新后重试")
)

// claimErr maps the errors of Reviews: ErrClaimNotFound → 404, ErrVerdictConflict → 409; others pass, wrapped.
func claimErr(op string, err error) error {
	switch {
	case errors.Is(err, ErrClaimNotFound):
		return yterr.ErrNotFound
	case errors.Is(err, ErrVerdictConflict):
		return errClaimMoved
	}
	return fmt.Errorf("%s: %w", op, err)
}

// RequestReview is requestReviewArbitration (R2) inside tx, the idempotency transaction. In order:
//
//  1. the claim's newest closed panel (Reviews.LatestClosedPanel; unknown or malformed claim → 404); none → 403;
//  2. Reviews.DissentFacts locks that panel and then the claim, so nothing R2 checks can change before this commits
//     (a concurrent C4, C5 or vote waits);
//  3. the caller must be the panel's dissenter (R1), else 403 FORBIDDEN "已过申请期或无申请资格" (E63);
//  4. an arbitration for the panel already exists → 409 ARBITRATION_ALREADY_REQUESTED (E63 "已申请"; also after it
//     closed); the unique key on panel_id answers the same should the panel lock ever be bypassed;
//  5. now after dissent_until, the claim not provisional, or the panel no longer the newest closed one → 409
//     DISSENT_WINDOW_CLOSED (E63);
//  6. A1: the arbitrations row (kind review, accepted, claim, panel, requested_by the dissenter); the
//     arbitration_request ticket (Tickets); C7 (Reviews.PauseObservation: claims.due_at = NULL); the outbox row
//     review.arbitration_opened. No points move.
//
// The caller drops the cached claim page after the commit (Reviews.Forget).
func (s *Service) RequestReview(ctx context.Context, tx pgx.Tx, callerID, claimID string, now time.Time) (oapi.ArbitrationView, error) {
	if !ids.ValidULID(claimID) {
		return oapi.ArbitrationView{}, yterr.ErrNotFound
	}
	if s.Reviews == nil {
		return oapi.ArbitrationView{}, errors.New("arbitration: no Reviews wired")
	}
	panelID, err := s.Reviews.LatestClosedPanel(ctx, tx, claimID)
	if err != nil {
		return oapi.ArbitrationView{}, claimErr("latest closed panel", err)
	}
	if panelID == "" {
		return oapi.ArbitrationView{}, errNotDissenter
	}
	f, err := s.Reviews.DissentFacts(ctx, tx, panelID)
	if errors.Is(err, ErrPanelNotFound) {
		return oapi.ArbitrationView{}, errNotDissenter
	}
	if err != nil {
		return oapi.ArbitrationView{}, claimErr("dissent facts", err)
	}
	now = s.afterLock(now) // a request that waited for the locks past dissent_until is refused
	if f.DissenterID == nil || *f.DissenterID != callerID || f.Decision == nil || f.DissentUntil == nil {
		return oapi.ArbitrationView{}, errNotDissenter
	}
	q := arbitrationdb.New(tx)
	if _, err := q.ArbitrationIDForPanel(ctx, panelID); err == nil {
		return oapi.ArbitrationView{}, errPanelArbitrated
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration for panel: %w", err)
	}
	if now.After(*f.DissentUntil) || !f.Provisional || !f.IsLatestClosedPanel {
		return oapi.ArbitrationView{}, errDissentClosed
	}

	a, err := q.InsertReviewArbitration(ctx, arbitrationdb.InsertReviewArbitrationParams{
		ID: ids.NewULID(), ClaimID: f.ClaimID, PanelID: panelID, RequestedBy: callerID, Now: now,
	})
	if db.HasCode(err, db.CodeUniqueViolation) && db.ConstraintName(err) == constraintOnePerPanel {
		return oapi.ArbitrationView{}, errPanelArbitrated
	}
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("insert review arbitration: %w", err)
	}
	if err := s.tickets().OpenArbitrationRequest(ctx, tx, TicketRequest{ArbitrationID: a.ID, CreatorID: callerID, Now: now}); err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration %s: ticket: %w", a.ID, err)
	}
	if err := s.Reviews.PauseObservation(ctx, tx, f.ClaimID); err != nil {
		return oapi.ArbitrationView{}, claimErr("pause observation", err)
	}
	if _, err := s.Out.Write(ctx, tx, outbox.Event{
		Topic: topicClaim, EventType: EventReviewOpened, AggregateType: aggregateClaim, AggregateID: f.ClaimID,
		PartitionKey: f.ClaimID,
		Payload:      reviewOpenedPayload{ArbitrationID: a.ID, ClaimID: f.ClaimID, PanelID: panelID},
	}); err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("outbox %s: %w", EventReviewOpened, err)
	}
	return s.view(ctx, tx, a, nil, viewer{id: callerID, role: oapi.ArbitrationViewMyRoleDissenter, decision: *f.Decision})
}

// panelOf reads the PanelFacts of the kind=review case a (no lock).
func (s *Service) panelOf(ctx context.Context, tx pgx.Tx, a arbitrationdb.Arbitration) (PanelFacts, error) {
	if a.Kind != KindReview || a.PanelID == nil {
		return PanelFacts{}, fmt.Errorf("arbitration %s: kind %s has no panel", a.ID, a.Kind)
	}
	if s.Reviews == nil {
		return PanelFacts{}, errors.New("arbitration: no Reviews wired")
	}
	p, err := s.Reviews.Panel(ctx, tx, *a.PanelID)
	if err != nil {
		return PanelFacts{}, fmt.Errorf("arbitration %s: panel: %w", a.ID, err)
	}
	return p, nil
}

// conflicts is who may never sit on case a, and the claim whose domain the reputation is counted in (A2, A8, R3):
// kind bounty: the poster and the taker; kind review: the panel's reviewers (the dissenter among them) and the claim's
// creator. Every member the case ever had (recused ones included) is added by drawSeats.
func (s *Service) conflicts(ctx context.Context, tx pgx.Tx, a arbitrationdb.Arbitration) (string, []string, error) {
	if a.Kind == KindReview {
		p, err := s.panelOf(ctx, tx, a)
		if err != nil {
			return "", nil, err
		}
		ex := append([]string{p.ClaimCreatorID}, p.PanelReviewerIDs...)
		if a.RequestedBy != nil {
			ex = append(ex, *a.RequestedBy)
		}
		return p.ClaimID, ex, nil
	}
	if a.BountyID == nil {
		return "", nil, fmt.Errorf("arbitration %s: kind bounty without bounty_id", a.ID)
	}
	p, err := s.Bounties.Parties(ctx, tx, *a.BountyID)
	if err != nil {
		return "", nil, fmt.Errorf("arbitration %s: bounty parties: %w", a.ID, err)
	}
	return p.ClaimID, []string{p.PosterID, p.TakerID}, nil
}

// closeReview closes the kind=review case a (locked FOR UPDATE by the caller in tx) with outcome and closedBy, all in
// tx: the case row (closed, due_at cleared, state and version in WHERE); then the claim through Reviews: upheld → R5
// (C9, FlipVerdict: the verdict becomes the dissenter's vote), dismissed → R4 (C8, ResumeObservation); both restart
// the 48 h observation and get the time the case was accepted (CI-B-020 (6)); then review.arbitration_closed. No
// points, no compensation. Lock order: the case row, then the panel (C9), then the claim. The caller drops the cached
// claim page after the commit.
//
// It returns the closed case and the panel facts read before the close (the caller's view needs dissent_decision).
// The dismissed verdict is the claim's own, read on tx, not derived from the dissenter's vote (review finding 6).
func (s *Service) closeReview(ctx context.Context, tx pgx.Tx, a arbitrationdb.Arbitration, outcome, closedBy string, now time.Time) (arbitrationdb.Arbitration, PanelFacts, error) {
	p, err := s.panelOf(ctx, tx, a)
	if err != nil {
		return arbitrationdb.Arbitration{}, PanelFacts{}, err
	}
	na, err := arbitrationdb.New(tx).CloseArbitration(ctx, arbitrationdb.CloseArbitrationParams{
		ID: a.ID, FromStatus: a.Status, Version: a.Version, Outcome: outcome, ClosedBy: closedBy, Now: now,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return arbitrationdb.Arbitration{}, PanelFacts{}, errVersionConflict
	}
	if err != nil {
		return arbitrationdb.Arbitration{}, PanelFacts{}, fmt.Errorf("close arbitration: %w", err)
	}
	verdict := p.Verdict
	if outcome == OutcomeUpheld {
		verdict = p.Decision
		err = s.Reviews.FlipVerdict(ctx, tx, *a.PanelID, a.CreatedAt, now)
	} else {
		err = s.Reviews.ResumeObservation(ctx, tx, p.ClaimID, a.CreatedAt, now)
	}
	if err != nil {
		return arbitrationdb.Arbitration{}, PanelFacts{}, claimErr(fmt.Sprintf("arbitration %s: claim outcome %s", a.ID, outcome), err)
	}
	if verdict != VerdictSupported && verdict != VerdictRefuted { // a provisional claim always has one (C8 checked it)
		return arbitrationdb.Arbitration{}, PanelFacts{}, fmt.Errorf("arbitration %s: claim %s has no verdict", a.ID, p.ClaimID)
	}
	if _, err := s.Out.Write(ctx, tx, outbox.Event{
		Topic: topicClaim, EventType: EventReviewClosed, AggregateType: aggregateClaim, AggregateID: p.ClaimID,
		PartitionKey: p.ClaimID,
		Payload: reviewClosedPayload{
			ArbitrationID: na.ID, ClaimID: p.ClaimID, PanelID: *a.PanelID, Outcome: outcome, ClosedBy: closedBy, Verdict: verdict,
		},
	}); err != nil {
		return arbitrationdb.Arbitration{}, PanelFacts{}, fmt.Errorf("outbox %s: %w", EventReviewClosed, err)
	}
	return na, p, nil
}

// statusEvent writes the status-change event of the case na that moved from `from` without opening or closing:
// arbitration.status_changed for kind bounty (arbitratorIDs only when it reaches awaiting_statements, CI-A-023 (3)),
// review.arbitration_status_changed for kind review (claim.events; no arbitrator ids in its schema).
func (s *Service) statusEvent(ctx context.Context, tx pgx.Tx, na arbitrationdb.Arbitration, from string, arbitratorIDs []string) error {
	var ev outbox.Event
	if na.Kind == KindReview {
		if na.ClaimID == nil {
			return fmt.Errorf("arbitration %s: kind review without claim_id", na.ID)
		}
		ev = outbox.Event{
			Topic: topicClaim, EventType: EventReviewStatusChanged, AggregateType: aggregateClaim,
			AggregateID: *na.ClaimID, PartitionKey: *na.ClaimID,
			Payload: reviewStatusChangedPayload{
				ArbitrationID: na.ID, ClaimID: *na.ClaimID, FromStatus: from, ToStatus: na.Status, ArbitratorIDs: arbitratorIDs,
			},
		}
	} else {
		if na.BountyID == nil {
			return fmt.Errorf("arbitration %s: kind bounty without bounty_id", na.ID)
		}
		ev = outbox.Event{
			Topic: outbox.TopicBounty, EventType: EventStatusChanged, AggregateType: aggregateBounty,
			AggregateID: *na.BountyID, PartitionKey: *na.BountyID,
			Payload: statusChangedPayload{
				ArbitrationID: na.ID, BountyID: *na.BountyID, ArbitratorIDs: arbitratorIDs,
				FromStatus: from, ToStatus: na.Status, Round: na.Round,
			},
		}
	}
	if _, err := s.Out.Write(ctx, tx, ev); err != nil {
		return fmt.Errorf("outbox %s: %w", ev.EventType, err)
	}
	return nil
}
