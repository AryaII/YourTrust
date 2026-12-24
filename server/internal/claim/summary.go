package claim

// summary.go: the AI summary of a claim, server side (FR-PL-3, E57, E58; CI-D-001 (5); CI-C-003 (3); CI-B-013).
//
//   - getAiSummary answers a caller who has cast a credibility vote on the claim, or its creator; anyone else gets
//     403 VOTE_REQUIRED_FOR_SUMMARY with no summary content (E58).
//   - It serves a summary only when it was made for the claim's current evidence_hash (snapshot.go). Otherwise reading
//     is what asks for one (ai.summary_requested with the current hash, through the outbox, CI-B-013 (3)) and the
//     answer is 503 AI_UNAVAILABLE with Retry-After; the client retries after that many seconds (CI-B-013 (2)).
//   - Tasks and results live in ai_summary_tasks (migration 0007, owned by this module): one row per task. The unique
//     index uq_ai_summary_tasks_live allows one task that has not failed per (claim, hash), so of many concurrent
//     readers exactly one inserts the pending row, and it writes the outbox row in the same transaction.
//   - The worker's ai-result-handler applies results (SummaryResults) on its own transaction, the one that also holds
//     the processed_events row of the event (AGENTS.md §8): only the first terminal result of a task counts; a
//     duplicate, a replay, a result of a task that already ended, and a result whose evidence_hash is no longer the
//     claim's current hash change nothing that readers see.
//
// No Redis: the store is PostgreSQL and a read costs one indexed query next to the snapshot the read computes anyway,
// so a Redis cache in front of it would save little and need its own invalidation (README).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// Names from events/topics.yaml and events/schemas/domain-events.v1.json.
const (
	TopicAITasks          = "ai.tasks"
	EventSummaryRequested = "ai.summary_requested"
	EventSummaryCompleted = "ai.summary_completed"
)

const (
	// SummaryRetryAfter is the Retry-After (seconds) of the 503 while the summary of the current hash is being made.
	// A summary is one model call: ai-service's per-call timeout is 8 s (CI-D-001 (4), YT_AI_CALL_TIMEOUT_S), and the
	// two outbox hops add about a second (the relay polls every 500 ms when idle). So a first attempt that succeeds is
	// done within about 9 s, and a client that retries after 10 s sees it.
	SummaryRetryAfter = 10
	// SummaryTaskTimeout is how long a pending task is waited for. It is longer than everything ai-service does for
	// one task (4 attempts of 8 s plus the waits of 1 s, 5 s and 30 s). After it, the next reader closes the task as
	// TIMED_OUT and asks again; a late result of that task is still used while its hash is current.
	SummaryTaskTimeout = 5 * time.Minute
	// SummaryRetryWait is how long the same evidence is not sent again after ai-service reported a retryable failure
	// (model or content source down, budget used up).
	SummaryRetryWait = 5 * time.Minute
	// SummaryFailedWait is that wait after any other failure (INVALID_OUTPUT, UNSUPPORTED_TASK, INTERNAL, or a code
	// this server does not know), so the same evidence is not sent to a failing model every few minutes.
	SummaryFailedWait = time.Hour
	// SummaryMaxChars is maxLength of summary in ai.summary_completed (characters).
	SummaryMaxChars = 2000
	// SummaryModelMaxChars is maxLength of model in ai.summary_completed (characters).
	SummaryModelMaxChars = 64
	// SummaryMaxReferences is maxItems of references in ai.summary_completed, and the largest n (CI-C-008 (9)).
	SummaryMaxReferences = 20
)

// error_code values this server writes itself on a failed row. ai-service's codes are upper case too (CI-D-001 (3));
// these three never come from it.
const (
	// CodeTimedOut: no result within SummaryTaskTimeout; a newer task may be sent. The task may still end (late).
	CodeTimedOut = "TIMED_OUT"
	// CodeStale: the result came for a hash that is no longer the claim's current one; not served.
	CodeStale = "STALE"
	// CodeSuperseded: a late result of a timed-out task for the same hash was stored first; this task's result is not
	// needed any more.
	CodeSuperseded = "SUPERSEDED"
	// CodeEmptySummary: ai.summary_completed with an empty or blank summary is treated as ai-service's INVALID_OUTPUT
	// (same code, so the same SummaryFailedWait).
	CodeEmptySummary = "INVALID_OUTPUT"
)

// retryableCodes are the error codes of ai-service that it reports with retryable=true (CI-D-001 (3)).
// INPUT_UNAVAILABLE is also sent with retryable=false when the content changed, but then the claim's hash has changed
// as well, so the wait never applies to the current hash.
var retryableCodes = map[string]bool{"MODEL_UNAVAILABLE": true, "BUDGET_EXHAUSTED": true, "INPUT_UNAVAILABLE": true}

// failureWait is how long after a failure with code the same hash is not asked for again. 0: ask at once.
func failureWait(code string) time.Duration {
	switch {
	case code == CodeTimedOut, code == CodeStale, code == CodeSuperseded:
		return 0
	case retryableCodes[code]:
		return SummaryRetryWait
	default:
		return SummaryFailedWait
	}
}

// Errors of getAiSummary. E58's wording follows PRD 13 ("返回 403，不返回任何总结内容"); E57's is the client's text.
var (
	errVoteRequiredForSummary = yterr.New(http.StatusForbidden, oapi.VOTEREQUIREDFORSUMMARY, "投票后才能查看 AI 总结")
	errSummaryUnavailable     = yterr.New(http.StatusServiceUnavailable, oapi.AIUNAVAILABLE, "AI 暂不可用")
)

// summaryUnavailable is E57's 503 with Retry-After in whole seconds (at least 1).
func summaryUnavailable(after time.Duration) *yterr.Error {
	secs := int(math.Ceil(after.Seconds()))
	if secs < 1 {
		secs = 1
	}
	return errSummaryUnavailable.WithHeader("Retry-After", strconv.Itoa(secs))
}

// Task states (ai_summary_tasks.status).
const (
	taskPending = "pending"
	taskDone    = "done"
	taskFailed  = "failed"
)

// summaryRow is the row of ai_summary_tasks that decides a read.
type summaryRow struct {
	TaskID        string
	Status        string
	Summary       *string
	Model         *string
	EvidenceCount *int32
	ErrorCode     *string
	RequestedAt   time.Time
	FinishedAt    *time.Time
	Refs          []byte // ai_summary_tasks.refs: jsonb array of SummaryReference, '[]' when none
}

// latestSummaryTask returns the row that decides a read of (claimID, hash): the one that has not failed if there is
// one (at most one, uq_ai_summary_tasks_live), else the latest failed one. ok is false when no task was ever sent.
func latestSummaryTask(ctx context.Context, q claimdb.DBTX, claimID, hash string) (r summaryRow, ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT task_id, status, summary, model, evidence_count, error_code, requested_at, finished_at,
		refs FROM ai_summary_tasks WHERE claim_id = $1 AND evidence_hash = $2
		ORDER BY (status <> 'failed') DESC, requested_at DESC, task_id DESC LIMIT 1`, claimID, hash).
		Scan(&r.TaskID, &r.Status, &r.Summary, &r.Model, &r.EvidenceCount, &r.ErrorCode, &r.RequestedAt, &r.FinishedAt,
			&r.Refs)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, false, nil
	}
	if err != nil {
		return r, false, fmt.Errorf("ai_summary_tasks: %w", err)
	}
	return r, true, nil
}

// summaryRequested is the ai.summary_requested payload (additionalProperties: false).
type summaryRequested struct {
	TaskID       string `json:"task_id"`
	ClaimID      string `json:"claim_id"`
	EvidenceHash string `json:"evidence_hash"`
}

// CanSeeSummary reports whether v may read the AI summary of a claim: the claim's creator, or a caller who has cast a
// credibility vote (FR-PL-3, CI-C-003 (3)). A like is not a vote for this rule. Guests never may.
func CanSeeSummary(v Viewer, creatorID string, mine oapi.MyVotes) bool {
	return v.LoggedIn && (v.UserID == creatorID || mine.Credibility != nil)
}

// AiSummary is getAiSummary for the logged-in caller v (FR-PL-3). The claim must be visible to v (a folded claim
// only to its creator; else 404). Every read uses one pool connection at a time; the request transaction is the last
// step and reads nothing else from the pool (AGENTS.md §8).
func (s *Service) AiSummary(ctx context.Context, v Viewer, claimID string) (oapi.AiSummary, error) {
	var out oapi.AiSummary
	e, err := s.page(ctx, claimID)
	if err != nil {
		return out, err
	}
	if e.Missing || !visible(v, string(e.Claim.Status), e.CreatorID) {
		return out, errNotFound
	}
	if v.UserID != e.CreatorID {
		mine, err := s.Votes.Mine(ctx, s.Pool, claimID, v.UserID)
		if err != nil {
			return out, err
		}
		if !CanSeeSummary(v, e.CreatorID, mine) {
			return out, errVoteRequiredForSummary
		}
	}
	snap, err := s.EvidenceSnapshot(ctx, claimID)
	if errors.Is(err, errUnknownClaim) {
		return out, errNotFound
	}
	if err != nil {
		return out, err
	}
	row, ok, err := latestSummaryTask(ctx, s.Pool, claimID, snap.EvidenceHash)
	if err != nil {
		return out, err
	}
	if ok && row.Status == taskDone {
		refs, err := apiReferences(row.Refs)
		if err != nil {
			return out, err
		}
		return oapi.AiSummary{ClaimId: claimID, Summary: deref(row.Summary), Model: deref(row.Model),
			EvidenceCount: int(deref(row.EvidenceCount)), GeneratedAt: deref(row.FinishedAt).UTC(), References: refs}, nil
	}
	if wait := waitFor(row, ok, s.Clock.Now()); wait > 0 {
		return out, summaryUnavailable(wait)
	}
	wait, err := s.requestSummary(ctx, claimID, snap.EvidenceHash)
	if err != nil {
		return out, err
	}
	return out, summaryUnavailable(wait)
}

// apiReference is the item type of oapi.AiSummary.References (an anonymous struct in the generated code).
type apiReference = struct {
	EvidenceId oapi.Ulid `json:"evidence_id"` //nolint:revive // the generated type's field name, so the types are identical
	N          int       `json:"n"`
}

// apiReferences turns the stored refs into AiSummary.references: nil, so the field is omitted, when there are none
// (every summary stored before migration 0010 has refs = '[]').
func apiReferences(raw []byte) (*[]apiReference, error) {
	var stored []SummaryReference
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &stored); err != nil {
			return nil, fmt.Errorf("ai_summary_tasks refs: %w", err)
		}
	}
	if len(stored) == 0 {
		return nil, nil
	}
	out := make([]apiReference, 0, len(stored))
	for _, r := range stored {
		out = append(out, apiReference{EvidenceId: r.EvidenceID, N: r.N})
	}
	return &out, nil
}

// waitFor decides a read whose row (ok: one exists) is not done: > 0 is the Retry-After of a 503 without a new
// request (a task in flight: SummaryRetryAfter; inside the wait after a failure: the time left); 0 means ask now.
// The time left after a failure can be up to SummaryFailedWait (1 h): it says honestly that nothing changes before
// then, and a client whose retry budget is shorter shows 「AI 暂不可用」 at once instead of retrying in vain.
func waitFor(row summaryRow, ok bool, now time.Time) time.Duration {
	if !ok {
		return 0
	}
	switch row.Status {
	case taskDone:
		return SummaryRetryAfter * time.Second // a summary is there: the next read serves it
	case taskPending:
		if now.Sub(row.RequestedAt) < SummaryTaskTimeout {
			return SummaryRetryAfter * time.Second
		}
	case taskFailed:
		if row.FinishedAt != nil {
			if left := row.FinishedAt.Add(failureWait(deref(row.ErrorCode))).Sub(now); left > 0 {
				return left
			}
		}
	}
	return 0
}

// summaryNow is the time written into ai_summary_tasks: UTC, millisecond precision (generated_at is served as is).
func summaryNow(c clock.Clock) time.Time { return c.Now().UTC().Truncate(time.Millisecond) }

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// requestSummary asks for a summary of hash in one transaction: a pending task of that hash older than
// SummaryTaskTimeout is closed as TIMED_OUT, then a new pending row is inserted unless a task that has not failed
// exists (a concurrent reader's, or a summary stored since the read); only the reader whose row was inserted writes
// the ai.summary_requested outbox row, in the same transaction, so a task row without its message never exists.
// After the lock the decision is made again on tx (review): a failure or a result that committed between the read
// and the lock is seen, so a failure's wait is never skipped. Returns the Retry-After of the 503.
func (s *Service) requestSummary(ctx context.Context, claimID, hash string) (time.Duration, error) {
	now := summaryNow(s.Clock)
	taskID := ids.NewULID()
	wait := SummaryRetryAfter * time.Second
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockClaimSummaries(ctx, tx, claimID); err != nil {
			return err
		}
		row, ok, err := latestSummaryTask(ctx, tx, claimID, hash)
		if err != nil {
			return err
		}
		if w := waitFor(row, ok, now); w > 0 {
			wait = w
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE ai_summary_tasks SET status = 'failed', error_code = $3, finished_at = $4
			WHERE claim_id = $1 AND evidence_hash = $2 AND status = 'pending' AND requested_at <= $5`,
			claimID, hash, CodeTimedOut, now, now.Add(-SummaryTaskTimeout)); err != nil {
			return fmt.Errorf("ai_summary_tasks timeout: %w", err)
		}
		tag, err := tx.Exec(ctx, `INSERT INTO ai_summary_tasks (task_id, claim_id, evidence_hash, status, requested_at)
			VALUES ($1, $2, $3, 'pending', $4)
			ON CONFLICT (claim_id, evidence_hash) WHERE status <> 'failed' DO NOTHING`, taskID, claimID, hash, now)
		if err != nil {
			return fmt.Errorf("ai_summary_tasks insert: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		_, err = s.Out.Write(ctx, tx, outbox.Event{
			Topic: TopicAITasks, EventType: EventSummaryRequested, AggregateType: "claim", AggregateID: claimID,
			PartitionKey: claimID, Payload: summaryRequested{TaskID: taskID, ClaimID: claimID, EvidenceHash: hash},
		})
		if err != nil {
			return fmt.Errorf("ai.summary_requested outbox: %w", err)
		}
		return nil
	})
	return wait, err
}

// SummaryCompleted is the ai.summary_completed payload (additionalProperties: false).
type SummaryCompleted struct {
	TaskID       string `json:"task_id"`
	ClaimID      string `json:"claim_id"`
	EvidenceHash string `json:"evidence_hash"`
	Summary      string `json:"summary"`
	Model        string `json:"model"`
	TokensIn     int64  `json:"tokens_in"`
	TokensOut    int64  `json:"tokens_out"`
	// References is optional (CI-C-008 (9)): absent means the summary has no markers. Not trusted: Completed keeps only
	// the entries that point to an active evidence item of the claim (CheckReferences).
	References []SummaryReference `json:"references,omitempty"`
}

// SummaryReference is one entry of references: the marker [N] in the summary points to evidence EvidenceID. The same
// shape is stored in ai_summary_tasks.refs.
type SummaryReference struct {
	N          int    `json:"n"`
	EvidenceID string `json:"evidence_id"`
}

// ErrInvalidResult is returned for a result payload that fails its schema; it can never be applied.
var ErrInvalidResult = errors.New("ai result payload fails the schema")

// Validate checks p against its schema in events/schemas/domain-events.v1.json.
func (p SummaryCompleted) Validate() error {
	switch {
	case !ids.ValidULID(p.TaskID), !ids.ValidULID(p.ClaimID), !evidenceHashRe.MatchString(p.EvidenceHash):
		return fmt.Errorf("%w: ids or evidence_hash", ErrInvalidResult)
	case utf8.RuneCountInString(p.Summary) > SummaryMaxChars, utf8.RuneCountInString(p.Model) > SummaryModelMaxChars:
		return fmt.Errorf("%w: summary or model too long", ErrInvalidResult)
	case !utf8.ValidString(p.Summary), !utf8.ValidString(p.Model):
		return fmt.Errorf("%w: not UTF-8", ErrInvalidResult)
	case p.TokensIn < 0, p.TokensOut < 0, p.TokensIn > math.MaxInt32, p.TokensOut > math.MaxInt32:
		return fmt.Errorf("%w: tokens out of range", ErrInvalidResult)
	case len(p.References) > SummaryMaxReferences:
		return fmt.Errorf("%w: too many references", ErrInvalidResult)
	}
	for _, r := range p.References {
		if r.N < 1 || r.N > SummaryMaxReferences || !ids.ValidULID(r.EvidenceID) {
			return fmt.Errorf("%w: reference n or evidence_id", ErrInvalidResult)
		}
	}
	return nil
}

// summaryMarker is a marker in the summary text: every [digits] counts, as in ai-service's check and on the web page.
var summaryMarker = regexp.MustCompile(`\[(\d+)\]`)

// CheckReferences returns summary and refs as they may be stored and served (CI-C-008 (9)): every marker [n] left in
// the text has exactly one entry with the same n, and every entry points to an evidence id in active and has its
// marker in the text. Dropped are the entries whose evidence is not in active (another claim's, folded, unknown), the
// entries of an n that two entries give to different evidence (ambiguous, even when only one is active), and the entries whose marker is not in the
// text. The markers without a kept entry are removed from the text, and so is a marker not written as the plain
// number ([01]). The numbers are not changed: a gap such as [1] [3] stays. The result is ordered by n.
func CheckReferences(summary string, refs []SummaryReference, active map[string]bool) (string, []SummaryReference) {
	// Ambiguity is decided on the entries as sent, before the active filter (review): if one n points to two items,
	// the sentence may mean the dropped one, so the marker is not linked to the other.
	byN := map[int]string{}
	ambiguous := map[int]bool{}
	for _, r := range refs {
		if id, ok := byN[r.N]; ok && id != r.EvidenceID {
			ambiguous[r.N] = true
		}
		byN[r.N] = r.EvidenceID
	}
	for n, id := range byN {
		if ambiguous[n] || !active[id] {
			delete(byN, n)
		}
	}
	used := map[int]bool{}
	text := summaryMarker.ReplaceAllStringFunc(summary, func(m string) string {
		digits := m[1 : len(m)-1]
		n, err := strconv.Atoi(digits)
		if err != nil || strconv.Itoa(n) != digits {
			return ""
		}
		if _, ok := byN[n]; !ok {
			return ""
		}
		used[n] = true
		return m
	})
	kept := make([]SummaryReference, 0, len(used))
	for n := range used {
		kept = append(kept, SummaryReference{N: n, EvidenceID: byN[n]})
	}
	slices.SortFunc(kept, func(a, b SummaryReference) int { return a.N - b.N })
	return text, kept
}

// ValidateFailure checks the fields of an ai.task_failed payload that SummaryResults.Failed stores.
func ValidateFailure(taskID, errorCode string) error {
	// error_code: maxLength 64, no minLength in the schema, so an empty code is a valid failure.
	if !ids.ValidULID(taskID) || !utf8.ValidString(errorCode) || utf8.RuneCountInString(errorCode) > 64 {
		return fmt.Errorf("%w: task_id or error_code", ErrInvalidResult)
	}
	return nil
}

// Outcomes of applying a result (logged by the worker; only Applied changes what readers see).
const (
	ResultApplied   = "applied"   // stored; served while the claim's hash stays the same
	ResultStale     = "stale"     // the hash is no longer current (or the echo differs): not stored, the next reader asks again
	ResultDuplicate = "duplicate" // the task already had its terminal result, or the hash already has a summary
	ResultUnknown   = "unknown"   // no such task was sent by this server for this claim
	ResultFailed    = "failed"    // ai.task_failed recorded
)

// SummaryResults applies ai.results for summaries (the worker's ai-result-handler group) on the caller's transaction,
// which also holds the event's processed_events row. It reads nothing from the pool.
type SummaryResults struct {
	Clock clock.Clock
}

// lockClaimSummaries serialises every write to one claim's ai_summary_tasks rows on tx (released at commit): the
// request path, Completed and Failed. Without it, the late result of a timed-out task and the result of the newer
// task of the same hash, applied at once, could both pass their checks and the second would hit
// uq_ai_summary_tasks_live (found by TestFR_PL_3_ConcurrentResults_Integration); a reader's uncommitted pending row
// could do the same to a late result. Two-key form, so it never meets the one-key lock of the outbox relay; a hash
// collision with another claim only makes two writers wait for each other.
func lockClaimSummaries(ctx context.Context, tx pgx.Tx, claimID string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('ai_summary_tasks'), hashtext($1))`, claimID); err != nil {
		return fmt.Errorf("ai_summary_tasks lock: %w", err)
	}
	return nil
}

// summaryTaskRow is a task row as a result handler locks it.
type summaryTaskRow struct {
	ClaimID, Hash, Status string
	ErrorCode             *string
}

func lockSummaryTask(ctx context.Context, tx pgx.Tx, taskID string) (r summaryTaskRow, ok bool, err error) {
	err = tx.QueryRow(ctx, `SELECT claim_id, evidence_hash, status, error_code FROM ai_summary_tasks
		WHERE task_id = $1 FOR UPDATE`, taskID).Scan(&r.ClaimID, &r.Hash, &r.Status, &r.ErrorCode)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, false, nil
	}
	if err != nil {
		return r, false, fmt.Errorf("ai_summary_tasks lock: %w", err)
	}
	return r, true, nil
}

// open reports whether the task has no terminal result yet: pending, or closed by this server's timeout only.
func (r summaryTaskRow) open() bool {
	return r.Status == taskPending || (r.Status == taskFailed && deref(r.ErrorCode) == CodeTimedOut)
}

// Completed applies one ai.summary_completed on tx. Stored only when the task was sent for this claim, has no
// terminal result yet, and p's hash is both the task's and the claim's current hash. A task that timed out is still
// stored then (a backlog longer than SummaryTaskTimeout must not drop every result) unless a summary of that hash
// already exists; the newer pending task of the same hash is then closed as SUPERSEDED.
func (r *SummaryResults) Completed(ctx context.Context, tx pgx.Tx, p SummaryCompleted) (string, error) {
	if err := p.Validate(); err != nil {
		return "", err
	}
	if err := lockClaimSummaries(ctx, tx, p.ClaimID); err != nil {
		return "", err
	}
	t, ok, err := lockSummaryTask(ctx, tx, p.TaskID)
	if err != nil {
		return "", err
	}
	if !ok || t.ClaimID != p.ClaimID {
		return ResultUnknown, nil
	}
	if !t.open() {
		return ResultDuplicate, nil
	}
	now := summaryNow(r.Clock)
	if strings.TrimSpace(p.Summary) == "" {
		// CI-B-014 (decided): summary has minLength 1, and a blank one is no better. It is never stored as done: it ends
		// the task as INVALID_OUTPUT, so the same evidence waits SummaryFailedWait like any other unusable answer.
		if _, err := tx.Exec(ctx, `UPDATE ai_summary_tasks SET status = 'failed', error_code = $2, finished_at = $3,
			tokens_in = $4, tokens_out = $5 WHERE task_id = $1`, p.TaskID, CodeEmptySummary, now, p.TokensIn, p.TokensOut); err != nil {
			return "", fmt.Errorf("ai_summary_tasks empty: %w", err)
		}
		return ResultFailed, nil
	}
	snap, err := SnapshotOn(ctx, tx, p.ClaimID)
	if err != nil {
		return "", err // errUnknownClaim cannot happen: the task row references the claim
	}
	if p.EvidenceHash != t.Hash || p.EvidenceHash != snap.EvidenceHash {
		if _, err := tx.Exec(ctx, `UPDATE ai_summary_tasks SET status = 'failed', error_code = $2, finished_at = $3,
			tokens_in = $4, tokens_out = $5 WHERE task_id = $1`, p.TaskID, CodeStale, now, p.TokensIn, p.TokensOut); err != nil {
			return "", fmt.Errorf("ai_summary_tasks stale: %w", err)
		}
		return ResultStale, nil
	}
	// CI-C-008 (9): the references are checked against the claim's active evidence in PostgreSQL (the snapshot just read
	// on tx, whose hash is the task's), never trusted from the event.
	active := make(map[string]bool, len(snap.Items))
	for _, it := range snap.Items {
		active[it.EvidenceID] = true
	}
	text, refs := CheckReferences(p.Summary, p.References, active)
	if strings.TrimSpace(text) == "" {
		// Nothing but markers, all dropped: nothing to serve, the same end as an empty summary (CI-B-014).
		if _, err := tx.Exec(ctx, `UPDATE ai_summary_tasks SET status = 'failed', error_code = $2, finished_at = $3,
			tokens_in = $4, tokens_out = $5 WHERE task_id = $1`, p.TaskID, CodeEmptySummary, now, p.TokensIn, p.TokensOut); err != nil {
			return "", fmt.Errorf("ai_summary_tasks empty: %w", err)
		}
		return ResultFailed, nil
	}
	refsJSON, err := json.Marshal(refs)
	if err != nil {
		return "", fmt.Errorf("ai_summary_tasks refs: %w", err)
	}
	if t.Status == taskFailed { // timed out: the live task of this hash, if any, is another one
		var done bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ai_summary_tasks
			WHERE claim_id = $1 AND evidence_hash = $2 AND status = 'done')`, p.ClaimID, p.EvidenceHash).Scan(&done); err != nil {
			return "", fmt.Errorf("ai_summary_tasks done: %w", err)
		}
		if done {
			return ResultDuplicate, nil
		}
		if _, err := tx.Exec(ctx, `UPDATE ai_summary_tasks SET status = 'failed', error_code = $3, finished_at = $4
			WHERE claim_id = $1 AND evidence_hash = $2 AND status = 'pending'`,
			p.ClaimID, p.EvidenceHash, CodeSuperseded, now); err != nil {
			return "", fmt.Errorf("ai_summary_tasks supersede: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE ai_summary_tasks SET status = 'done', summary = $2, model = $3, evidence_count = $4,
		tokens_in = $5, tokens_out = $6, error_code = NULL, finished_at = $7, refs = $8 WHERE task_id = $1`,
		p.TaskID, text, p.Model, len(snap.Items), p.TokensIn, p.TokensOut, now, string(refsJSON)); err != nil {
		return "", fmt.Errorf("ai_summary_tasks done: %w", err)
	}
	return ResultApplied, nil
}

// Failed applies one ai.task_failed with task=summary on tx: a task with no terminal result yet ends as failed with
// errorCode, so readers get 503 without a new request for the same hash for failureWait(errorCode). A task id this
// server never sent is unknown; a second terminal result is duplicate.
func (r *SummaryResults) Failed(ctx context.Context, tx pgx.Tx, taskID, errorCode string) (string, error) {
	if err := ValidateFailure(taskID, errorCode); err != nil {
		return "", err
	}
	// ai.task_failed carries no claim id: find it first, then lock as Completed does.
	var claimID string
	err := tx.QueryRow(ctx, `SELECT claim_id FROM ai_summary_tasks WHERE task_id = $1`, taskID).Scan(&claimID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ResultUnknown, nil
	}
	if err != nil {
		return "", fmt.Errorf("ai_summary_tasks claim: %w", err)
	}
	if err := lockClaimSummaries(ctx, tx, claimID); err != nil {
		return "", err
	}
	t, ok, err := lockSummaryTask(ctx, tx, taskID)
	if err != nil {
		return "", err
	}
	if !ok {
		return ResultUnknown, nil
	}
	if !t.open() {
		return ResultDuplicate, nil
	}
	if _, err := tx.Exec(ctx, `UPDATE ai_summary_tasks SET status = 'failed', error_code = $2, finished_at = $3
		WHERE task_id = $1`, taskID, errorCode, summaryNow(r.Clock)); err != nil {
		return "", fmt.Errorf("ai_summary_tasks failed: %w", err)
	}
	return ResultFailed, nil
}
