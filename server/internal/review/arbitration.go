package review

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
	"github.com/AryaII/yourtrust/server/internal/review/reviewdb"
)

// ── The claim side of review-dissent arbitration: R2's facts and C7, C8, C9 (docs/state-machines.md §2.1, §3) ──
//
// Lock order everywhere: the panel row (FOR UPDATE) before the claim row (FOR NO KEY UPDATE), as voteReview and the
// deadline scan take them; the reverse order could deadlock with a vote (CI-A-022 (2)). Every method runs on the
// caller's transaction. Errors: ErrPanelNotFound (unknown or open panel), claim.ErrNotFound (unknown claim),
// claim.ErrVerdictConflict (the claim is not in the state the transition needs: 409 ILLEGAL_STATE_TRANSITION, nothing
// written).

// DissentFacts reads what R2 checks about panelID, with the panel and then its claim locked until tx ends, so the
// facts cannot change before the caller's arbitration row commits (a concurrent C4 waits for the claim lock).
func (a ArbitrationSide) DissentFacts(ctx context.Context, tx pgx.Tx, panelID string) (DissentFacts, error) {
	q := reviewdb.New(tx)
	p, err := lockClosedPanel(ctx, q, panelID)
	if err != nil {
		return DissentFacts{}, err
	}
	c, err := a.svc.Claims.Lock(ctx, tx, p.ClaimID)
	if err != nil {
		return DissentFacts{}, err
	}
	latest, err := latestClosed(ctx, q, p.ClaimID)
	if err != nil {
		return DissentFacts{}, err
	}
	votes, err := q.PanelVotes(ctx, panelID)
	if err != nil {
		return DissentFacts{}, fmt.Errorf("panel votes: %w", err)
	}
	members := make([]string, 0, len(votes))
	for _, v := range votes {
		members = append(members, v.ReviewerID) // ascending (PanelVotes orders by reviewer_id)
	}
	return DissentFacts{
		PanelID: panelID, ClaimID: p.ClaimID, DissenterID: p.DissentReviewerID, Decision: p.DissentDecision,
		DissentUntil: p.DissentUntil, IsLatestClosedPanel: latest == panelID,
		Provisional: c.VerdictState == claim.VerdictProvisional, ClaimCreatorID: c.CreatorID, PanelReviewerIDs: members,
	}, nil
}

// PauseObservation is C7 (R2 accepted): the provisional claim's due_at becomes NULL, so the observation scan (C4)
// skips it while the arbitration is open. version + 1, no event (the state and the verdict do not change). A claim
// that is not provisional → claim.ErrVerdictConflict. It locks only the claim: call DissentFacts first in the same
// transaction (R2 checks its facts anyway), so the panel is locked before the claim as everywhere else.
func (a ArbitrationSide) PauseObservation(ctx context.Context, tx pgx.Tx, claimID string) error {
	c, err := a.svc.Claims.Lock(ctx, tx, claimID)
	if err != nil {
		return err
	}
	if c.VerdictState != claim.VerdictProvisional {
		return refuseClaim(c.VerdictState, claim.VerdictProvisional) // C7
	}
	return a.svc.Claims.SetDue(ctx, tx, claimID, claim.VerdictProvisional, c.Version, nil, a.svc.now())
}

// ResumeObservation is C8 (R4, the arbitration dismissed): the verdict stays, due_at = now +
// review.provisional_observation_hours (read on tx, not from the pool), or the C5 hand-over of restartDue when active
// evidence arrived between the deciding panel's close and acceptedAt (the time the arbitration was accepted).
// version + 1, no event. A claim that is not provisional → claim.ErrVerdictConflict.
func (a ArbitrationSide) ResumeObservation(ctx context.Context, tx pgx.Tx, claimID string, acceptedAt, now time.Time) error {
	obs, err := observationOn(ctx, tx, a.svc)
	if err != nil {
		return err
	}
	c, err := a.svc.Claims.Lock(ctx, tx, claimID)
	if err != nil {
		return err
	}
	if c.VerdictState != claim.VerdictProvisional {
		return refuseClaim(c.VerdictState, claim.VerdictProvisional) // C8
	}
	due, err := a.restartDue(ctx, tx, reviewdb.New(tx), claimID, acceptedAt, now, obs)
	if err != nil {
		return err
	}
	return a.svc.Claims.SetDue(ctx, tx, claimID, claim.VerdictProvisional, c.Version, &due, now)
}

// restartDue is the due_at C8 and C9 write (CI-B-020 (6), docs/state-machines.md note "Observation and settlement").
// Normally now + the observation hours: a new observation. But active evidence created after the deciding panel (the
// claim's newest closed panel) closed and at or before acceptedAt arrived during the observation the arbitration
// paused, and C5 was only suppressed while the arbitration was open (CI-021): the claim must go to C5, not to a new
// 48 h. Then due_at := the creation time of the oldest such item. That item lies in the observation window
// (due_at − hours, due_at] that C4 and the reopen scan both read, so C4 never makes the claim final (FinalSkipNewEvidence)
// and the reopen scan (review-reopen-scan, every minute) applies C5 with C1's conditions; with too few eligible
// reviewers it writes nothing and tries again, as for any C5. C5 is not applied on the caller's transaction: it draws
// a panel with parameters read from the pool (AGENTS.md §8) and must not fail the arbitration's close. Evidence
// created after acceptedAt (while the arbitration was open) does not count, as before. A panel without closed_at (closed
// before migration 0014 and missed by its back-fill) keeps the plain restart.
func (a ArbitrationSide) restartDue(ctx context.Context, tx pgx.Tx, q *reviewdb.Queries, claimID string, acceptedAt, now time.Time, obs time.Duration) (time.Time, error) {
	due := now.Truncate(time.Microsecond).Add(obs)
	ps, err := q.LatestClosedPanelClosedAt(ctx, claimID)
	if err != nil {
		return due, fmt.Errorf("latest closed panel: %w", err)
	}
	if len(ps) == 0 || ps[0].ClosedAt == nil || !acceptedAt.After(*ps[0].ClosedAt) {
		return due, nil
	}
	first, err := a.svc.Claims.FirstActiveEvidenceAfter(ctx, tx, claimID, *ps[0].ClosedAt, acceptedAt)
	if err != nil {
		return due, err
	}
	if first == nil {
		return due, nil
	}
	return *first, nil
}

// FlipVerdict is C9 (R5, the arbitration upheld): verdict := the panel's dissent_decision (read here, so the caller
// cannot pass a wrong one), due_at = now + review.provisional_observation_hours (or restartDue's C5 hand-over, as in
// ResumeObservation), verdict_seq unchanged, version + 1, and claim.status_changed (provisional → provisional with the
// new verdict) for the search index. The panel must be the claim's newest closed panel and have a dissenter, and the
// claim must be provisional; otherwise claim.ErrVerdictConflict. The settlement at C4 then judges the flipped verdict;
// after the C5 hand-over the new round judges it again with the new evidence.
func (a ArbitrationSide) FlipVerdict(ctx context.Context, tx pgx.Tx, panelID string, acceptedAt, now time.Time) error {
	obs, err := observationOn(ctx, tx, a.svc)
	if err != nil {
		return err
	}
	q := reviewdb.New(tx)
	p, err := lockClosedPanel(ctx, q, panelID)
	if err != nil {
		return err
	}
	if p.DissentDecision == nil {
		return claim.ErrVerdictConflict
	}
	c, err := a.svc.Claims.Lock(ctx, tx, p.ClaimID)
	if err != nil {
		return err
	}
	latest, err := latestClosed(ctx, q, p.ClaimID)
	if err != nil {
		return err
	}
	if c.VerdictState != claim.VerdictProvisional {
		return refuseClaim(c.VerdictState, claim.VerdictProvisional) // C9
	}
	if latest != panelID {
		return claim.ErrVerdictConflict // not the newest closed panel: not a wrong claim state, not counted
	}
	now = now.Truncate(time.Microsecond)
	due, err := a.restartDue(ctx, tx, q, p.ClaimID, acceptedAt, now, obs)
	if err != nil {
		return err
	}
	verdict := *p.DissentDecision
	// CI-B-026 (1): the panel records that C9 made its dissenter's vote the verdict, so previousRound reads the round's
	// verdict from the panel. A repeated flip keeps the first time.
	if _, err := q.MarkDissentUpheld(ctx, reviewdb.MarkDissentUpheldParams{ID: panelID, UpheldAt: &now}); err != nil {
		return fmt.Errorf("mark dissent upheld: %w", err)
	}
	return a.svc.Claims.Transition(ctx, tx, claim.VerdictChange{
		ClaimID: p.ClaimID, From: claim.VerdictProvisional, To: claim.VerdictProvisional, Verdict: &verdict, DueAt: &due,
		Version: c.Version, VerdictSeq: c.VerdictSeq, Now: now,
	})
}

// Forget drops the cached claim page after the caller's transaction committed a change above.
func (a ArbitrationSide) Forget(ctx context.Context, claimID string) {
	a.svc.Pages.Forget(ctx, claimID)
}

func lockClosedPanel(ctx context.Context, q *reviewdb.Queries, panelID string) (reviewdb.LockPanelForArbitrationRow, error) {
	p, err := q.LockPanelForArbitration(ctx, panelID)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrPanelNotFound
	}
	if err != nil {
		return p, fmt.Errorf("lock panel %s: %w", panelID, err)
	}
	if p.Status != "closed" {
		return p, ErrPanelNotFound
	}
	return p, nil
}

func latestClosed(ctx context.Context, q *reviewdb.Queries, claimID string) (string, error) {
	ids, err := q.LatestClosedPanel(ctx, claimID)
	if err != nil {
		return "", fmt.Errorf("latest closed panel: %w", err)
	}
	if len(ids) == 0 {
		return "", nil
	}
	return ids[0], nil
}

// observationOn reads review.provisional_observation_hours on tx: the caller's transaction is open, so the pool may
// not be used (AGENTS.md §8).
func observationOn(ctx context.Context, tx pgx.Tx, s *Service) (time.Duration, error) {
	h, err := params.New(tx, s.Clock).Int(ctx, KeyObservation)
	if err != nil {
		return 0, fmt.Errorf("config %s: %w", KeyObservation, err)
	}
	if h < 1 || h > 24*365 {
		return 0, fmt.Errorf("config %s: %d is outside 1..%d", KeyObservation, h, 24*365)
	}
	return time.Duration(h) * time.Hour, nil
}
