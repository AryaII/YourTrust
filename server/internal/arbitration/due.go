package arbitration

// due.go: FR-AR-4 and FR-RV-8, the 48 h scans of a case (docs/state-machines.md §2, §2.1; PRD FR-AR-4, E7, E8, E64):
//
//   - awaiting_statements past its deadline → A3d: a party without a statement loses by default and the case closes at
//     once, no mediation (only the poster missing → outcome taker, B14 with the compensation shared by the three
//     arbitrators, CI-019; the taker missing, or both → outcome poster, B15; CI-018). Kind review → R3d (E64): the
//     dissenter loses, outcome dismissed → R4 (the verdict stays, the observation restarts);
//   - mediating past the round's deadline → A4: the silent party is deemed to accept, the case closes at the round's
//     ratio (B16, E8);
//   - deciding past its deadline → the arbitrators who have not voted are replaced (their seats recused, new ones drawn
//     as in A2) and the deadline restarts; an alert is logged; the scan never decides (A7, CI-007).
//
// Each case is handled in its own transaction through the same functions the human actions use (§0 rule 3); the row is
// taken FOR UPDATE SKIP LOCKED with its state and deadline in WHERE, so two scanners, or a scanner and a party, never
// act on one case twice.

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/arbitration/arbitrationdb"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// RetiredReason is arbitration_members.recuse_reason of a seat retired by the deciding expiry (internal; the API
// shows only the status).
const RetiredReason = "裁决期限内未投票，系统改派"

// DueConfig is everything the scans read from config_params, before any transaction opens (AGENTS.md §8). A part that
// could not be read fails only the cases that need it: Pay a default won by the taker, Med and Arb a deciding expiry.
type DueConfig struct {
	Arb    Config
	arbErr error
	Pay    CompensationConfig
	Med    MediationConfig
}

// LoadDue reads the configuration of the scans; read errors are carried into the parts (see DueConfig).
func (s *Service) LoadDue(ctx context.Context) DueConfig {
	var dc DueConfig
	dc.Arb, dc.arbErr = s.LoadConfig(ctx)
	var err error
	if dc.Pay, err = s.LoadCompensation(ctx); err != nil {
		dc.Pay = CompensationConfig{err: err}
	}
	if dc.Med, err = s.LoadMediation(ctx); err != nil {
		dc.Med = MediationConfigError(err)
	}
	return dc
}

// What HandleDue did with one case.
const (
	DueClosed        = "closed"              // A3d or A4
	DueReplaced      = "replaced"            // deciding: the non-voters (and missing seats) were filled, the deadline restarted
	DueRestarted     = "restarted"           // deciding: no seat to fill (cannot happen with 2-of-3), the deadline restarted
	DueFewReplace    = "too_few_arbitrators" // deciding: not enough eligible arbitrators; nothing written, alerted
	DueBusyOrMoved   = "busy_or_moved"       // another transaction holds the case, or it is no longer due
	dueNoStatusMatch = "no_status"
)

// DueResult is the outcome of one HandleDue.
type DueResult struct {
	Did      string
	Outcome  string   // DueClosed: the case's outcome
	Replaced []string // DueReplaced: the new arbitrators, ascending id
	ClaimID  string   // kind review closed (R3d): the claim whose cached page the caller drops after the commit
}

// HandleDue applies the scan rule of the case id at now, in its own transaction (see the file comment).
func (s *Service) HandleDue(ctx context.Context, pool db.Beginner, id string, dc DueConfig, now time.Time) (DueResult, error) {
	var res DueResult
	err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
		res = DueResult{}
		q := arbitrationdb.New(tx)
		rows, err := q.LockDue(ctx, arbitrationdb.LockDueParams{ID: id, Now: now})
		if err != nil {
			return fmt.Errorf("lock arbitration: %w", err)
		}
		if len(rows) == 0 {
			res.Did = DueBusyOrMoved
			return nil
		}
		a := rows[0]
		if a.Kind == KindBounty && a.BountyID == nil {
			return fmt.Errorf("arbitration %s: kind bounty without bounty_id", a.ID)
		}
		members, err := q.ListArbitrationMembers(ctx, a.ID)
		if err != nil {
			return fmt.Errorf("arbitration members: %w", err)
		}
		switch {
		case a.Kind == KindReview && a.Status == StatusAwaitingStatements:
			res, err = s.reviewByDefault(ctx, tx, a, now)
		case a.Kind == KindReview && a.Status == StatusDeciding:
			res, err = s.replaceNonVoters(ctx, tx, a, members, dc, now)
		case a.Kind == KindReview: // mediating never happens for kind review (ck_arbitrations_review_no_mediation)
			res.Did = dueNoStatusMatch
		case a.Status == StatusAwaitingStatements:
			res, err = s.closeByDefault(ctx, tx, a, members, dc, now)
		case a.Status == StatusMediating:
			res, err = s.deemAccepted(ctx, tx, a, now)
		case a.Status == StatusDeciding:
			res, err = s.replaceNonVoters(ctx, tx, a, members, dc, now)
		default:
			res.Did = dueNoStatusMatch
		}
		return err
	})
	if err != nil {
		return DueResult{}, err
	}
	return res, nil
}

// closeByDefault is A3d on the locked case a: the applicant (taker) defaulted when it has no statement, the respondent
// (poster) likewise. Only the poster defaulted → outcome taker; otherwise (the taker alone, or both) → outcome poster
// (CI-018). Both flags are stored, then closeBounty closes with closed_by default.
func (s *Service) closeByDefault(ctx context.Context, tx pgx.Tx, a arbitrationdb.Arbitration, members []arbitrationdb.ArbitrationMember,
	dc DueConfig, now time.Time) (DueResult, error) {
	q := arbitrationdb.New(tx)
	p, err := s.Bounties.Parties(ctx, tx, *a.BountyID)
	if err != nil {
		return DueResult{}, fmt.Errorf("arbitration %s: bounty parties: %w", a.ID, err)
	}
	stmts, err := q.ListArbitrationStatements(ctx, a.ID)
	if err != nil {
		return DueResult{}, fmt.Errorf("arbitration statements: %w", err)
	}
	posterStated, takerStated := false, false
	for _, st := range stmts {
		posterStated = posterStated || st.UserID == p.PosterID
		takerStated = takerStated || st.UserID == p.TakerID
	}
	if posterStated && takerStated { // A3 moves a case on with the second statement: cannot happen
		return DueResult{}, fmt.Errorf("arbitration %s: both parties stated but the case still awaits statements", a.ID)
	}
	outcome := OutcomePoster
	if takerStated { // only the poster defaulted
		outcome = OutcomeTaker
	}
	if err := q.MarkDefaulted(ctx, arbitrationdb.MarkDefaultedParams{ID: a.ID, Applicant: !takerStated, Respondent: !posterStated}); err != nil {
		return DueResult{}, fmt.Errorf("arbitration %s: mark defaulted: %w", a.ID, err)
	}
	if _, err := s.closeBounty(ctx, tx, a, members, caseClose{Outcome: outcome, ClosedBy: ClosedByDefault, Pay: dc.Pay}, now); err != nil {
		return DueResult{}, err
	}
	return DueResult{Did: DueClosed, Outcome: outcome}, nil
}

// reviewByDefault is R3d (E64) on the locked kind=review case a: the dissenter has not stated by the deadline, is
// deemed to lose (applicant_defaulted), and the case closes at once as dismissed (closed_by default) → R4: the verdict
// stays and the 48 h observation restarts (C8). No points. The caller drops the cached claim page after the commit
// (DueResult.ClaimID).
func (s *Service) reviewByDefault(ctx context.Context, tx pgx.Tx, a arbitrationdb.Arbitration, now time.Time) (DueResult, error) {
	q := arbitrationdb.New(tx)
	stmts, err := q.ListArbitrationStatements(ctx, a.ID)
	if err != nil {
		return DueResult{}, fmt.Errorf("arbitration statements: %w", err)
	}
	if len(stmts) > 0 { // R3a moves the case on with the statement: cannot happen
		return DueResult{}, fmt.Errorf("arbitration %s: the dissenter stated but the case still awaits statements", a.ID)
	}
	if err := q.MarkDefaulted(ctx, arbitrationdb.MarkDefaultedParams{ID: a.ID, Applicant: true, Respondent: false}); err != nil {
		return DueResult{}, fmt.Errorf("arbitration %s: mark defaulted: %w", a.ID, err)
	}
	if _, _, err := s.closeReview(ctx, tx, a, OutcomeDismissed, ClosedByDefault, now); err != nil {
		return DueResult{}, err
	}
	return DueResult{Did: DueClosed, Outcome: OutcomeDismissed, ClaimID: *a.ClaimID}, nil
}

// deemAccepted is A4 by the deadline on the locked mediating case a: the round's ratio is accepted for the silent
// party (E8) and the case closes as an acceptance does (B16).
func (s *Service) deemAccepted(ctx context.Context, tx pgx.Tx, a arbitrationdb.Arbitration, now time.Time) (DueResult, error) {
	round, err := arbitrationdb.New(tx).GetRound(ctx, arbitrationdb.GetRoundParams{ArbitrationID: a.ID, N: a.Round})
	if err != nil {
		return DueResult{}, fmt.Errorf("arbitration %s: round %d: %w", a.ID, a.Round, err)
	}
	if _, err := s.closeBounty(ctx, tx, a, nil, caseClose{Outcome: OutcomeMediated, ClosedBy: ClosedByMediation, Ratio: round.Ratio}, now); err != nil {
		return DueResult{}, err
	}
	return DueResult{Did: DueClosed, Outcome: OutcomeMediated}, nil
}

// replaceNonVoters is the deciding expiry on the locked case a (A7, CI-007): every active seat without a vote is
// retired (recused, RetiredReason) and new arbitrators are drawn as in A2 for those seats and for any seat the case is
// short of three (the parties and every member the case ever had are excluded); due_at restarts at now + the deciding time (version in WHERE). All or nothing: with
// fewer eligible arbitrators than seats to fill nothing is written and the result says so (the caller alerts and the
// next run tries again). Votes already cast stay. No event: the replacement is no state change, and
// arbitration.status_changed carries arbitrator_ids only for awaiting_statements (CI-A-025 (4)).
func (s *Service) replaceNonVoters(ctx context.Context, tx pgx.Tx, a arbitrationdb.Arbitration, members []arbitrationdb.ArbitrationMember,
	dc DueConfig, now time.Time) (DueResult, error) {
	if dc.arbErr != nil {
		return DueResult{}, fmt.Errorf("arbitration %s: arbitration config: %w", a.ID, dc.arbErr)
	}
	if dc.Med.err != nil {
		return DueResult{}, fmt.Errorf("arbitration %s: mediation config: %w", a.ID, dc.Med.err)
	}
	var idle []arbitrationdb.ArbitrationMember
	active := 0
	for _, m := range members {
		if m.Status == MemberActive {
			active++
			if m.Vote == nil {
				idle = append(idle, m)
			}
		}
	}
	// Seats to fill: every silent seat, plus any seat lost before (an A8 recusal not yet replaced), so the case is
	// never left deciding with fewer than three active arbitrators (review finding 2).
	fill := len(idle) + max(PanelSize-active, 0)
	q := arbitrationdb.New(tx)
	var picked []string
	if fill > 0 {
		var err error
		picked, _, err = s.drawSeats(ctx, tx, a, members, fill, dc.Arb)
		if err != nil {
			return DueResult{}, err
		}
		if picked == nil {
			return DueResult{Did: DueFewReplace}, nil
		}
		for _, m := range idle {
			n, err := q.RetireSeat(ctx, arbitrationdb.RetireSeatParams{ID: m.ID, Reason: RetiredReason, Now: now})
			if err != nil {
				return DueResult{}, fmt.Errorf("arbitration %s: retire seat: %w", a.ID, err)
			}
			if n != 1 { // cannot happen while the case row is locked
				return DueResult{}, fmt.Errorf("arbitration %s: retire seat %s: %d rows", a.ID, m.ID, n)
			}
		}
		for _, u := range picked {
			if err := q.InsertMember(ctx, arbitrationdb.InsertMemberParams{ID: ids.NewULID(), ArbitrationID: a.ID, ArbitratorID: u, Now: now}); err != nil {
				return DueResult{}, fmt.Errorf("arbitration %s: insert member: %w", a.ID, err)
			}
		}
	}
	if _, err := q.MoveArbitration(ctx, arbitrationdb.MoveArbitrationParams{
		ID: a.ID, FromStatus: StatusDeciding, Version: a.Version, Now: now,
		ToStatus: StatusDeciding, Round: a.Round, DueAt: now.Add(dc.Med.DecidingTime),
	}); err != nil {
		return DueResult{}, fmt.Errorf("arbitration %s: restart deciding: %w", a.ID, err)
	}
	if fill == 0 { // three active seats that all voted cannot be deciding (2 of 3 closes); restarted, nothing replaced
		return DueResult{Did: DueRestarted}, nil
	}
	return DueResult{Did: DueReplaced, Replaced: picked}, nil
}

// DueScanResult counts one run of ScanDue.
type DueScanResult struct {
	Checked, Closed, Replaced, FewArbitrators int
}

// ScanDue is the worker's 48 h scan: HandleDue on every case (both kinds) whose deadline has passed, oldest deadline
// first, page by page (limit per page). The configuration is read once per run, before any transaction. One failing
// case is logged and the others go on. A kind=review case closed by R3d has its claim page dropped after the commit. A deciding expiry is alerted (WARN, alert=arbitration_deciding_expired) whether
// or not replacements were found. Running it twice, or on two workers at once, handles each case once.
func (s *Service) ScanDue(ctx context.Context, pool db.Beginner, limit int32) (DueScanResult, error) {
	dc := s.LoadDue(ctx)
	now := s.now()
	var out DueScanResult
	cur := arbitrationdb.ListDueParams{Now: now, AfterDue: scanStart, AfterID: "", Lim: limit}
	for {
		var rows []arbitrationdb.ListDueRow
		err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
			var err error
			rows, err = arbitrationdb.New(tx).ListDue(ctx, cur)
			return err
		})
		if err != nil {
			return out, fmt.Errorf("list due arbitrations: %w", err)
		}
		for _, r := range rows {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			res, err := s.HandleDue(ctx, pool, r.ID, dc, now)
			out.Checked++
			switch {
			case err != nil:
				s.log().WarnContext(ctx, "arbitration due scan: case failed", "arbitration_id", r.ID, "err", err.Error())
			case res.Did == DueClosed:
				out.Closed++
				if res.ClaimID != "" && s.Reviews != nil { // R3d committed: the claim's observation restarted (C8)
					s.Reviews.Forget(ctx, res.ClaimID)
				}
			case res.Did == DueReplaced:
				out.Replaced++
				s.log().WarnContext(ctx, "arbitration: deciding period expired; non-voting arbitrators replaced",
					"alert", "arbitration_deciding_expired", "arbitration_id", r.ID, "replaced", len(res.Replaced))
			case res.Did == DueFewReplace:
				out.FewArbitrators++
				s.log().WarnContext(ctx, "arbitration: deciding period expired; too few eligible arbitrators to replace the non-voters",
					"alert", "arbitration_deciding_expired", "arbitration_id", r.ID)
			}
		}
		if len(rows) < int(limit) {
			return out, nil
		}
		last := rows[len(rows)-1]
		cur.AfterDue, cur.AfterID = last.DueAt, last.ID
	}
}
