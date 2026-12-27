package bounty

// verify.go: the bounty module's half of FR-BT-11 (UTrust AI as the taker of a mode=ai bounty; docs/state-machines.md
// §1 "AI bounties", rows B3b and B8b). The ai-result-handler in cmd/worker (agent D, a3) calls these when ai-service
// answers an ai.verify_requested task. AI output is advice: ai-service only reports what it found; whether the bounty
// is taken, submitted or refunded is decided here (AGENTS.md §8).
//
//   - ai.verify_completed status=ok    → ApplyVerifyResult: B2 (take as the AI user, only while open) and B5 (submit
//     the event's evidence) in one transaction, the event's process stored in bounty_submissions.ai_process;
//   - ai.verify_completed status=failed → FailVerify: B3b (open or in_progress → refunded, P-REFUND, ai_failed);
//   - ai.task_failed of a verify task   → FailVerify as well, once the caller knows the bounty of the task (the event
//     carries only the task_id: docs/contract-issues.md CI-A-028 (1)).
//
// The pre-check of the AI's submission, B7 (back to in_progress for the next attempt) and B8b (third return →
// refunded) are in precheck.go; a verifier that never answers is ended by B3 or B6 at the deadline.
//
// Every delivery is idempotent on task_id: each bounty_events row this file writes carries "verify_task:<task_id>" in
// its note, and a result of a task already seen on the bounty changes nothing. A result that arrives when the bounty
// no longer waits for the verifier (stale) changes nothing either. The caller's processed_events row on the event_id
// is the first line of defence; this is the second, for a redelivery with another event_id.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Limits of ai.verify_completed.payload.process (events/schemas/domain-events.v1.json, api/openapi.yaml AiProcess).
const (
	maxDroppedSources = 20
	maxDroppedURL     = 2048
)

var (
	// ErrVerifyMismatch: the result names no bounty, a mode=human bounty, or a malformed id. It can never apply; the
	// consumer skips it (kafka.Permanent).
	ErrVerifyMismatch = errors.New("verify result does not match an AI bounty")
	// ErrVerifyInvalid: the evidence or the process of an ok result breaks the event schema or the rules of a
	// submission (E52: 1–10 items, each with stance, a 1–1000 character body and an http(s) source_url). It can never
	// apply; the consumer skips it. The bounty is left as it is: B3 or B6 ends it at the deadline.
	ErrVerifyInvalid = errors.New("verify result invalid")
)

// Why a verify result changed nothing (VerifyApplied.Ignored).
const (
	VerifyDuplicate      = "duplicate"       // a result of this task already changed the bounty
	VerifyStale          = "stale"           // the bounty no longer waits for the verifier
	VerifyDeadlinePassed = "deadline_passed" // B2 needs now < deadline, B5 now ≤ deadline; B3 or B6 refunds it
	VerifyTakerExcluded  = "taker_excluded"  // the AI user is in excluded_taker_ids (cannot happen: B8b replaces B8)
	VerifyTakerLimit     = "taker_limit"     // E51: the AI user already has bounty.max_in_progress_per_taker unfinished (CI-A-028 (2))
)

// VerifyEvidence is one evidence item of ai.verify_completed.payload.evidence.
type VerifyEvidence struct {
	Stance    string // support or refute
	Body      string // plain text, may quote web pages: never logged
	SourceURL string
}

// VerifyResult is an ai.verify_completed with status=ok.
type VerifyResult struct {
	TaskID   string
	BountyID string
	// AIUserID is users.id of UTrust AI (the one user with kind='ai'). The caller resolves it (bounty never reads the
	// users table, AGENTS.md §3) and must pass that user only: this function trusts it.
	AIUserID string
	Evidence []VerifyEvidence
	// Process is payload.process as received (raw JSON), or nil when the event has none. Validated against the
	// schema; stored in bounty_submissions.ai_process.
	Process json.RawMessage
}

// VerifyFailure is an ai.verify_completed with status=failed, or the ai.task_failed of a verify task.
type VerifyFailure struct {
	TaskID   string
	BountyID string
}

// VerifyApplied says what a verify result did: Rule is "B2+B5", "B5" or "B3b", or "" when it was ignored, with the
// reason in Ignored. SubmissionID is set by B5.
type VerifyApplied struct {
	Rule         string
	BountyID     string
	SubmissionID string
	Ignored      string
}

// VerifyConfig is the snapshot of config_params that one verify result uses (E51 and the submission limit).
type VerifyConfig struct {
	take   TakeConfig
	submit SubmitConfig
}

// VerifyConfig reads the parameters of ApplyVerifyResult. Call it BEFORE opening the transaction (AGENTS.md §8:
// params.Reader may query the pool on a cache miss).
func (s *Service) VerifyConfig(ctx context.Context) (VerifyConfig, error) {
	tc, err := s.TakeConfig(ctx)
	if err != nil {
		return VerifyConfig{}, err
	}
	sc, err := s.SubmitConfig(ctx)
	if err != nil {
		return VerifyConfig{}, err
	}
	return VerifyConfig{take: tc, submit: sc}, nil
}

// verifyNote is the bounty_events.note of every row the verify path writes.
func verifyNote(taskID string) *string {
	n := "verify_task:" + taskID
	return &n
}

// ApplyVerifyResult applies an ai.verify_completed with status=ok on tx (FR-BT-11). cfg must have been read before tx
// opened (VerifyConfig). In order:
//
//  1. validate the ids, the evidence (E52 rules, every item with a source_url) and the process → ErrVerifyInvalid;
//  2. lock the bounty (unknown, or mode=human → ErrVerifyMismatch);
//  3. a result of this task already changed the bounty → ignored (duplicate);
//  4. open: B2 as the AI user with the guards of docs/state-machines.md B2 in the contract's order (deadline, E59 as
//     ErrVerifyMismatch, excluded, E51 under the per-taker lock; E50 is not checked for the AI); a refused guard
//     → ignored, nothing written. in_progress with the AI as taker (the next attempt after B7): no take. Any other
//     state → ignored (stale);
//  5. B5 with the guards of Submit (now ≤ deadline, submission_count < bounty.max_submissions; refused → ignored),
//     the bounty_submissions row, bounty.submitted (the dispatcher turns it into ai.precheck_requested), and process
//     in ai_process.
//
// Steps 4 and 5 commit together or not at all; nothing here takes a second pool connection.
func (s *Service) ApplyVerifyResult(ctx context.Context, tx pgx.Tx, cfg VerifyConfig, r VerifyResult, now time.Time) (VerifyApplied, error) {
	if !ids.ValidULID(r.TaskID) || !ids.ValidULID(r.BountyID) || !ids.ValidULID(r.AIUserID) {
		return VerifyApplied{}, fmt.Errorf("%w: malformed id", ErrVerifyMismatch)
	}
	refs, err := verifyEvidenceRefs(r.Evidence)
	if err != nil {
		return VerifyApplied{}, err
	}
	process, err := verifyProcess(r.Process)
	if err != nil {
		return VerifyApplied{}, err
	}

	b, seen, err := s.lockVerify(ctx, tx, r.BountyID, r.TaskID)
	if err != nil {
		return VerifyApplied{}, err
	}
	out := VerifyApplied{BountyID: b.ID}
	if seen {
		out.Ignored = VerifyDuplicate
		return out, nil
	}
	note := verifyNote(r.TaskID)

	rule := "B5"
	switch {
	case Status(b.Status) == StatusOpen:
		if why, err := s.verifyTakeAllowed(ctx, tx, cfg, b, r.AIUserID, now); err != nil || why != "" {
			out.Ignored = why
			return out, err
		}
		if b, err = s.ApplyWith(ctx, tx, b, TrigTake, &r.AIUserID, now, Effects{EventNote: note}); err != nil {
			return VerifyApplied{}, err
		}
		rule = "B2+B5"
	case Status(b.Status) == StatusInProgress && b.TakerID != nil && *b.TakerID == r.AIUserID:
	default:
		out.Ignored = VerifyStale
		return out, nil
	}

	if err := submitAllowed(b, cfg.submit, r.AIUserID, now); err != nil {
		if errors.Is(err, errDeadlinePassed) {
			out.Ignored = VerifyDeadlinePassed
		} else {
			out.Ignored = VerifyStale
		}
		if rule == "B2+B5" {
			// cannot happen (B2 checked now < deadline on the same row), and a take without its submission must not
			// commit: fail so the caller rolls back.
			return VerifyApplied{}, fmt.Errorf("verify %s: submit refused right after the take: %w", b.ID, err)
		}
		return out, nil
	}
	_, sub, err := s.submitLocked(ctx, tx, b, r.AIUserID, refs, nil, now, Effects{EventNote: note})
	if err != nil {
		return VerifyApplied{}, err
	}
	if process != nil {
		n, err := bountydb.New(tx).SetSubmissionAIProcess(ctx, bountydb.SetSubmissionAIProcessParams{ID: sub.ID, AiProcess: process})
		if err != nil {
			return VerifyApplied{}, fmt.Errorf("ai process: %w", err)
		}
		if n != 1 {
			return VerifyApplied{}, fmt.Errorf("ai process of %s: %d rows updated", sub.ID, n)
		}
	}
	out.Rule, out.SubmissionID = rule, sub.ID
	return out, nil
}

// FailVerify applies an ai.verify_completed with status=failed, or the ai.task_failed of a verify task, on tx: B3b
// (open or in_progress → refunded, P-REFUND, fee kept, reason ai_failed). Unknown bounty, mode=human or a malformed
// id → ErrVerifyMismatch; a task already seen on the bounty → ignored (duplicate); any other state → ignored (stale:
// the verifier already delivered, or the bounty ended).
func (s *Service) FailVerify(ctx context.Context, tx pgx.Tx, f VerifyFailure, now time.Time) (VerifyApplied, error) {
	if !ids.ValidULID(f.TaskID) || !ids.ValidULID(f.BountyID) {
		return VerifyApplied{}, fmt.Errorf("%w: malformed id", ErrVerifyMismatch)
	}
	b, seen, err := s.lockVerify(ctx, tx, f.BountyID, f.TaskID)
	if err != nil {
		return VerifyApplied{}, err
	}
	out := VerifyApplied{BountyID: b.ID}
	if seen {
		out.Ignored = VerifyDuplicate
		return out, nil
	}
	if st := Status(b.Status); st != StatusOpen && st != StatusInProgress {
		out.Ignored = VerifyStale
		return out, nil
	}
	if _, err := s.ApplyWith(ctx, tx, b, TrigAIFailed, nil, now, Effects{EventNote: verifyNote(f.TaskID)}); err != nil {
		return VerifyApplied{}, err
	}
	out.Rule = "B3b"
	return out, nil
}

// lockVerify locks the bounty of a verify result and reports whether a result of taskID already changed it.
func (s *Service) lockVerify(ctx context.Context, tx pgx.Tx, bountyID, taskID string) (bountydb.Bounty, bool, error) {
	b, err := lockForTransition(ctx, tx, bountyID)
	if errors.Is(err, yterr.ErrNotFound) {
		return bountydb.Bounty{}, false, fmt.Errorf("%w: unknown bounty", ErrVerifyMismatch)
	}
	if err != nil {
		return bountydb.Bounty{}, false, err
	}
	if b.Mode != ModeAI {
		return bountydb.Bounty{}, false, fmt.Errorf("%w: mode %s", ErrVerifyMismatch, b.Mode)
	}
	seen, err := bountydb.New(tx).VerifyTaskSeen(ctx, bountydb.VerifyTaskSeenParams{BountyID: b.ID, Note: *verifyNote(taskID)})
	if err != nil {
		return bountydb.Bounty{}, false, fmt.Errorf("verify task seen: %w", err)
	}
	return b, seen, nil
}

// verifyTakeAllowed checks the B2 guards for the AI user on the locked open bounty b, in the contract's order. A
// refusal is returned as an ignore reason (nothing written); E59 (the AI as poster) is ErrVerifyMismatch. E51 takes
// the per-taker lock that Take takes, so a human take and an AI result never race on the count.
func (s *Service) verifyTakeAllowed(ctx context.Context, tx pgx.Tx, cfg VerifyConfig, b bountydb.Bounty, aiUserID string, now time.Time) (string, error) {
	if !now.Before(b.Deadline) {
		return VerifyDeadlinePassed, nil
	}
	if b.PosterID == aiUserID {
		return "", fmt.Errorf("%w: the AI user is the poster", ErrVerifyMismatch)
	}
	if slices.Contains(b.ExcludedTakerIds, aiUserID) {
		return VerifyTakerExcluded, nil
	}
	q := bountydb.New(tx)
	if err := q.LockTakerTake(ctx, aiUserID); err != nil {
		return "", fmt.Errorf("take lock: %w", err)
	}
	n, err := q.CountTakerUnfinished(ctx, aiUserID)
	if err != nil {
		return "", fmt.Errorf("unfinished count: %w", err)
	}
	if n >= cfg.take.maxInProgress {
		return VerifyTakerLimit, nil
	}
	return "", nil
}

// verifyEvidenceRefs validates the evidence of an ok result with the rules of a human submission (parseEvidenceItem:
// stance, body 1–1000 characters after trimming, no control characters, an http(s) source_url of at most 2048) plus
// the event's own: 1–10 items, each with a source_url. Returns what bounty_submissions.evidence_refs stores. The error
// names the fields, never their content.
func verifyEvidenceRefs(items []VerifyEvidence) ([]byte, error) {
	if len(items) < 1 || len(items) > maxEvidenceItems {
		return nil, fmt.Errorf("%w: %d evidence items", ErrVerifyInvalid, len(items))
	}
	stored := make([]storedEvidence, len(items))
	for i, it := range items {
		if it.SourceURL == "" {
			return nil, fmt.Errorf("%w: evidence[%d].source_url missing", ErrVerifyInvalid, i)
		}
		raw, err := json.Marshal(map[string]string{"stance": it.Stance, "body": it.Body, "source_url": it.SourceURL})
		if err != nil {
			return nil, fmt.Errorf("verify evidence %d: %w", i, err)
		}
		ev, fields := parseEvidenceItem(fmt.Sprintf("evidence[%d]", i), raw)
		if len(fields) > 0 {
			return nil, fmt.Errorf("%w: %s (%s)", ErrVerifyInvalid, fields[0].Field, fields[0].Rule)
		}
		stored[i].SubmissionEvidence = ev
	}
	refs, err := json.Marshal(stored)
	if err != nil {
		return nil, fmt.Errorf("evidence refs: %w", err)
	}
	return refs, nil
}

// processIn mirrors ai.verify_completed.payload.process; pointers tell a missing required field from a zero.
type processIn struct {
	Steps          *int64       `json:"steps"`
	Searches       *int64       `json:"searches"`
	SourcesRead    *int64       `json:"sources_read"`
	SourcesUsed    *int64       `json:"sources_used"`
	SourcesDropped *[]droppedIn `json:"sources_dropped"`
	StoppedBy      *string      `json:"stopped_by"`
	DurationMs     *int64       `json:"duration_ms"`
}

type droppedIn struct {
	URL    *string `json:"url"`
	Reason *string `json:"reason"`
}

// verifyProcess validates payload.process against the event schema (every field required, no other field, counts
// ≥ 0, at most 20 dropped sources with a url of at most 2048 characters and one of the five reasons, stopped_by one
// of four) and returns the oapi.AiProcess form to store; nil when the event has no process (it is optional there).
func verifyProcess(raw json.RawMessage) ([]byte, error) {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var p processIn
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("%w: process: %w", ErrVerifyInvalid, err)
	}
	bad := func(field string) error { return fmt.Errorf("%w: process.%s", ErrVerifyInvalid, field) }
	for name, v := range map[string]*int64{"steps": p.Steps, "searches": p.Searches, "sources_read": p.SourcesRead,
		"sources_used": p.SourcesUsed, "duration_ms": p.DurationMs} {
		if v == nil || *v < 0 {
			return nil, bad(name)
		}
	}
	if p.StoppedBy == nil {
		return nil, bad("stopped_by")
	}
	out := oapi.AiProcess{Steps: int(*p.Steps), Searches: int(*p.Searches), SourcesRead: int(*p.SourcesRead),
		SourcesUsed: int(*p.SourcesUsed), DurationMs: int(*p.DurationMs), StoppedBy: oapi.AiProcessStoppedBy(*p.StoppedBy)}
	switch out.StoppedBy {
	case oapi.AiProcessStoppedByFinished, oapi.AiProcessStoppedByStepLimit, oapi.AiProcessStoppedByBudget,
		oapi.AiProcessStoppedByTimeout:
	default:
		return nil, bad("stopped_by")
	}
	if p.SourcesDropped == nil || len(*p.SourcesDropped) > maxDroppedSources {
		return nil, bad("sources_dropped")
	}
	// the generated element type is anonymous: grow the nil slice instead of repeating it (one spare slot keeps an
	// empty list non-nil, so it is stored as [] and not null)
	out.SourcesDropped = slices.Grow(out.SourcesDropped, len(*p.SourcesDropped)+1)[:len(*p.SourcesDropped)]
	for i, d := range *p.SourcesDropped {
		if d.URL == nil || len([]rune(*d.URL)) > maxDroppedURL || d.Reason == nil {
			return nil, bad(fmt.Sprintf("sources_dropped[%d]", i))
		}
		reason := oapi.AiProcessSourcesDroppedReason(*d.Reason)
		switch reason {
		case oapi.Unreachable, oapi.Irrelevant, oapi.NotGrounded, oapi.Duplicate, oapi.LowQuality:
		default:
			return nil, bad(fmt.Sprintf("sources_dropped[%d].reason", i))
		}
		out.SourcesDropped[i].Url, out.SourcesDropped[i].Reason = *d.URL, reason
	}
	return json.Marshal(out)
}
