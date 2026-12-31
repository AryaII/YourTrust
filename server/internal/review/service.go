package review

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/review/reviewdb"
)

// TopicClaim is the topic of every review event (events/topics.yaml: claim.events, key claim_id).
const TopicClaim = "claim.events"

// PanelSize is the only panel size the contract allows (review.panel_opened.reviewer_ids has exactly 3 items).
const PanelSize = 3

// afterEvidenceTimeout bounds the C1 attempt that follows a createEvidence commit.
const afterEvidenceTimeout = 5 * time.Second

var (
	errNotFound  = yterr.ErrNotFound
	errForbidden = yterr.ErrForbidden
	errIllegal   = yterr.ErrIllegalState
)

// intParams reads config_params values (params.Reader): integers, and the JSON list lookup.strip_params.
type intParams interface {
	Int(ctx context.Context, key string) (int64, error)
	JSON(ctx context.Context, key string, v any) error
}

// Service holds the review state machine (docs/state-machines.md §3 C1, C2, C3 and §2.1 R1).
type Service struct {
	Pool   *pgxpool.Pool
	Params intParams
	Clock  clock.Clock
	Log    *slog.Logger
	Pages  ClaimPages
	Out    outbox.Writer
	Claims claim.Verdicts
	Rand   func() float64 // nil = math/rand/v2

	// afterBatch, when set (tests only), runs after each user's batch of a recompute committed; an error stops the
	// recompute there, as a crash would (FR-RV-5: it can stop halfway and resume).
	afterBatch func(done int) error
}

// Config is the review configuration, read from config_params before any transaction opens (AGENTS.md §8).
type Config struct {
	MinReputation int32         // review.min_reputation
	MinEvidence   int64         // review.min_evidence
	Observation   time.Duration // review.provisional_observation_hours
	DissentWindow time.Duration // arbitration.dissent_window_hours
	VoteWindow    time.Duration // review.vote_hours: a reviewer's time to vote (CI-B-017 (4))
	StripParams   []string      // lookup.strip_params: normalises evidence links for the independence rule (CI-B-018)
}

// LoadConfig reads the review parameters. review.panel_size must be 3 (the event contract); anything else is an
// error rather than a silently different panel.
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
	ev, err := get(KeyMinEvidence, 1, 1000)
	if err != nil {
		return Config{}, err
	}
	obs, err := get(KeyObservation, 1, 24*365)
	if err != nil {
		return Config{}, err
	}
	win, err := get(KeyDissentWindow, 1, 24*365)
	if err != nil {
		return Config{}, err
	}
	vote, err := get(KeyVoteHours, 1, 24*365)
	if err != nil {
		return Config{}, err
	}
	// JSON null leaves strip nil, which NormalizeURL reads as DefaultStripParams: the same as module lookup.
	var strip []string
	if err := s.Params.JSON(ctx, KeyStripParams, &strip); err != nil {
		return Config{}, fmt.Errorf("config %s: %w", KeyStripParams, err)
	}
	return Config{
		MinReputation: int32(rep), MinEvidence: ev, //nolint:gosec // bounded above
		Observation: time.Duration(obs) * time.Hour, DissentWindow: time.Duration(win) * time.Hour,
		VoteWindow: time.Duration(vote) * time.Hour, StripParams: strip,
	}, nil
}

// ── C1: entry condition, panel, weighted random draw ──

// Skip reasons of Open (logged; no user data).
const (
	SkipNone           = ""
	SkipNotFound       = "claim_not_found"
	SkipFolded         = "claim_folded"
	SkipState          = "verdict_state"     // not no_verdict (a panel is open, or a verdict exists)
	SkipFewEvidence    = "too_few_evidence"  // fewer than review.min_evidence distinct authors or sources (CI-B-018)
	SkipNoNewEvidence  = "no_new_evidence"   // nothing created after the last panel opened (after C3; scan only)
	SkipFewCandidates  = "too_few_reviewers" // fewer than 3 eligible reviewers
	SkipLostTransition = "lost_transition"   // the claim changed under the lock (cannot happen while it is held)
)

// OpenResult is the outcome of one C1 attempt.
type OpenResult struct {
	PanelID     string   // set when a panel was opened
	ReviewerIDs []string // the 3 reviewers drawn
	Skip        string   // why nothing was opened (Skip* constants)
	Candidates  int      // eligible reviewers found (when the draw ran)
	Rule        string   // the transition that opened the panel: RuleC1, RuleC5 or RuleC6
}

// The transitions of docs/state-machines.md §3 that open a panel.
const (
	RuleC1 = "C1" // no_verdict → in_review
	RuleC5 = "C5" // provisional → in_review: new evidence during the observation (FR-RV-5)
	RuleC6 = "C6" // final → in_review: new evidence after the final verdict, verdict_seq + 1 (FR-RV-5)
)

// AfterEvidence implements claim.ReviewEntry: one C1 attempt after a createEvidence commit, on a context the client
// cannot cancel and bounded in time; when the claim already has a verdict, one C5 or C6 attempt instead (Reopen). A
// failure is logged and left to the review entry scan or the reopen scan.
func (s *Service) AfterEvidence(ctx context.Context, claimID string) {
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), afterEvidenceTimeout)
	defer cancel()
	res, err := s.open(actx, claimID, true)
	if err == nil && res.Skip == SkipState {
		res, err = s.Reopen(actx, claimID) // a claim with a verdict: C5 or C6 (FR-RV-5)
	}
	switch {
	case err != nil:
		s.warn(ctx, "review entry after evidence failed; the entry scan retries", "claim_id", claimID, "err", err.Error())
	case res.Skip == SkipFewCandidates:
		s.warn(ctx, "review entry: too few eligible reviewers; the entry scan retries", "claim_id", claimID,
			"candidates", res.Candidates)
	}
}

// Open applies C1 to claimID when the entry condition holds: no_verdict, not folded, independent evidence (among the
// active items at least review.min_evidence distinct authors and as many distinct sources, CI-B-018), evidence created after the last panel opened, no open panel, and 3 eligible reviewers. In
// one transaction it locks the claim (FOR NO KEY UPDATE), moves it to in_review, creates the panel (voting deadline
// due_at = now + review.vote_hours) and its 3 tasks and
// writes claim.status_changed and review.panel_opened. Concurrent calls for one claim are serialised by the claim
// lock: the first opens the panel, the others find in_review and skip. Not meeting the condition is not an error.
//
// "Evidence created after the last panel opened" compares evidences.created_at with review_panels.created_at, both
// from the application clock (updated_at is set by a database trigger, another clock). Evidence added during a
// review therefore opens one more round after C3. That check is only how the scan decides; AfterEvidence (fresh) runs
// right after an evidence item was committed and skips it: an item whose created_at was taken before it waited for a
// claim lock can commit later than its timestamp says, and the panel never saw it (clean-context review, finding 2).
// A replayed createEvidence may then open one more round on the same evidence, which is harmless.
func (s *Service) Open(ctx context.Context, claimID string) (OpenResult, error) {
	return s.open(ctx, claimID, false)
}

func (s *Service) open(ctx context.Context, claimID string, fresh bool) (OpenResult, error) {
	cfg, err := s.LoadConfig(ctx)
	if err != nil {
		return OpenResult{}, err
	}
	now := s.now()
	var res OpenResult
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		res = OpenResult{}
		c, err := s.Claims.Lock(ctx, tx, claimID)
		if errors.Is(err, claim.ErrNotFound) {
			res.Skip = SkipNotFound
			return nil
		}
		if err != nil {
			return err
		}
		switch {
		case c.Folded:
			res.Skip = SkipFolded
			return nil
		case c.VerdictState != claim.VerdictNone:
			res.Skip = SkipState
			return nil
		case c.ActiveEvidence < cfg.MinEvidence:
			res.Skip = SkipFewEvidence
			return nil
		}
		ind, err := s.Claims.Independent(ctx, tx, claimID, cfg.StripParams)
		if err != nil {
			return err
		}
		if ind.Authors < cfg.MinEvidence || ind.Sources < cfg.MinEvidence {
			res.Skip = SkipFewEvidence
			return nil
		}
		q := reviewdb.New(tx)
		last, err := q.LastPanel(ctx, claimID)
		if err != nil {
			return fmt.Errorf("last panel: %w", err)
		}
		if !fresh && last.Round > 0 && !c.LatestEvidenceAt.After(last.OpenedAt) {
			res.Skip = SkipNoNewEvidence
			return nil
		}
		reexamined, err := s.reexaminedPanel(ctx, tx, q, c)
		if err != nil {
			return err
		}
		picked, cands, err := s.drawPanel(ctx, tx, q, cfg, c, reexamined)
		if err != nil {
			return err
		}
		res.Candidates = cands
		if picked == nil {
			res.Skip = SkipFewCandidates
			return nil
		}
		if err := s.Claims.Transition(ctx, tx, claim.VerdictChange{
			ClaimID: claimID, From: claim.VerdictNone, To: claim.VerdictInReview, Verdict: c.Verdict,
			Version: c.Version, VerdictSeq: c.VerdictSeq, Now: now,
		}); errors.Is(err, claim.ErrVerdictConflict) {
			res.Skip = SkipLostTransition
			return nil
		} else if err != nil {
			return err
		}
		panelID, err := s.insertPanel(ctx, tx, q, cfg, claimID, last.Round+1, c.VerdictSeq, picked, now)
		if err != nil {
			return err
		}
		res.PanelID, res.ReviewerIDs, res.Rule = panelID, picked, RuleC1
		return nil
	})
	if err != nil {
		return OpenResult{}, err
	}
	if res.PanelID != "" {
		s.Pages.Forget(ctx, claimID) // verdict_state is on the claim page
	}
	return res, nil
}

// drawPanel draws the reviewers of a new panel for the claim c, locked on tx (C1, C5, C6): the eligible reviewers in
// its domain minus its interested parties, everyone who recused on it (Conflicts) and the members of reexamined (the
// panel whose verdict the new panel judges again, CI-B-021 (8); "" for none), PanelSize of them by Draw. picked is nil
// when fewer than PanelSize are eligible; candidates is how many were.
func (s *Service) drawPanel(ctx context.Context, tx pgx.Tx, q *reviewdb.Queries, cfg Config, c claim.ReviewClaim, reexamined string) (picked []string, candidates int, err error) {
	recused, err := q.RecusedOnClaim(ctx, c.ID)
	if err != nil {
		return nil, 0, fmt.Errorf("recused reviewers: %w", err)
	}
	if reexamined != "" {
		members, err := q.PanelVotes(ctx, reexamined)
		if err != nil {
			return nil, 0, fmt.Errorf("members of panel %s: %w", reexamined, err)
		}
		for _, m := range members {
			recused = append(recused, m.ReviewerID)
		}
	}
	exclude := Conflicts(c.CreatorID, c.EvidenceAuthors, recused)
	cands, err := account.EligibleReviewers(ctx, tx, c.Domain, cfg.MinReputation, exclude)
	if err != nil {
		return nil, 0, err
	}
	if len(cands) < PanelSize {
		return nil, len(cands), nil
	}
	pend, err := q.PendingCounts(ctx, cands)
	if err != nil {
		return nil, 0, fmt.Errorf("pending counts: %w", err)
	}
	pending := make(map[string]int64, len(pend))
	for _, p := range pend {
		pending[p.ReviewerID] = p.N
	}
	return Draw(cands, pending, PanelSize, s.rand()), len(cands), nil
}

// insertPanel writes an open panel of round for claimID in verdict round verdictSeq (the claim's verdict_seq after the
// transition: CI-B-021 (4)) with a voting deadline of review.vote_hours, one task per reviewer in picked, and
// review.panel_opened, on tx. It returns the panel id.
func (s *Service) insertPanel(ctx context.Context, tx pgx.Tx, q *reviewdb.Queries, cfg Config, claimID string, round, verdictSeq int32, picked []string, now time.Time) (string, error) {
	panelID := ids.NewULID()
	due := now.Add(cfg.VoteWindow)
	if err := q.InsertPanel(ctx, reviewdb.InsertPanelParams{
		ID: panelID, ClaimID: claimID, Round: round, VerdictSeq: verdictSeq, DueAt: &due, Now: now,
	}); err != nil {
		return "", fmt.Errorf("insert panel: %w", err)
	}
	for _, r := range picked {
		if err := q.InsertAssignment(ctx, reviewdb.InsertAssignmentParams{ID: ids.NewULID(), PanelID: panelID, ReviewerID: r, Now: now}); err != nil {
			return "", fmt.Errorf("insert assignment: %w", err)
		}
	}
	if _, err := s.Out.Write(ctx, tx, outbox.Event{
		Topic: TopicClaim, EventType: "review.panel_opened", Version: 1, AggregateType: "claim", AggregateID: claimID,
		PartitionKey: claimID, Payload: panelOpened{PanelID: panelID, ClaimID: claimID, ReviewerIDs: picked},
	}); err != nil {
		return "", fmt.Errorf("outbox review.panel_opened: %w", err)
	}
	return panelID, nil
}

// reexaminedPanel is the panel whose verdict a new panel of the claim c (locked on tx) judges again; its members are
// not drawn (CI-B-021 (8): "the members of the previous round's deciding panel are not drawn for the next round"):
//   - C5 (provisional) and C6 (final): the claim's newest closed panel, whose C2 (or C9) made the verdict now reopened;
//   - C1 in a later round (no_verdict with verdict_seq > 0: round n+1 ended in C3 after C6): round n's deciding panel,
//     whose verdict round n+1 still judges;
//   - C1 in round 0: none ("").
func (s *Service) reexaminedPanel(ctx context.Context, tx pgx.Tx, q *reviewdb.Queries, c claim.ReviewClaim) (string, error) {
	switch {
	case c.VerdictState == claim.VerdictProvisional || c.VerdictState == claim.VerdictFinal:
		return latestClosed(ctx, q, c.ID)
	case c.VerdictSeq > 0:
		prev, err := s.previousRound(ctx, tx, c.ID, c.VerdictSeq-1)
		if errors.Is(err, errSettlement) {
			// The exclusion is a draw rule: a round that cannot be read (old data without its settlement) must not
			// keep the claim from ever getting a panel. Nobody is excluded; the warning names the claim.
			s.warn(ctx, "review: previous round unreadable, nobody excluded from the draw", "claim_id", c.ID,
				"verdict_seq", c.VerdictSeq-1, "err", err.Error())
			return "", nil
		}
		if err != nil {
			return "", err
		}
		return prev.PanelID, nil
	}
	return "", nil
}

// ScanResult counts one run of the review entry scan; Next is where the next run continues.
type ScanResult struct {
	Checked, Opened, FewReviewers int
	Next                          claim.EntryCursor
}

// Scan is the review entry scan: it runs Open on up to limit claims that may meet the entry condition (no_verdict,
// enough active evidence), newest evidence first, after cursor (the Next of the previous run; the zero cursor starts
// from the newest). Walking the whole set over successive runs means claims that are skipped every time (no new
// evidence after C3, too few reviewers) cannot starve the others. It catches a C1 attempt that never ran after a
// createEvidence commit (the process died, the database was briefly down) and a claim that waited for eligible
// reviewers. Running it twice, or on two workers at once, opens each panel once (the claim lock and the state
// condition decide).
func (s *Service) Scan(ctx context.Context, limit int32, cursor claim.EntryCursor) (ScanResult, error) {
	cfg, err := s.LoadConfig(ctx)
	if err != nil {
		return ScanResult{}, err
	}
	claimIDs, next, err := claim.ReviewEntryCandidates(ctx, s.Pool, cfg.MinEvidence, limit, cursor)
	if err != nil {
		return ScanResult{}, err
	}
	out := ScanResult{Next: next}
	for _, id := range claimIDs {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		res, err := s.Open(ctx, id)
		out.Checked++
		if err != nil {
			s.warn(ctx, "review entry scan: open failed", "claim_id", id, "err", err.Error())
			continue
		}
		if res.PanelID != "" {
			out.Opened++
		}
		if res.Skip == SkipFewCandidates {
			out.FewReviewers++
		}
	}
	return out, nil
}

// Conflicts is the set of users who may not review the claim (PRD FR-RV-1 「排除与说法有利益关系者和已回避者」,
// CI-B-017): its creator, the author of any of its evidence items (folded ones too), and anyone who recused on an
// earlier panel of it. Sorted, without duplicates.
func Conflicts(creatorID string, evidenceAuthors, recused []string) []string {
	set := map[string]bool{creatorID: true}
	for _, a := range evidenceAuthors {
		set[a] = true
	}
	for _, r := range recused {
		set[r] = true
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// Draw picks k of candidates by weighted random sampling without replacement (PRD 「待办越少权重越高」): a candidate with
// p open tasks has weight 1/(1+p). It uses the Efraimidis–Spirakis method: each candidate gets the key u^(1/w) =
// u^(1+p) for a uniform u in (0, 1], and the k largest keys win. One pass, no rejection, and a draw of k equals k
// successive weighted draws without replacement. Fewer than k candidates → all of them. The result keeps the
// candidates' order (ascending id), so the event and the rows do not reveal the draw order.
func Draw(candidates []string, pending map[string]int64, k int, uniform func() float64) []string {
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
		keys[i] = keyed{idx: i, key: math.Pow(u, float64(1+max(pending[c], 0)))}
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

// now is the clock truncated to microseconds, the precision of timestamptz, so a time written in an event
// (dissent_until) equals the stored one (review finding 4).
func (s *Service) now() time.Time { return s.Clock.Now().Truncate(time.Microsecond) }

func (s *Service) rand() func() float64 {
	if s.Rand != nil {
		return s.Rand
	}
	return rand.Float64
}

// panelOpened is the payload of review.panel_opened.
type panelOpened struct {
	PanelID     string   `json:"panel_id"`
	ClaimID     string   `json:"claim_id"`
	ReviewerIDs []string `json:"reviewer_ids"`
}

// ── voteReview: C2, C3, R1 ──

// VoteInput is a validated ReviewVoteRequest.
type VoteInput struct {
	Decision string // supported | refuted | insufficient
	Reason   string // 10–500 characters, trimmed; signed and public (FR-RV-2)
}

// Outcome is what a panel's votes decide (C2 or C3, with R1).
type Outcome struct {
	Result          string  // supported | refuted (C2) or no_verdict (C3)
	DissentReviewer *string // R1: the lone reviewer of a 2:1 between supported and refuted
	DissentDecision *string // R1: that reviewer's vote
}

// Decide applies C2, C3 and R1 to the votes of a closed panel (reviewer id → decision). Two identical decisions other
// than insufficient make the verdict (C2), anything else is no verdict (C3). When exactly two votes are one pole and
// the third is the other pole (supported against refuted, either direction), the third reviewer is the dissenter
// (R1); an insufficient third vote never makes one.
func Decide(votes map[string]string) Outcome {
	by := map[string][]string{}
	for reviewer, d := range votes {
		by[d] = append(by[d], reviewer)
	}
	for _, pole := range []string{DecisionSupported, DecisionRefuted} {
		if len(by[pole]) < 2 {
			continue
		}
		out := Outcome{Result: pole}
		other := DecisionRefuted
		if pole == DecisionRefuted {
			other = DecisionSupported
		}
		if len(by[pole]) == 2 && len(by[other]) == 1 && len(votes) == PanelSize {
			r, d := by[other][0], other
			out.DissentReviewer, out.DissentDecision = &r, &d
		}
		return out
	}
	return Outcome{Result: claim.VerdictNone}
}

// VoteResult tells the handler what changed.
type VoteResult struct {
	ClaimID string
	Closed  bool    // the panel closed with this vote
	Outcome Outcome // when Closed
}

// Vote records userID's decision on the review task reviewID in tx (FR-RV-1, FR-RV-2). The panel row is locked
// first, so the votes of one panel are serialised and the third vote closes it exactly once: C2 (two identical
// non-insufficient decisions → provisional with the verdict and due_at = now + observation) or C3 (→ no_verdict), with
// R1 for a 2:1 between the poles. A task can be voted on once (a second vote is 409, a replay of the same
// Idempotency-Key gets the first answer). Lock order: panel, then claim; C1 takes only the claim and inserts a new
// panel, so the two never wait for each other in opposite orders.
func (s *Service) Vote(ctx context.Context, tx pgx.Tx, cfg Config, reviewID, userID string, in VoteInput, now time.Time) (VoteResult, error) {
	q := reviewdb.New(tx)
	row, err := q.LockVotePanel(ctx, reviewID)
	if errors.Is(err, pgx.ErrNoRows) {
		return VoteResult{}, errNotFound
	}
	if err != nil {
		return VoteResult{}, fmt.Errorf("lock panel: %w", err)
	}
	if row.ReviewerID != userID {
		return VoteResult{}, errForbidden // not your task
	}
	if row.Status == "recused" { // replaced at the deadline: a wrong state (failures.go)
		return VoteResult{}, refuse(MachineReview, row.Status, "voted", errIllegal)
	}
	if row.PanelStatus != "open" || row.Status != "assigned" {
		return VoteResult{}, errIllegal // already voted: an "already done" answer, not counted
	}
	n, err := q.CastVote(ctx, reviewdb.CastVoteParams{Decision: in.Decision, Reason: in.Reason, Now: now, ID: reviewID})
	if err != nil {
		return VoteResult{}, fmt.Errorf("cast review vote: %w", err)
	}
	if n == 0 {
		return VoteResult{}, errIllegal
	}
	if _, err := s.Out.Write(ctx, tx, outbox.Event{
		Topic: TopicClaim, EventType: "review.vote_cast", Version: 1, AggregateType: "claim", AggregateID: row.ClaimID,
		PartitionKey: row.ClaimID, Payload: voteCast{PanelID: row.PanelID, ClaimID: row.ClaimID, ReviewerID: userID},
	}); err != nil {
		return VoteResult{}, fmt.Errorf("outbox review.vote_cast: %w", err)
	}
	res := VoteResult{ClaimID: row.ClaimID}
	votes, err := q.PanelVotes(ctx, row.PanelID)
	if err != nil {
		return VoteResult{}, fmt.Errorf("panel votes: %w", err)
	}
	decisions := map[string]string{}
	for _, v := range votes {
		if v.Status == "assigned" {
			return res, nil // still waiting for a vote
		}
		if v.Status == "voted" && v.Decision != nil {
			decisions[v.ReviewerID] = *v.Decision
		}
	}
	if len(decisions) < PanelSize {
		return res, nil // cannot happen: a recused reviewer is replaced in the same transaction (ReplaceLate)
	}
	out := Decide(decisions)
	c, err := s.Claims.Lock(ctx, tx, row.ClaimID)
	if err != nil {
		return VoteResult{}, err
	}
	if c.VerdictState != claim.VerdictInReview { // an open panel always has an in_review claim (C1); refuse rather than guess
		to := claim.VerdictProvisional // C2
		if out.Result == claim.VerdictNone {
			to = claim.VerdictNone // C3
		}
		return VoteResult{}, refuse(MachineClaim, c.VerdictState, to, errIllegal)
	}
	var until *time.Time
	if out.DissentReviewer != nil {
		u := now.Add(cfg.DissentWindow)
		until = &u
	}
	n, err = q.ClosePanel(ctx, reviewdb.ClosePanelParams{
		DissentReviewerID: out.DissentReviewer, DissentDecision: out.DissentDecision, DissentUntil: until, Now: now,
		ID: row.PanelID, Version: row.PanelVersion,
	})
	if err != nil {
		return VoteResult{}, fmt.Errorf("close panel: %w", err)
	}
	if n == 0 {
		return VoteResult{}, errIllegal
	}
	ch := claim.VerdictChange{
		ClaimID: row.ClaimID, From: claim.VerdictInReview, Version: c.Version, VerdictSeq: c.VerdictSeq, Now: now,
	}
	if out.Result == claim.VerdictNone { // C3
		ch.To = claim.VerdictNone
	} else { // C2
		v, due := out.Result, now.Add(cfg.Observation)
		ch.To, ch.Verdict, ch.DueAt = claim.VerdictProvisional, &v, &due
	}
	if err := s.Claims.Transition(ctx, tx, ch); errors.Is(err, claim.ErrVerdictConflict) {
		return VoteResult{}, errIllegal
	} else if err != nil {
		return VoteResult{}, err
	}
	if _, err := s.Out.Write(ctx, tx, outbox.Event{
		Topic: TopicClaim, EventType: "review.panel_closed", Version: 1, AggregateType: "claim", AggregateID: row.ClaimID,
		PartitionKey: row.ClaimID, Payload: panelClosed{
			PanelID: row.PanelID, ClaimID: row.ClaimID, Result: out.Result, DissentReviewerID: out.DissentReviewer,
			DissentUntil: until, DissentDecision: out.DissentDecision,
		},
	}); err != nil {
		return VoteResult{}, fmt.Errorf("outbox review.panel_closed: %w", err)
	}
	res.Closed, res.Outcome = true, out
	return res, nil
}

// voteCast is the payload of review.vote_cast: who voted, never what (AGENTS.md §8: no vote values in events or logs
// beyond the schema; the other reviewers must not learn a vote before casting theirs, FR-RV-1).
type voteCast struct {
	PanelID    string `json:"panel_id"`
	ClaimID    string `json:"claim_id"`
	ReviewerID string `json:"reviewer_id"`
}

// panelClosed is the payload of review.panel_closed (R1: the dissent fields are null without a dissenter).
type panelClosed struct {
	PanelID           string     `json:"panel_id"`
	ClaimID           string     `json:"claim_id"`
	Result            string     `json:"result"`
	DissentReviewerID *string    `json:"dissent_reviewer_id"`
	DissentUntil      *time.Time `json:"dissent_until"`
	DissentDecision   *string    `json:"dissent_decision"`
}

func (s *Service) warn(ctx context.Context, msg string, args ...any) {
	if s.Log != nil {
		s.Log.WarnContext(ctx, msg, args...)
	}
}
