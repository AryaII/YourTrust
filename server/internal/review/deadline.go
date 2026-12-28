package review

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/notification"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/review/reviewdb"
)

// ── The voting deadline (CI-B-017 (4), note after docs/state-machines.md §3) ──

// Skip reasons of ReplaceLate (logged; no user data).
const (
	LateSkipClosed       = "panel_closed"      // closed or unknown: nothing to do
	LateSkipNotDue       = "not_due"           // the deadline has not passed (or another scanner moved it)
	LateSkipNoLate       = "no_late_reviewer"  // every task voted (an open panel never has this; kept for safety)
	LateSkipFewReviewers = "too_few_reviewers" // fewer eligible replacements than late reviewers; retried next run
)

// LateResult is the outcome of one ReplaceLate call.
type LateResult struct {
	Recused      []string   // the late reviewers marked recused (ascending id)
	Replacements []string   // the reviewers drawn in their place (ascending id)
	DueAt        *time.Time // the panel's new deadline, when replaced
	Skip         string     // why nothing changed (LateSkip* constants)
	Late         int        // reviewers without a vote at the deadline
	Candidates   int        // eligible replacements found (when the draw ran)
}

// ReplaceLate applies the voting deadline to one panel. In one transaction it locks the panel row (FOR UPDATE, the
// lock voteReview takes first), checks that the panel is open and its deadline has passed at the clock's now, marks
// every reviewer who has not voted recused, draws as many replacements by the C1 weighted draw (same eligibility; the
// exclusions are the claim's interested parties, everyone who recused on the claim, the late reviewers and the
// panel's current members), inserts their tasks, and sets due_at = now + review.vote_hours. Lock order panel → claim,
// as in Vote.
//
// All or nothing: when there are fewer eligible replacements than late reviewers, nothing is written; the late
// reviewers keep their tasks (they may still vote) and the next scan tries again. A partial replacement would need a
// deadline per task, which the schema does not have (one due_at per panel): the new deadline would either give the
// late reviewer who was kept another vote_hours, or give the new reviewer none.
//
// No domain event is written for a replacement (CI-B-017 (4): review.panel_opened is not reused); each replacement
// gets a notification.requested (type review.assigned) on the same transaction (CI-B-028 (4)).
// A vote and the scan on the same panel are serialised by the panel lock: either the vote lands first (the reviewer is
// no longer late) or the recusal does (the vote then answers 409). Two scanners: the second finds the new deadline and
// skips.
func (s *Service) ReplaceLate(ctx context.Context, panelID string) (LateResult, error) {
	cfg, err := s.LoadConfig(ctx)
	if err != nil {
		return LateResult{}, err
	}
	now := s.now()
	var res LateResult
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		res = LateResult{}
		q := reviewdb.New(tx)
		p, err := q.LockOpenPanel(ctx, panelID)
		if errors.Is(err, pgx.ErrNoRows) {
			res.Skip = LateSkipClosed
			return nil
		}
		if err != nil {
			return fmt.Errorf("lock panel: %w", err)
		}
		due := p.CreatedAt.Add(cfg.VoteWindow) // a panel opened before migration 0011 has no due_at
		if p.DueAt != nil {
			due = *p.DueAt
		}
		if now.Before(due) {
			res.Skip = LateSkipNotDue
			return nil
		}
		tasks, err := q.PanelVotes(ctx, panelID)
		if err != nil {
			return fmt.Errorf("panel votes: %w", err)
		}
		var late []reviewdb.PanelVotesRow
		members := make([]string, 0, len(tasks))
		for _, t := range tasks {
			members = append(members, t.ReviewerID) // voted, assigned and recused: none may sit on the panel again
			if t.Status == "assigned" {
				late = append(late, t)
			}
		}
		res.Late = len(late)
		if len(late) == 0 {
			res.Skip = LateSkipNoLate
			return nil
		}
		c, err := s.Claims.Lock(ctx, tx, p.ClaimID)
		if err != nil {
			return err
		}
		recused, err := q.RecusedOnClaim(ctx, p.ClaimID)
		if err != nil {
			return fmt.Errorf("recused reviewers: %w", err)
		}
		exclude := Conflicts(c.CreatorID, c.EvidenceAuthors, append(recused, members...))
		cands, err := account.EligibleReviewers(ctx, tx, c.Domain, cfg.MinReputation, exclude)
		if err != nil {
			return err
		}
		res.Candidates = len(cands)
		if len(cands) < len(late) {
			res.Skip = LateSkipFewReviewers
			return nil
		}
		pend, err := q.PendingCounts(ctx, cands)
		if err != nil {
			return fmt.Errorf("pending counts: %w", err)
		}
		pending := make(map[string]int64, len(pend))
		for _, pc := range pend {
			pending[pc.ReviewerID] = pc.N
		}
		picked := Draw(cands, pending, len(late), s.rand())
		for _, t := range late {
			n, err := q.RecuseTask(ctx, reviewdb.RecuseTaskParams{Now: now, ID: t.ID})
			if err != nil {
				return fmt.Errorf("recuse task: %w", err)
			}
			if n == 0 {
				return fmt.Errorf("recuse task %s: not assigned under the panel lock", t.ID)
			}
			res.Recused = append(res.Recused, t.ReviewerID)
		}
		for _, r := range picked {
			if err := q.InsertAssignment(ctx, reviewdb.InsertAssignmentParams{ID: ids.NewULID(), PanelID: panelID, ReviewerID: r, Now: now}); err != nil {
				return fmt.Errorf("insert assignment: %w", err)
			}
			// 「你被抽选为评审员」 for the replacement (CI-B-028 (4)): a request on the same transaction; the writer makes
			// the text from its template.
			if _, err := s.Out.Write(ctx, tx, outbox.Event{
				Topic: notification.TopicNotify, EventType: notification.EventRequested, Version: 1, AggregateType: "user",
				AggregateID: r, PartitionKey: r, Payload: notification.Request{UserID: r, Type: notification.TypeReviewAssigned,
					Payload: notification.ReviewAssignedFacts{PanelID: panelID, ClaimID: p.ClaimID}},
			}); err != nil {
				return fmt.Errorf("outbox notification.requested: %w", err)
			}
		}
		next := now.Add(cfg.VoteWindow)
		n, err := q.ExtendPanel(ctx, reviewdb.ExtendPanelParams{DueAt: &next, Now: now, ID: panelID, Version: p.Version})
		if err != nil {
			return fmt.Errorf("extend panel: %w", err)
		}
		if n == 0 {
			return fmt.Errorf("extend panel %s: changed under the lock", panelID)
		}
		res.Replacements, res.DueAt = picked, &next
		return nil
	})
	if err != nil {
		return LateResult{}, err
	}
	return res, nil
}

// DeadlineCursor is where the next run of the deadline scan continues: the (deadline, id) of the last panel it saw.
// The zero cursor starts from the oldest deadline.
type DeadlineCursor struct {
	Due time.Time
	ID  string
}

// DeadlineScanResult counts one run of the deadline scan; Next is where the next run continues.
type DeadlineScanResult struct {
	Checked, Replaced, FewReviewers int
	Next                            DeadlineCursor
}

// ScanDeadlines is the voting-deadline scan: it runs ReplaceLate on up to limit open panels whose deadline has passed,
// oldest deadline first, after cursor. A panel that waits for eligible reviewers stays due and is visited again on
// every pass, but the cursor walks past it, so such panels cannot starve the others; after a short page the cursor
// starts again from the beginning. Running it twice, or on two workers at once, replaces each late reviewer once.
func (s *Service) ScanDeadlines(ctx context.Context, limit int32, cursor DeadlineCursor) (DeadlineScanResult, error) {
	cfg, err := s.LoadConfig(ctx)
	if err != nil {
		return DeadlineScanResult{}, err
	}
	after := cursor
	if after.ID == "" {
		after.Due = time.Unix(0, 0).UTC()
	}
	rows, err := reviewdb.New(s.Pool).DuePanels(ctx, reviewdb.DuePanelsParams{
		VoteHours: int32(cfg.VoteWindow / time.Hour), //nolint:gosec // bounded by LoadConfig
		Now:       s.now(), AfterDue: after.Due, AfterID: after.ID, Lim: limit,
	})
	if err != nil {
		return DeadlineScanResult{}, fmt.Errorf("due panels: %w", err)
	}
	var out DeadlineScanResult
	if int32(len(rows)) == limit && len(rows) > 0 { //nolint:gosec // len ≤ limit
		last := rows[len(rows)-1]
		out.Next = DeadlineCursor{Due: last.Due, ID: last.ID}
	}
	for _, r := range rows {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		res, err := s.ReplaceLate(ctx, r.ID)
		out.Checked++
		if err != nil {
			s.warn(ctx, "review deadline scan: replace failed", "panel_id", r.ID, "err", err.Error())
			continue
		}
		if len(res.Replacements) > 0 {
			out.Replaced++
		}
		if res.Skip == LateSkipFewReviewers {
			out.FewReviewers++
			s.warn(ctx, "review deadline: too few eligible replacements; retried next run", "panel_id", r.ID,
				"late", res.Late, "candidates", res.Candidates)
		}
	}
	return out, nil
}
