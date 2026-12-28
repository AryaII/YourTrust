package arbitration

// service.go: FR-AR-1. requestArbitration (B13 with A1 in one transaction) and getArbitration (the parties' and the
// arbitrators' view). docs/state-machines.md §1 B13, §2 A1; api/openapi.yaml requestArbitration, getArbitration,
// ArbitrationView; events arbitration.opened.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/arbitration/arbitrationdb"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// Kinds, states and member states (arbitrations.kind, arbitrations.status, arbitration_members.status).
const (
	KindBounty = "bounty"
	KindReview = "review"

	StatusAccepted           = "accepted"
	StatusAwaitingStatements = "awaiting_statements"
	StatusMediating          = "mediating"
	StatusDeciding           = "deciding"
	StatusClosed             = "closed"

	MemberActive  = "active"
	MemberRecused = "recused"
)

// EventOpened is the domain event of A1 for kind=bounty (topic bounty.events, aggregate the bounty).
const EventOpened = "arbitration.opened"

// aggregateBounty is the aggregate of every kind=bounty arbitration event (x-aggregate: bounty).
const aggregateBounty = "bounty"

// errAlreadyRequested is E6: one arbitration per bounty (PRD 11.1 E6 "每个悬赏只能申请一次").
var errAlreadyRequested = yterr.New(http.StatusConflict, oapi.ARBITRATIONALREADYREQUESTED, "每个悬赏只能申请一次仲裁")

// constraintOnePerBounty is PostgreSQL's default name of the UNIQUE on arbitrations.bounty_id (migration 0001). Only
// that violation is E6; any other unique violation is a real error (500). TestFR_AR_1_E6_UniqueKeyIsE6_Integration
// checks the name against the database.
const constraintOnePerBounty = "arbitrations_bounty_id_key"

// openedPayload is the arbitration.opened payload (additionalProperties: false).
type openedPayload struct {
	ArbitrationID    string `json:"arbitration_id"`
	BountyID         string `json:"bounty_id"`
	CompensationHold int64  `json:"compensation_hold"`
}

// Service holds the dependencies of the arbitration use cases.
type Service struct {
	Bounties    Bounties
	Reviews     Reviews // kind review: the claim side (module B), adapted in cmd/
	Users       Users
	Claims      Claims // claim titles for listMyArbitrations (module B's claims, adapted in cmd/)
	Tickets     Tickets
	Arbitrators Arbitrators // A2 eligibility (module B's tables, adapted in cmd/)
	Params      intParams   // config_params, read before a transaction opens
	Out         outbox.Writer
	Clock       clock.Clock
	Log         *slog.Logger   // nil = discard
	Rand        func() float64 // the A2 draw; nil = math/rand/v2 (tests pass a fixed source)
}

// intParams reads config_params values (params.Reader): integers, and JSON for the mediation ratios.
type intParams interface {
	Int(ctx context.Context, key string) (int64, error)
	JSON(ctx context.Context, key string, v any) error
}

func (s *Service) log() *slog.Logger {
	if s.Log == nil {
		return slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return s.Log
}

// Request is requestArbitration (FR-AR-1) inside tx, the idempotency transaction: B13 and A1 commit together or not at
// all. In order:
//
//  1. B13 through Bounties.RequestArbitration: lock the bounty row (404 when unknown), the caller is the taker of a
//     mode=human bounty (403 FORBIDDEN), rejected → arbitrating (409), bounty_events and bounty.status_changed. No
//     points move and the poster's balance is never read: the reward and the hold stay frozen (CI-022);
//  2. on 409 ILLEGAL_STATE_TRANSITION, E6: the bounty row is now locked by this transaction, so an arbitration that
//     an earlier request created has committed and is visible (READ COMMITTED); if there is one the answer is 409
//     ARBITRATION_ALREADY_REQUESTED, else the 409 stays;
//  3. A1: insert the arbitrations row (kind bounty, accepted, requested_by = taker, compensation_hold = the bounty's
//     hold). The unique key on bounty_id answers E6 too, should the row lock ever be bypassed;
//  4. the arbitration_request ticket through Tickets (module B, CI-A-022) and the arbitration.opened outbox row.
//
// A2 (drawing the three arbitrators) is FR-AR-2: until it exists the case stays accepted.
func (s *Service) Request(ctx context.Context, tx pgx.Tx, callerID, bountyID string, now time.Time) (oapi.ArbitrationView, error) {
	p, err := s.Bounties.RequestArbitration(ctx, tx, callerID, bountyID, now)
	if errors.Is(err, yterr.ErrIllegalState) {
		existing, ferr := ForBounty(ctx, tx, bountyID)
		if ferr != nil {
			return oapi.ArbitrationView{}, ferr
		}
		if existing != "" {
			return oapi.ArbitrationView{}, errAlreadyRequested
		}
		return oapi.ArbitrationView{}, err
	}
	if err != nil {
		return oapi.ArbitrationView{}, err
	}

	a, err := arbitrationdb.New(tx).InsertBountyArbitration(ctx, arbitrationdb.InsertBountyArbitrationParams{
		ID: ids.NewULID(), BountyID: p.BountyID, RequestedBy: p.TakerID, CompensationHold: p.CompensationHold, Now: now,
	})
	if db.HasCode(err, db.CodeUniqueViolation) && db.ConstraintName(err) == constraintOnePerBounty {
		return oapi.ArbitrationView{}, errAlreadyRequested
	}
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("insert arbitration: %w", err)
	}

	if err := s.tickets().OpenArbitrationRequest(ctx, tx, TicketRequest{ArbitrationID: a.ID, CreatorID: p.TakerID, Now: now}); err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration %s: ticket: %w", a.ID, err)
	}
	if _, err := s.Out.Write(ctx, tx, outbox.Event{
		Topic: outbox.TopicBounty, EventType: EventOpened, AggregateType: aggregateBounty, AggregateID: p.BountyID,
		PartitionKey: p.BountyID,
		Payload:      openedPayload{ArbitrationID: a.ID, BountyID: p.BountyID, CompensationHold: a.CompensationHold},
	}); err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("outbox %s: %w", EventOpened, err)
	}
	return s.view(ctx, tx, a, nil, viewer{id: callerID, role: oapi.ArbitrationViewMyRoleTaker, posterID: p.PosterID})
}

func (s *Service) tickets() Tickets {
	if s.Tickets == nil {
		return NoTickets{}
	}
	return s.Tickets
}

// Get is getArbitration: the arbitration id as callerID sees it. Only the parties (kind bounty: the poster and the
// taker; kind review: the dissenter) and the active arbitrators of the case may read it: anyone else gets 403
// FORBIDDEN, an unknown or malformed id 404. An arbitrator who recused is no longer one of the case (A8: permanent)
// and is refused like anyone else. tx should be a read-only REPEATABLE READ transaction (one snapshot); every read
// runs on it, Bounties and Users included (AGENTS.md §8).
func (s *Service) Get(ctx context.Context, tx pgx.Tx, callerID, id string) (oapi.ArbitrationView, error) {
	if !ids.ValidULID(id) {
		return oapi.ArbitrationView{}, yterr.ErrNotFound
	}
	q := arbitrationdb.New(tx)
	a, err := q.GetArbitration(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return oapi.ArbitrationView{}, yterr.ErrNotFound
	}
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("get arbitration: %w", err)
	}
	members, err := q.ListArbitrationMembers(ctx, a.ID)
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration members: %w", err)
	}

	v := viewer{id: callerID}
	switch a.Kind {
	case KindBounty:
		if a.BountyID == nil {
			return oapi.ArbitrationView{}, fmt.Errorf("arbitration %s: kind bounty without bounty_id", a.ID)
		}
		p, err := s.Bounties.Parties(ctx, tx, *a.BountyID)
		if err != nil {
			return oapi.ArbitrationView{}, fmt.Errorf("arbitration %s: bounty parties: %w", a.ID, err)
		}
		v.posterID = p.PosterID
		switch callerID {
		case p.PosterID:
			v.role = oapi.ArbitrationViewMyRolePoster
		case p.TakerID:
			v.role = oapi.ArbitrationViewMyRoleTaker
		}
	case KindReview:
		p, err := s.panelOf(ctx, tx, a)
		if err != nil {
			return oapi.ArbitrationView{}, err
		}
		v.decision = p.Decision
		if a.RequestedBy != nil && *a.RequestedBy == callerID {
			v.role = oapi.ArbitrationViewMyRoleDissenter
		}
	}
	if v.role == "" {
		for _, m := range members {
			if m.ArbitratorID == callerID && m.Status == MemberActive {
				v.role = oapi.ArbitrationViewMyRoleArbitrator
			}
		}
	}
	if v.role == "" {
		return oapi.ArbitrationView{}, yterr.ErrForbidden
	}
	return s.view(ctx, tx, a, members, v)
}

// viewer is who reads an arbitration and as what.
type viewer struct {
	id       string
	role     oapi.ArbitrationViewMyRole
	posterID string // kind bounty: the respondent; "" for kind review
	decision string // kind review: the dissenter's vote (dissent_decision); "" for kind bounty
}

// view builds the ArbitrationView of a for v. members nil means "not read yet" (Request: a new case has none).
//
//   - members: nickname, active or recused, and whether the member has voted. vote and reason are null for every
//     reader, the voter included, until the case is closed; once it is, each member who voted shows the vote and the
//     signed reason (A7; CI-A-023 (2)). Only the readers of the case get here (Get, Vote, Request);
//   - rounds: my_response and other_response from the reader's side (poster or taker); an arbitrator or a dissenter
//     sees neither, as no party's answer is theirs;
//   - statements: the applicant's (requested_by) and the respondent's (the poster; kind review has none). A reader
//     always sees their own statement; the other party's and, for arbitrators, both, only once the case has left
//     accepted and awaiting_statements, so nobody writes their statement after reading the other side's;
//   - allowed_actions: what would succeed if the reader called now (CI-A-012 (2)): vote for an active arbitrator who
//     has not voted, while the case is deciding; mediation_accept for a party that has not answered the
//     current round of a mediating case, and mediation_reject as well while the round's deadline has not passed
//     (Mediate); statement for a party (kind bounty: poster or taker; kind review: the dissenter) that has not stated,
//     while the case awaits statements and its deadline has not passed (State); recuse for an active arbitrator who
//     has not voted, while the case is awaiting_statements, mediating or deciding (Recuse; whether a replacement is
//     eligible is known only when it is drawn, CI-A-026 (3));
//   - dissent_decision: kind review, the dissenter's own vote (the verdict asked for); null for kind bounty.
func (s *Service) view(ctx context.Context, tx pgx.Tx, a arbitrationdb.Arbitration, members []arbitrationdb.ArbitrationMember, v viewer) (oapi.ArbitrationView, error) {
	q := arbitrationdb.New(tx)
	out := oapi.ArbitrationView{
		Id: a.ID, Kind: oapi.ArbitrationViewKind(a.Kind), BountyId: a.BountyID, ClaimId: a.ClaimID,
		Status: oapi.ArbitrationViewStatus(a.Status), Round: int(a.Round), MyRole: v.role, DueAt: utcPtr(a.DueAt),
		Rounds: []oapi.ArbRound{}, Members: []oapi.ArbMember{},
		ApplicantDefaulted: a.ApplicantDefaulted, RespondentDefaulted: a.RespondentDefaulted,
		CompensationHold: oapi.Points(a.CompensationHold), Compensation: oapi.Points(a.Compensation),
		AllowedActions: []oapi.ArbitrationViewAllowedActions{},
	}
	if a.Kind == KindReview && v.decision != "" {
		d := oapi.ArbitrationViewDissentDecision(v.decision)
		out.DissentDecision = &d
	}
	if a.Outcome != nil {
		o := oapi.ArbitrationViewOutcome(*a.Outcome)
		out.Outcome = &o
	}
	if a.ClosedBy != nil {
		c := oapi.ArbitrationViewClosedBy(*a.ClosedBy)
		out.ClosedBy = &c
	}

	if len(members) > 0 {
		uids := make([]string, len(members))
		for i, m := range members {
			uids[i] = m.ArbitratorID
		}
		nicks, err := s.Users.Nicknames(ctx, tx, uids)
		if err != nil {
			return oapi.ArbitrationView{}, fmt.Errorf("arbitration %s: nicknames: %w", a.ID, err)
		}
		for _, m := range members {
			nick, ok := nicks[m.ArbitratorID]
			if !ok {
				return oapi.ArbitrationView{}, fmt.Errorf("arbitration %s: arbitrator %s not in directory", a.ID, m.ArbitratorID)
			}
			am := oapi.ArbMember{Nickname: nick, Status: oapi.ArbMemberStatus(m.Status), Voted: m.Vote != nil}
			if a.Status == StatusClosed && m.Vote != nil { // published once the case is closed (A7, CI-A-023 (2))
				vote := oapi.ArbMemberVote(*m.Vote)
				am.Vote = &vote
				if m.Reason != nil {
					r := *m.Reason
					am.Reason = &r
				}
			}
			out.Members = append(out.Members, am)
			if v.role == oapi.ArbitrationViewMyRoleArbitrator && m.ArbitratorID == v.id && m.Status == MemberActive &&
				m.Vote == nil {
				if a.Status == StatusDeciding {
					out.AllowedActions = append(out.AllowedActions, oapi.ArbitrationViewAllowedActionsVote)
				}
				if recusable(a.Status) {
					out.AllowedActions = append(out.AllowedActions, oapi.ArbitrationViewAllowedActionsRecuse)
				}
			}
		}
	}

	if a.Status != StatusAccepted { // A3 creates the first round; a new case has none and no statement
		rounds, err := q.ListArbitrationRounds(ctx, a.ID)
		if err != nil {
			return oapi.ArbitrationView{}, fmt.Errorf("arbitration rounds: %w", err)
		}
		for _, r := range rounds {
			out.Rounds = append(out.Rounds, roundView(r, v.role))
			if a.Status == StatusMediating && r.N == a.Round {
				out.AllowedActions = append(out.AllowedActions, mediationActions(r, v.role, s.now())...)
			}
		}
		stmts, err := q.ListArbitrationStatements(ctx, a.ID)
		if err != nil {
			return oapi.ArbitrationView{}, fmt.Errorf("arbitration statements: %w", err)
		}
		open := a.Status != StatusAwaitingStatements
		hasOwn := false
		for _, st := range stmts {
			hasOwn = hasOwn || st.UserID == v.id
			if st.UserID != v.id && !open {
				continue
			}
			body := st.Body
			switch {
			case a.RequestedBy != nil && st.UserID == *a.RequestedBy:
				out.ApplicantStatement = &body
			case v.posterID != "" && st.UserID == v.posterID:
				out.RespondentStatement = &body
			}
		}
		if statementAction(a, v.role, hasOwn, s.now()) {
			out.AllowedActions = append(out.AllowedActions, oapi.ArbitrationViewAllowedActionsStatement)
		}
	}
	return out, nil
}

// mediationActions is what a party may answer to the current round r of a mediating case at now (Mediate): accept
// while it has not answered; reject as well while the deadline has not passed. Nothing for anyone else.
func mediationActions(r arbitrationdb.ArbitrationRound, role oapi.ArbitrationViewMyRole, now time.Time) []oapi.ArbitrationViewAllowedActions {
	var mine *string
	switch role {
	case oapi.ArbitrationViewMyRolePoster:
		mine = r.PosterResp
	case oapi.ArbitrationViewMyRoleTaker:
		mine = r.TakerResp
	default:
		return nil
	}
	if mine != nil {
		return nil
	}
	out := []oapi.ArbitrationViewAllowedActions{oapi.ArbitrationViewAllowedActionsMediationAccept}
	if now.Before(r.Deadline) {
		out = append(out, oapi.ArbitrationViewAllowedActionsMediationReject)
	}
	return out
}

// roundView is one mediation round as role sees it.
func roundView(r arbitrationdb.ArbitrationRound, role oapi.ArbitrationViewMyRole) oapi.ArbRound {
	out := oapi.ArbRound{N: int(r.N), Ratio: oapi.ArbRoundRatio(r.Ratio), Deadline: r.Deadline.UTC()}
	var mine, other *string
	switch role {
	case oapi.ArbitrationViewMyRolePoster:
		mine, other = r.PosterResp, r.TakerResp
	case oapi.ArbitrationViewMyRoleTaker:
		mine, other = r.TakerResp, r.PosterResp
	}
	if mine != nil {
		m := oapi.ArbRoundMyResponse(*mine)
		out.MyResponse = &m
	}
	if other != nil {
		o := oapi.ArbRoundOtherResponse(*other)
		out.OtherResponse = &o
	}
	return out
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}
