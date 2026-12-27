package arbitration

// assign.go: FR-AR-2, A2. Three arbitrators are drawn for an accepted case by weighted random (fewer open seats, more
// weight), among the users module B says are eligible, minus the parties and every earlier member of the case.
// docs/state-machines.md §2 A2; PRD 3.5 FR-AR-2; events arbitration.status_changed.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/arbitration/arbitrationdb"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// PanelSize is the number of arbitrators of a case; config_params arbitration.panel_size must say the same ("3 取 2").
const PanelSize = 3

// Config keys read by this module (config_params, migration 0002).
const (
	KeyPanelSize      = "arbitration.panel_size"
	KeyMinReputation  = "arbitration.min_reputation"
	KeyMinReviews     = "arbitration.min_reviews"
	KeyStatementHours = "arbitration.statement_hours"
)

// EventStatusChanged is the domain event of every arbitration transition that neither opens nor closes the case.
const EventStatusChanged = "arbitration.status_changed"

// statusChangedPayload is the arbitration.status_changed payload (additionalProperties: false).
type statusChangedPayload struct {
	ArbitrationID string `json:"arbitration_id"`
	BountyID      string `json:"bounty_id"`
	// ArbitratorIDs: the three assigned arbitrators, only when ToStatus is awaiting_statements (A2; CI-A-023 (3)), so
	// the notification consumer knows whom to tell without reading this module's tables. Absent otherwise.
	ArbitratorIDs []string `json:"arbitrator_ids,omitempty"`
	FromStatus    string   `json:"from_status"`
	ToStatus      string   `json:"to_status"`
	Round         int16    `json:"round"`
}

// Config is the arbitration configuration, read from config_params before any transaction opens (AGENTS.md §8).
type Config struct {
	MinReputation int64         // arbitration.min_reputation
	MinReviews    int64         // arbitration.min_reviews
	StatementTime time.Duration // arbitration.statement_hours: the parties' time to write their statements (A2 due_at)
	// err: the parameters could not be read (ConfigError). Recuse fails with it only once it would draw, so a 403 or a
	// 409 is never turned into a 500.
	err error
}

// LoadConfig reads the arbitration parameters. arbitration.panel_size must be 3 (2 of 3 decides, A7): anything else
// is an error rather than a silently different panel.
func (s *Service) LoadConfig(ctx context.Context) (Config, error) {
	get := func(key string, lo, hi int64) (int64, error) {
		v, err := s.Params.Int(ctx, key)
		if err != nil {
			return 0, fmt.Errorf("config %s: %w", key, err)
		}
		if v < lo || v > hi {
			return 0, fmt.Errorf("config %s: %d is outside %d..%d", key, v, lo, hi)
		}
		return v, nil
	}
	if _, err := get(KeyPanelSize, PanelSize, PanelSize); err != nil {
		return Config{}, err
	}
	rep, err := get(KeyMinReputation, 0, math.MaxInt32)
	if err != nil {
		return Config{}, err
	}
	rev, err := get(KeyMinReviews, 0, math.MaxInt32)
	if err != nil {
		return Config{}, err
	}
	hours, err := get(KeyStatementHours, 1, 24*365)
	if err != nil {
		return Config{}, err
	}
	return Config{MinReputation: rep, MinReviews: rev, StatementTime: time.Duration(hours) * time.Hour}, nil
}

// Skip reasons of Assign (logged; no user data).
const (
	SkipNone           = ""
	SkipBusy           = "busy_or_moved"       // another scanner holds the case, or it is no longer accepted
	SkipKind           = "kind_review"         // kind review is assigned with FR-RV-8 (R3)
	SkipFewArbitrators = "too_few_arbitrators" // fewer than 3 eligible: the case stays accepted and an alert is logged
)

// AssignResult is the outcome of one A2 attempt.
type AssignResult struct {
	ArbitratorIDs []string // the 3 drawn, ascending id; empty when nothing was assigned
	Skip          string   // why nothing was assigned (Skip* constants)
	Candidates    int      // eligible arbitrators found (when the case was examined)
}

// Assign applies A2 to the case id in its own transaction: lock it while it is accepted (FOR UPDATE SKIP LOCKED: a
// case another scanner holds is skipped), exclude the poster, the taker and every earlier member of the case, ask
// Arbitrators for the eligible users in the claim's domain, and when there are at least 3 draw 3 by weighted random
// (Draw, weight 1/(1+open seats)); insert their seats, move the case to awaiting_statements with due_at = now +
// arbitration.statement_hours (version in WHERE) and write arbitration.status_changed, all in that transaction.
// Fewer than 3 eligible is not an error: nothing is written and the result says SkipFewArbitrators (the caller
// alerts). The parameters are read before the transaction opens and every read in it runs on it (AGENTS.md §8).
//
// Related accounts are not excluded: there is no data for them yet (as for reviewers, CI-B-017 (1)). The parties and
// the earlier members are the whole conflict of interest of a bounty case; the claim's creator is not excluded
// (docs/contract-issues.md CI-A-023 (1), decided 2026-12-27).
func (s *Service) Assign(ctx context.Context, pool db.Beginner, id string) (AssignResult, error) {
	cfg, err := s.LoadConfig(ctx)
	if err != nil {
		return AssignResult{}, err
	}
	now := s.now()
	var res AssignResult
	err = db.InTx(ctx, pool, func(tx pgx.Tx) error {
		res = AssignResult{}
		q := arbitrationdb.New(tx)
		rows, err := q.LockAssignable(ctx, id)
		if err != nil {
			return fmt.Errorf("lock arbitration: %w", err)
		}
		if len(rows) == 0 {
			res.Skip = SkipBusy
			return nil
		}
		a := rows[0]
		if a.Kind != KindBounty || a.BountyID == nil {
			res.Skip = SkipKind
			return nil
		}
		p, err := s.Bounties.Parties(ctx, tx, *a.BountyID)
		if err != nil {
			return fmt.Errorf("arbitration %s: bounty parties: %w", a.ID, err)
		}
		members, err := q.ListArbitrationMembers(ctx, a.ID)
		if err != nil {
			return fmt.Errorf("arbitration members: %w", err)
		}
		picked, n, err := s.drawSeats(ctx, tx, a, p, members, PanelSize, cfg)
		res.Candidates = n
		if err != nil {
			return err
		}
		if picked == nil {
			res.Skip = SkipFewArbitrators
			return nil
		}
		for _, u := range picked {
			if err := q.InsertMember(ctx, arbitrationdb.InsertMemberParams{
				ID: ids.NewULID(), ArbitrationID: a.ID, ArbitratorID: u, Now: now,
			}); err != nil {
				return fmt.Errorf("insert arbitration member: %w", err)
			}
		}
		na, err := q.AssignArbitration(ctx, arbitrationdb.AssignArbitrationParams{
			ID: a.ID, Version: a.Version, DueAt: now.Add(cfg.StatementTime), Now: now,
		})
		if errors.Is(err, pgx.ErrNoRows) { // cannot happen while the row lock is held
			return fmt.Errorf("arbitration %s: assign: %w", a.ID, errVersionConflict)
		}
		if err != nil {
			return fmt.Errorf("arbitration %s: assign: %w", a.ID, err)
		}
		if _, err := s.Out.Write(ctx, tx, outbox.Event{
			Topic: outbox.TopicBounty, EventType: EventStatusChanged, AggregateType: aggregateBounty,
			AggregateID: *na.BountyID, PartitionKey: *na.BountyID,
			Payload: statusChangedPayload{
				ArbitrationID: na.ID, BountyID: *na.BountyID, ArbitratorIDs: picked,
				FromStatus: StatusAccepted, ToStatus: na.Status, Round: na.Round,
			},
		}); err != nil {
			return fmt.Errorf("outbox %s: %w", EventStatusChanged, err)
		}
		res.ArbitratorIDs = picked
		return nil
	})
	if err != nil {
		return AssignResult{}, err
	}
	return res, nil
}

// drawSeats draws k arbitrators for case a (A2, and the replacements of the deciding expiry): Arbitrators.Eligible in
// the claim's domain, minus the poster, the taker and every member the case ever had (recused ones included), weighted
// by open workload (Draw). It returns the k drawn in ascending id order, or nil when fewer than k are eligible, and the
// number of eligible candidates. It writes nothing; every read runs on tx (AGENTS.md §8).
func (s *Service) drawSeats(ctx context.Context, tx pgx.Tx, a arbitrationdb.Arbitration, p BountyParties,
	members []arbitrationdb.ArbitrationMember, k int, cfg Config) ([]string, int, error) {
	exclude := []string{p.PosterID, p.TakerID}
	for _, m := range members {
		exclude = append(exclude, m.ArbitratorID)
	}
	cands, err := s.Arbitrators.Eligible(ctx, tx, ArbitratorFilter{
		ClaimID: p.ClaimID, MinReputation: cfg.MinReputation, MinReviews: cfg.MinReviews, Exclude: sortedSet(exclude),
	})
	if err != nil {
		return nil, 0, fmt.Errorf("arbitration %s: eligible arbitrators: %w", a.ID, err)
	}
	cands = without(cands, exclude) // the interface promises it; a party is never drawn even if it does not
	if len(cands) < k {
		return nil, len(cands), nil
	}
	load, err := arbitrationdb.New(tx).OpenWorkload(ctx, cands)
	if err != nil {
		return nil, len(cands), fmt.Errorf("open workload: %w", err)
	}
	open := make(map[string]int64, len(load))
	for _, l := range load {
		open[l.ArbitratorID] = l.N
	}
	return Draw(cands, open, k, s.rand()), len(cands), nil
}

// ScanResult counts one run of the A2 scan.
type ScanResult struct {
	Checked, Assigned, FewArbitrators int
}

// scanStart is before every created_at, so the first page of a scan starts at the oldest case.
var scanStart = time.Unix(0, 0).UTC()

// ScanAssign is the A2 scan: it runs Assign on every kind=bounty case that is still accepted, oldest first, page by
// page (limit per page), so cases that wait for eligible arbitrators cannot starve the others. A case with fewer than
// 3 eligible arbitrators is logged at WARN on every run (the alert of A2; an administrator's assignment, FR-AD-4, is
// postponed) and stays accepted. One failing case is logged and the others go on. Running it twice, or on two workers
// at once, assigns each case once (SKIP LOCKED and the state condition decide).
func (s *Service) ScanAssign(ctx context.Context, pool db.Beginner, limit int32) (ScanResult, error) {
	var out ScanResult
	cur := arbitrationdb.ListAssignableParams{AfterCreated: scanStart, AfterID: "", Lim: limit}
	for {
		rows, err := listAssignable(ctx, pool, cur)
		if err != nil {
			return out, err
		}
		for _, r := range rows {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			res, err := s.Assign(ctx, pool, r.ID)
			out.Checked++
			switch {
			case err != nil:
				s.log().WarnContext(ctx, "arbitration assign scan: assign failed", "arbitration_id", r.ID, "err", err.Error())
			case len(res.ArbitratorIDs) > 0:
				out.Assigned++
			case res.Skip == SkipFewArbitrators:
				out.FewArbitrators++
				s.log().WarnContext(ctx, "arbitration: fewer than 3 eligible arbitrators; the case stays accepted",
					"alert", "arbitration_too_few_arbitrators", "arbitration_id", r.ID, "candidates", res.Candidates)
			}
		}
		if len(rows) < int(limit) {
			return out, nil
		}
		last := rows[len(rows)-1]
		cur.AfterCreated, cur.AfterID = last.CreatedAt, last.ID
	}
}

func listAssignable(ctx context.Context, pool db.Beginner, p arbitrationdb.ListAssignableParams) ([]arbitrationdb.ListAssignableRow, error) {
	var rows []arbitrationdb.ListAssignableRow
	err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		rows, err = arbitrationdb.New(tx).ListAssignable(ctx, p)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list assignable arbitrations: %w", err)
	}
	return rows, nil
}

// Draw picks k of candidates by weighted random sampling without replacement (PRD FR-AR-2 「按同样的加权随机算法抽取
// （待办越少权重越高）」, the algorithm of the review draw, FR-RV-1): a candidate with p open seats has weight 1/(1+p).
// Efraimidis–Spirakis: each candidate gets the key u^(1+p) for a uniform u in (0, 1], and the k largest keys win.
// Fewer than k candidates → all of them. The result keeps the candidates' order (ascending id), so the rows and the
// event do not reveal the draw order. uniform returns values in [0, 1).
func Draw(candidates []string, open map[string]int64, k int, uniform func() float64) []string {
	if len(candidates) <= k {
		return append([]string(nil), candidates...)
	}
	type keyed struct {
		idx int
		key float64
	}
	keys := make([]keyed, len(candidates))
	for i, c := range candidates {
		u := 1 - uniform() // (0, 1]
		keys[i] = keyed{idx: i, key: math.Pow(u, float64(1+max(open[c], 0)))}
	}
	sort.SliceStable(keys, func(a, b int) bool { return keys[a].key > keys[b].key })
	chosen := make([]int, 0, k)
	for _, kk := range keys[:k] {
		chosen = append(chosen, kk.idx)
	}
	sort.Ints(chosen)
	out := make([]string, 0, k)
	for _, i := range chosen {
		out = append(out, candidates[i])
	}
	return out
}

// sortedSet returns ids sorted, without duplicates and without "".
func sortedSet(ids []string) []string {
	set := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" && !set[id] {
			set[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// without returns cands minus every id in exclude, in the same order.
func without(cands, exclude []string) []string {
	ex := make(map[string]bool, len(exclude))
	for _, e := range exclude {
		ex[e] = true
	}
	out := make([]string, 0, len(cands))
	for _, c := range cands {
		if !ex[c] {
			out = append(out, c)
		}
	}
	return out
}

// now is the clock truncated to microseconds, the precision of timestamptz, so a time in a response equals the
// stored one.
func (s *Service) now() time.Time { return s.Clock.Now().UTC().Truncate(time.Microsecond) }

func (s *Service) rand() func() float64 {
	if s.Rand != nil {
		return s.Rand
	}
	return rand.Float64
}
