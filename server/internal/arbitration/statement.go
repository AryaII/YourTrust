package arbitration

// statement.go: FR-AR-4, A3. submitStatement: each party of a kind=bounty case writes one statement while the case is
// awaiting_statements; the second one opens mediation round 1 (ratio 70 from config_params). A party that has not
// written one by the deadline loses by default (A3d, the scan in due.go). docs/state-machines.md §2 A3, A3d;
// api/openapi.yaml submitStatement, StatementRequest; events arbitration.status_changed.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/arbitration/arbitrationdb"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Lengths of StatementRequest.text (the CHECK on arbitration_statements.body says the same).
const (
	minStatement = 10
	maxStatement = 2000
)

var (
	errNotAwaiting = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "案件当前不在陈述阶段，不能提交陈述")
	errStated      = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "你已经提交过陈述，陈述不能修改")
	// errStatementOver: a statement at or after the deadline. The scan closes the case against the side that has none
	// (A3d, E7); a late statement must not change who defaulted (as CI-A-022 (3); docs/contract-issues.md CI-A-025 (3)).
	errStatementOver = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "陈述期限已过，未提交陈述的一方视为败诉")
)

// ParseStatement validates the body of submitStatement: a JSON object whose text is 10–2000 characters after trimming,
// CRLF turned into LF, with no control characters except line break and tab. Anything else is 400 VALIDATION_FAILED.
func ParseStatement(body []byte) (string, error) {
	obj, ok := jsonx.Object(body)
	if !ok {
		return "", yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	msg := fmt.Sprintf("陈述须为 %d 到 %d 个字", minStatement, maxStatement)
	s, ok := jsonx.String(obj["text"])
	if !ok {
		return "", yterr.Validation(msg, yterr.FieldError{Field: "text", Rule: "length", Message: msg})
	}
	s = strings.ReplaceAll(strings.TrimSpace(s), "\r\n", "\n")
	if n := utf8.RuneCountInString(s); n < minStatement || n > maxStatement {
		return "", yterr.Validation(msg, yterr.FieldError{Field: "text", Rule: "length", Message: msg})
	}
	if strings.ContainsFunc(s, func(c rune) bool { return unicode.IsControl(c) && c != '\n' && c != '\t' }) {
		const cm = "陈述不能包含控制字符"
		return "", yterr.Validation(cm, yterr.FieldError{Field: "text", Rule: "charset", Message: cm})
	}
	return s, nil
}

// constraintOneStatement is the unique key of one statement per party and case (migration 0001).
const constraintOneStatement = "uq_arbitration_statements"

// State is submitStatement (FR-AR-4) inside tx, the idempotency transaction. In order:
//
//  1. lock the case row FOR UPDATE (unknown or malformed id → 404), so the statements of one case are serialised and
//     A3 happens once;
//  2. the caller must be a party: the poster or the taker of a kind=bounty case, else 403 FORBIDDEN (the arbitrators
//     included); a kind=review case goes to stateReview (R3a, FR-RV-8: only the dissenter);
//  3. the case must be awaiting_statements (409 ILLEGAL_STATE_TRANSITION); at or after due_at → 409, nothing written
//     (A3d decides; CI-A-025 (3)); a party that has a statement → 409 (one each, never edited);
//  4. insert the statement; when both parties have one → A3: round 1 with the first ratio of cfg and a deadline of
//     cfg.RoundTime, the case mediating with due_at = that deadline, arbitration.status_changed.
//
// cfg is read before tx opened; its error surfaces only in A3.
func (s *Service) State(ctx context.Context, tx pgx.Tx, callerID, id, text string, cfg MediationConfig, now time.Time) (oapi.ArbitrationView, error) {
	if !ids.ValidULID(id) {
		return oapi.ArbitrationView{}, yterr.ErrNotFound
	}
	q := arbitrationdb.New(tx)
	a, err := q.LockArbitration(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return oapi.ArbitrationView{}, yterr.ErrNotFound
	}
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("lock arbitration: %w", err)
	}
	now = s.afterLock(now)
	if a.Kind == KindReview {
		return s.stateReview(ctx, tx, a, callerID, text, cfg, now)
	}
	if a.BountyID == nil {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration %s: kind bounty without bounty_id", a.ID)
	}
	p, err := s.Bounties.Parties(ctx, tx, *a.BountyID)
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration %s: bounty parties: %w", a.ID, err)
	}
	var role oapi.ArbitrationViewMyRole
	switch callerID {
	case p.PosterID:
		role = oapi.ArbitrationViewMyRolePoster
	case p.TakerID:
		role = oapi.ArbitrationViewMyRoleTaker
	default:
		return oapi.ArbitrationView{}, yterr.ErrForbidden
	}
	if a.Status != StatusAwaitingStatements {
		return oapi.ArbitrationView{}, errNotAwaiting
	}
	if a.DueAt == nil || !now.Before(*a.DueAt) {
		return oapi.ArbitrationView{}, errStatementOver
	}
	stmts, err := q.ListArbitrationStatements(ctx, a.ID)
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration statements: %w", err)
	}
	other := false
	for _, st := range stmts {
		switch st.UserID {
		case callerID:
			return oapi.ArbitrationView{}, errStated
		case p.PosterID, p.TakerID:
			other = true
		}
	}

	_, err = q.InsertStatement(ctx, arbitrationdb.InsertStatementParams{
		ID: ids.NewULID(), ArbitrationID: a.ID, UserID: callerID, Body: text, Now: now,
	})
	if db.HasCode(err, db.CodeUniqueViolation) && db.ConstraintName(err) == constraintOneStatement {
		return oapi.ArbitrationView{}, errStated // cannot happen while the case row is locked
	}
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration %s: insert statement: %w", a.ID, err)
	}
	if other { // A3: both parties have stated
		if a, err = s.openMediation(ctx, tx, a, cfg, now); err != nil {
			return oapi.ArbitrationView{}, err
		}
	}
	members, err := q.ListArbitrationMembers(ctx, a.ID)
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration members: %w", err)
	}
	return s.view(ctx, tx, a, members, viewer{id: callerID, role: role, posterID: p.PosterID})
}

// openMediation is A3 on the awaiting_statements case a, locked by the caller: round 1 with cfg's first ratio and a
// deadline of cfg.RoundTime; the case mediating, round 1, due_at = that deadline; arbitration.status_changed.
func (s *Service) openMediation(ctx context.Context, tx pgx.Tx, a arbitrationdb.Arbitration, cfg MediationConfig, now time.Time) (arbitrationdb.Arbitration, error) {
	if cfg.err != nil {
		return arbitrationdb.Arbitration{}, fmt.Errorf("arbitration %s: mediation config: %w", a.ID, cfg.err)
	}
	deadline := now.Add(cfg.RoundTime)
	if _, err := arbitrationdb.New(tx).InsertRound(ctx, arbitrationdb.InsertRoundParams{
		ID: ids.NewULID(), ArbitrationID: a.ID, N: 1, Ratio: cfg.Ratios[0], Deadline: deadline, Now: now,
	}); err != nil {
		return arbitrationdb.Arbitration{}, fmt.Errorf("arbitration %s: insert round 1: %w", a.ID, err)
	}
	return s.move(ctx, tx, a, arbitrationdb.MoveArbitrationParams{
		ID: a.ID, FromStatus: StatusAwaitingStatements, Version: a.Version, Now: now,
		ToStatus: StatusMediating, Round: 1, DueAt: deadline,
	})
}

// stateReview is R3a on the kind=review case a, locked by State: only the dissenter (requested_by) states, else 403;
// the case must await statements before its deadline (409 as for kind bounty) and have no statement yet; the
// statement moves it to deciding with due_at = now + arbitration.deciding_hours (cfg.DecidingTime, read before tx
// opened) and review.arbitration_status_changed. There is no respondent and no mediation.
func (s *Service) stateReview(ctx context.Context, tx pgx.Tx, a arbitrationdb.Arbitration, callerID, text string, cfg MediationConfig, now time.Time) (oapi.ArbitrationView, error) {
	if a.RequestedBy == nil || *a.RequestedBy != callerID {
		return oapi.ArbitrationView{}, yterr.ErrForbidden
	}
	if a.Status != StatusAwaitingStatements {
		return oapi.ArbitrationView{}, errNotAwaiting
	}
	if a.DueAt == nil || !now.Before(*a.DueAt) {
		return oapi.ArbitrationView{}, errStatementOver
	}
	q := arbitrationdb.New(tx)
	stmts, err := q.ListArbitrationStatements(ctx, a.ID)
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration statements: %w", err)
	}
	if len(stmts) > 0 { // cannot happen: the statement moves the case on
		return oapi.ArbitrationView{}, errStated
	}
	if cfg.err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration %s: deciding config: %w", a.ID, cfg.err)
	}
	_, err = q.InsertStatement(ctx, arbitrationdb.InsertStatementParams{
		ID: ids.NewULID(), ArbitrationID: a.ID, UserID: callerID, Body: text, Now: now,
	})
	if db.HasCode(err, db.CodeUniqueViolation) && db.ConstraintName(err) == constraintOneStatement {
		return oapi.ArbitrationView{}, errStated
	}
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration %s: insert statement: %w", a.ID, err)
	}
	na, err := s.move(ctx, tx, a, arbitrationdb.MoveArbitrationParams{
		ID: a.ID, FromStatus: StatusAwaitingStatements, Version: a.Version, Now: now,
		ToStatus: StatusDeciding, Round: 0, DueAt: now.Add(cfg.DecidingTime),
	})
	if err != nil {
		return oapi.ArbitrationView{}, err
	}
	p, err := s.panelOf(ctx, tx, na)
	if err != nil {
		return oapi.ArbitrationView{}, err
	}
	members, err := q.ListArbitrationMembers(ctx, a.ID)
	if err != nil {
		return oapi.ArbitrationView{}, fmt.Errorf("arbitration members: %w", err)
	}
	return s.view(ctx, tx, na, members, viewer{id: callerID, role: oapi.ArbitrationViewMyRoleDissenter, decision: p.Decision})
}

// statementAction: a party may state while the case awaits statements, before the deadline, if it has none yet.
func statementAction(a arbitrationdb.Arbitration, role oapi.ArbitrationViewMyRole, hasOwn bool, now time.Time) bool {
	party := role == oapi.ArbitrationViewMyRolePoster || role == oapi.ArbitrationViewMyRoleTaker
	if a.Kind == KindReview {
		party = role == oapi.ArbitrationViewMyRoleDissenter
	}
	return party && a.Status == StatusAwaitingStatements && !hasOwn && a.DueAt != nil && now.Before(*a.DueAt)
}
