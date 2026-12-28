package bounty

// verify.go: the bounty module's half of FR-BT-11 (UTrust AI as the taker of a mode=ai bounty; docs/state-machines.md
// §1 "AI bounties", rows B3b and B8b). The ai-task-dispatcher and the ai-result-handler in cmd/worker (agent D, a3)
// call these. AI output is advice: ai-service only reports what it found; whether the bounty is taken, submitted or
// refunded is decided here (AGENTS.md §8).
//
//   - ai.verify_requested written → RecordVerifyTask (api.go): the task is recorded on the bounty
//     (bounties.ai_verify_task_id, migration 0017); each attempt overwrites it (CI-A-028 (1));
//   - ai.verify_completed status=ok → ApplyVerifyResult: B2 (take as the AI user, only while open) and B5 (submit the
//     event's evidence) in one transaction, the event's process stored in bounty_submissions.ai_process; evidence
//     that is empty or breaks the submission rules, or a process against the schema, is B3b instead (CI-A-028 (5),
//     CI-A-030 (3));
//   - ai.verify_completed status=failed, or the ai.task_failed of a verify task → FailVerifyTask: B3b (open or
//     in_progress → refunded, P-REFUND, ai_failed).
//
// Both find the bounty by task_id: only the task recorded on the bounty now is applied; any other task_id is ignored
// and nothing is written (CI-A-028 (1)(6)). Applying a task clears the column in the same transaction, so a
// redelivery of the same result (another event_id) finds no bounty, also after B7 has put the bounty back in
// in_progress and before the dispatcher records the next attempt (CI-A-030 (1)). The caller's processed_events row on
// the event_id is the first line of defence; the column is the second.
//
// The pre-check of the AI's submission, B7 (back to in_progress for the next attempt) and B8b (third return →
// refunded) are in precheck.go; a verifier that never answers is ended by B3 or B6 at the deadline.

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
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Limits of ai.verify_completed.payload.process (events/schemas/domain-events.v1.json, api/openapi.yaml AiProcess).
const (
	maxDroppedSources = 20
	maxDroppedURL     = 2048
)

var (
	// ErrVerifyMismatch: a malformed id, a result whose bounty_id is not the bounty its task is recorded on, or a task
	// recorded on a mode=human bounty. It can never apply; the consumer skips it (kafka.Permanent).
	ErrVerifyMismatch = errors.New("verify result does not match an AI bounty")
	// ErrVerifyInvalid: the evidence or the process of an ok result breaks the rules (verifyEvidenceRefs,
	// verifyProcess). ApplyVerifyResult never returns it: on the current task it is B3b (CI-A-028 (5), CI-A-030 (3)).
	ErrVerifyInvalid = errors.New("verify result invalid")
)

// Why a verify result changed nothing (VerifyApplied.Ignored).
const (
	VerifyNotCurrent     = "not_current"     // no bounty has this task as its current verify task (CI-A-028 (1))
	VerifyStale          = "stale"           // the bounty no longer waits for the verifier
	VerifyDeadlinePassed = "deadline_passed" // B2 needs now < deadline, B5 now ≤ deadline; B3 or B6 refunds it
	VerifyTakerExcluded  = "taker_excluded"  // the AI user is in excluded_taker_ids (cannot happen: B8b replaces B8)
)

// VerifyEvidence is one evidence item of ai.verify_completed.payload.evidence.
type VerifyEvidence struct {
	Stance    string // support or refute
	Body      string // plain text, may quote web pages: never logged
	SourceURL string
}

// VerifyResult is an ai.verify_completed with status=ok.
type VerifyResult struct {
	TaskID string
	// BountyID is payload.bounty_id. The bounty is found by TaskID; a non-empty BountyID must name the same bounty,
	// else ErrVerifyMismatch.
	BountyID string
	// AIUserID is the id of UTrust AI, 0000000000000000000000YTA1 (migration 0017, docs/conventions.md §1). The caller
	// passes it (bounty never reads the users table, AGENTS.md §3) and must pass that user only: this function trusts
	// it.
	AIUserID string
	Evidence []VerifyEvidence
	// Process is payload.process as received (raw JSON), or nil when the event has none. Validated against the
	// schema; stored in bounty_submissions.ai_process.
	Process json.RawMessage
}

// VerifyApplied says what a verify result did: Rule is "B2+B5", "B5" or "B3b", or "" when it was ignored, with the
// reason in Ignored. SubmissionID is set by B5. BountyID is empty when no bounty has the task.
type VerifyApplied struct {
	Rule         string
	BountyID     string
	SubmissionID string
	Ignored      string
}

// VerifyConfig is the snapshot of config_params that one verify result uses (the submission limit). E51 does not
// apply to the AI taker (CI-A-028 (2)), so the take parameters are not read.
type VerifyConfig struct {
	submit SubmitConfig
}

// VerifyConfig reads the parameters of ApplyVerifyResult. Call it BEFORE opening the transaction (AGENTS.md §8:
// params.Reader may query the pool on a cache miss).
func (s *Service) VerifyConfig(ctx context.Context) (VerifyConfig, error) {
	sc, err := s.SubmitConfig(ctx)
	if err != nil {
		return VerifyConfig{}, err
	}
	return VerifyConfig{submit: sc}, nil
}

// ApplyVerifyResult applies an ai.verify_completed with status=ok on tx (FR-BT-11). cfg must have been read before tx
// opened (VerifyConfig). In order:
//
//  1. validate the ids (malformed → ErrVerifyMismatch);
//  2. lock the bounty whose current verify task is TaskID; none → ignored (not_current); a mode=human bounty or
//     another BountyID → ErrVerifyMismatch;
//  3. not open, and not in_progress with the AI as taker → ignored (stale);
//  4. a process that breaks the event schema (CI-A-030 (3)), or evidence empty or breaking the submission rules
//     (E52: 1–10 items, each with stance, a 1–1000 character body and an http(s) source_url; CI-A-028 (5)) → B3b, as
//     FailVerifyTask;
//  5. open: B2 as the AI user with the guards of docs/state-machines.md B2 in the contract's order (deadline, E59 as
//     ErrVerifyMismatch, excluded; neither E50 nor E51 applies to the AI, CI-A-028 (2)); a refused guard → ignored,
//     nothing written. in_progress with the AI as taker (the next attempt after B7): no take;
//  6. B5 with the guards of Submit (now ≤ deadline, submission_count < bounty.max_submissions; refused → ignored),
//     the bounty_submissions row, bounty.submitted (the dispatcher turns it into ai.precheck_requested), process in
//     ai_process, and the task cleared from the bounty.
//
// Steps 4 to 6 commit together or not at all; nothing here takes a second pool connection.
func (s *Service) ApplyVerifyResult(ctx context.Context, tx pgx.Tx, cfg VerifyConfig, r VerifyResult, now time.Time) (VerifyApplied, error) {
	if !ids.ValidULID(r.TaskID) || !ids.ValidULID(r.AIUserID) || (r.BountyID != "" && !ids.ValidULID(r.BountyID)) {
		return VerifyApplied{}, fmt.Errorf("%w: malformed id", ErrVerifyMismatch)
	}

	b, found, err := lockVerifyTask(ctx, tx, r.TaskID)
	if err != nil {
		return VerifyApplied{}, err
	}
	if !found {
		return VerifyApplied{Ignored: VerifyNotCurrent}, nil
	}
	if r.BountyID != "" && r.BountyID != b.ID {
		return VerifyApplied{}, fmt.Errorf("%w: the task is recorded on another bounty", ErrVerifyMismatch)
	}
	out := VerifyApplied{BountyID: b.ID}
	open := Status(b.Status) == StatusOpen
	if !open && (Status(b.Status) != StatusInProgress || b.TakerID == nil || *b.TakerID != r.AIUserID) {
		out.Ignored = VerifyStale
		return out, nil
	}

	process, err := verifyProcess(r.Process)
	var refs []byte
	if err == nil {
		refs, err = verifyEvidenceRefs(r.Evidence)
	}
	if errors.Is(err, ErrVerifyInvalid) {
		// the verifier delivered nothing usable (evidence or process against the rules): refund now instead of
		// freezing the reward until the deadline (CI-A-028 (5), CI-A-030 (3))
		return s.failVerifyLocked(ctx, tx, b, r.TaskID, now)
	}
	if err != nil {
		return VerifyApplied{}, err
	}

	rule := "B5"
	if open {
		if why, err := verifyTakeAllowed(b, r.AIUserID, now); err != nil || why != "" {
			out.Ignored = why
			return out, err
		}
		if b, err = s.ApplyWith(ctx, tx, b, TrigTake, &r.AIUserID, now, Effects{}); err != nil {
			return VerifyApplied{}, err
		}
		rule = "B2+B5"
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
	_, sub, err := s.submitLocked(ctx, tx, b, r.AIUserID, refs, nil, now, Effects{})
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
	if err := clearVerifyTask(ctx, tx, b.ID, r.TaskID); err != nil {
		return VerifyApplied{}, err
	}
	out.Rule, out.SubmissionID = rule, sub.ID
	return out, nil
}

// FailVerifyTask applies, on tx, an ai.verify_completed with status=failed or the ai.task_failed of a verify task:
// B3b (open or in_progress → refunded, P-REFUND, fee kept, reason ai_failed) on the bounty whose current verify task
// is taskID (CI-A-028 (1)). A malformed id or a task recorded on a mode=human bounty → ErrVerifyMismatch; no bounty
// has the task → ignored (not_current: an older attempt, a task already applied, or not a verify task); a bounty in
// any other state → ignored (stale).
func (s *Service) FailVerifyTask(ctx context.Context, tx pgx.Tx, taskID string, now time.Time) (VerifyApplied, error) {
	if !ids.ValidULID(taskID) {
		return VerifyApplied{}, fmt.Errorf("%w: malformed id", ErrVerifyMismatch)
	}
	b, found, err := lockVerifyTask(ctx, tx, taskID)
	if err != nil {
		return VerifyApplied{}, err
	}
	if !found {
		return VerifyApplied{Ignored: VerifyNotCurrent}, nil
	}
	return s.failVerifyLocked(ctx, tx, b, taskID, now)
}

// failVerifyLocked is B3b on b (locked by lockVerifyTask) and clears its task. Any state but open and in_progress →
// ignored (stale), nothing written.
func (s *Service) failVerifyLocked(ctx context.Context, tx pgx.Tx, b bountydb.Bounty, taskID string, now time.Time) (VerifyApplied, error) {
	out := VerifyApplied{BountyID: b.ID}
	if st := Status(b.Status); st != StatusOpen && st != StatusInProgress {
		out.Ignored = VerifyStale
		return out, nil
	}
	if _, err := s.ApplyWith(ctx, tx, b, TrigAIFailed, nil, now, Effects{}); err != nil {
		return VerifyApplied{}, err
	}
	if err := clearVerifyTask(ctx, tx, b.ID, taskID); err != nil {
		return VerifyApplied{}, err
	}
	out.Rule = "B3b"
	return out, nil
}

// lockVerifyTask locks the bounty whose current verify task is taskID (uq_bounties_ai_verify_task); found is false
// when there is none. RecordVerifyTask records tasks on AI bounties only: a mode=human bounty is ErrVerifyMismatch.
func lockVerifyTask(ctx context.Context, tx pgx.Tx, taskID string) (bountydb.Bounty, bool, error) {
	b, err := bountydb.New(tx).LockBountyByVerifyTask(ctx, &taskID)
	if errors.Is(err, pgx.ErrNoRows) {
		return bountydb.Bounty{}, false, nil
	}
	if err != nil {
		return bountydb.Bounty{}, false, fmt.Errorf("lock bounty of verify task: %w", err)
	}
	if b.Mode != ModeAI {
		return bountydb.Bounty{}, false, fmt.Errorf("%w: mode %s", ErrVerifyMismatch, b.Mode)
	}
	return b, true, nil
}

// clearVerifyTask removes taskID from bountyID, in the transaction that applied it.
func clearVerifyTask(ctx context.Context, tx pgx.Tx, bountyID, taskID string) error {
	n, err := bountydb.New(tx).ClearVerifyTask(ctx, bountydb.ClearVerifyTaskParams{ID: bountyID, TaskID: &taskID})
	if err != nil {
		return fmt.Errorf("clear verify task: %w", err)
	}
	if n != 1 {
		return fmt.Errorf("clear verify task of %s: %d rows updated", bountyID, n)
	}
	return nil
}

// verifyTakeAllowed checks the B2 guards for the AI user on the locked open bounty b, in the contract's order. A
// refusal is returned as an ignore reason (nothing written); E59 (the AI as poster) is ErrVerifyMismatch. E50 and
// E51 do not apply to a kind=ai taker (CI-A-028 (2)), so no per-taker lock is taken.
func verifyTakeAllowed(b bountydb.Bounty, aiUserID string, now time.Time) (string, error) {
	if !now.Before(b.Deadline) {
		return VerifyDeadlinePassed, nil
	}
	if b.PosterID == aiUserID {
		return "", fmt.Errorf("%w: the AI user is the poster", ErrVerifyMismatch)
	}
	if slices.Contains(b.ExcludedTakerIds, aiUserID) {
		return VerifyTakerExcluded, nil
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
	// SourcesDroppedTotal is optional (CI-C-018): raw, so that an explicit null (not allowed) differs from absent.
	SourcesDroppedTotal json.RawMessage `json:"sources_dropped_total"`
}

type droppedIn struct {
	URL    *string `json:"url"`
	Reason *string `json:"reason"`
}

// verifyProcess validates payload.process against the event schema (every field required but sources_dropped_total,
// no other field, counts ≥ 0, at most 20 dropped sources with a url of at most 2048 characters and one of the five
// reasons, stopped_by one of four, and sources_dropped_total when present an integer of at least the length of the
// list, CI-C-018) and returns the oapi.AiProcess form to store; nil when the event has no process (it is optional
// there).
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
	if p.SourcesDroppedTotal != nil { // absent = the length of the list; stored only when sent
		var total int64
		if err := json.Unmarshal(p.SourcesDroppedTotal, &total); err != nil ||
			string(bytes.TrimSpace(p.SourcesDroppedTotal)) == "null" || total < int64(len(out.SourcesDropped)) {
			return nil, bad("sources_dropped_total")
		}
		t := int(total)
		out.SourcesDroppedTotal = &t
	}
	return json.Marshal(out)
}
