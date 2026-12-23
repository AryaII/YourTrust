package claim

// summary.go: the AI summary of a claim, server side (FR-PL-3, E57, E58; CI-D-001 (5); CI-C-003 (3)).
//
//   - getAiSummary answers a caller who has cast a credibility vote on the claim, or its creator; anyone else gets
//     403 VOTE_REQUIRED_FOR_SUMMARY with no summary content (E58).
//   - It serves a stored summary only when it was made for the claim's current evidence_hash (snapshot.go). Otherwise
//     it asks for one (ai.summary_requested with the current hash, through the outbox) and answers 503 AI_UNAVAILABLE
//     with Retry-After; the client shows 「AI 暂不可用」 and the rest of the page works (E57).
//   - At most one summary task per claim is in flight (one Redis record per claim, set atomically), so concurrent
//     readers ask once. A task that failed is not asked again for the same hash until its record expires.
//   - The worker's ai-result-handler applies results (SummaryResults): only the first terminal result of the task
//     that is in flight counts (completed or failed); a duplicate, a replay, a result of an older task, and a result
//     whose evidence_hash is no longer the claim's current hash are ignored.
//
// Storage is a stand-in (CI-B-013): the contract has no table for summaries or summary tasks, so both live in Redis
// with a TTL. The architecture classes AI summaries as weakly consistent and recomputable ("任务可丢、可重跑"): losing
// Redis loses only summaries, which are asked for again. No point, vote or state ever depends on them.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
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
	// SummaryTTL is the life of a stored summary (±10%). A summary of an older hash is never served, so the TTL only
	// bounds memory; an expired summary is asked for again on the next read.
	SummaryTTL = 7 * 24 * time.Hour
	// SummaryTaskTTL is the life of the in-flight record of a summary task: longer than ai-service's retries
	// (1 s, 5 s, 30 s with an 8 s call timeout, CI-D-001 (4)). A task that never answers blocks a new request for at most
	// this long; a late answer after it is ignored.
	SummaryTaskTTL = 5 * time.Minute
	// SummaryFailedTTL is how long a task that failed with retryable=false (INVALID_OUTPUT, ...) keeps its record, so
	// the same evidence is not sent to the model again every SummaryTaskTTL.
	SummaryFailedTTL = time.Hour
	// summaryRetryAfter is the Retry-After (seconds) of the 503 while a summary is being made.
	summaryRetryAfter = 10
	// summaryRedisTimeout bounds every Redis call of the summary path (boundedRedis).
	summaryRedisTimeout = 200 * time.Millisecond
	// SummaryMaxChars is maxLength of summary in ai.summary_completed (characters).
	SummaryMaxChars = 2000
	// SummaryModelMaxChars is maxLength of model in ai.summary_completed (characters).
	SummaryModelMaxChars = 64
)

// Errors of getAiSummary. E58's wording follows PRD 13 ("返回 403，不返回任何总结内容"); E57's is the client's text.
var (
	errVoteRequiredForSummary = yterr.New(http.StatusForbidden, oapi.VOTEREQUIREDFORSUMMARY, "投票后才能查看 AI 总结")
	errSummaryUnavailable     = yterr.New(http.StatusServiceUnavailable, oapi.AIUNAVAILABLE, "AI 暂不可用").
					WithHeader("Retry-After", strconv.Itoa(summaryRetryAfter))
)

// Task states of the in-flight record.
const (
	taskPending = "pending" // sent, no terminal result yet
	taskDone    = "done"    // completed and stored
	taskStale   = "stale"   // completed, but for a hash that is no longer current: not stored
	taskFailed  = "failed"  // ai.task_failed
)

// summaryTask is the in-flight record of a claim's latest summary task (yt:ai:summary:task:<claim_id>).
type summaryTask struct {
	TaskID       string    `json:"task_id"`
	EvidenceHash string    `json:"evidence_hash"`
	RequestedAt  time.Time `json:"requested_at"`
	State        string    `json:"state"`
	ErrorCode    string    `json:"error_code,omitempty"`
}

// storedSummary is a summary as stored (yt:ai:summary:<claim_id>).
type storedSummary struct {
	TaskID        string    `json:"task_id"`
	EvidenceHash  string    `json:"evidence_hash"`
	Summary       string    `json:"summary"`
	Model         string    `json:"model"`
	EvidenceCount int       `json:"evidence_count"`
	GeneratedAt   time.Time `json:"generated_at"`
}

// SummaryKey is the Redis key of the stored summary of claimID (yt:ai:summary:<claim_id>).
func SummaryKey(n ns.NS, claimID string) string { return n.RedisKey("ai", "summary", claimID) }

// SummaryTaskKey is the Redis key of the in-flight summary task of claimID (yt:ai:summary:task:<claim_id>).
func SummaryTaskKey(n ns.NS, claimID string) string {
	return n.RedisKey("ai", "summary", "task", claimID)
}

// SummaryTaskClaimKey maps a summary task id to its claim (yt:ai:task:<task_id>): ai.task_failed carries only the
// task id (aggregate ai_task, CI-D-001 (5)). Its value is the claim id, followed by ":ended" once the task had its
// terminal result; it lives SummaryTTL, so a late result of an ended task is recognised long after the in-flight
// record expired.
func SummaryTaskClaimKey(n ns.NS, taskID string) string { return n.RedisKey("ai", "task", taskID) }

// reserveTaskScript sets the in-flight record of a claim to a new task unless a task is still pending, or the last
// task (whatever its end) was for the same hash. Returns nil when reserved, else the record that stays.
// KEYS[1] task record, KEYS[2] task→claim key; ARGV[1] new record JSON, ARGV[2] claim id, ARGV[3] record TTL ms,
// ARGV[4] current hash, ARGV[5] task→claim TTL ms.
//
// Known cost (review): a reader that computed an older hash just before a newer task ended can replace that record
// with a task for its older hash: one extra model call, whose result is then stale and never served.
var reserveTaskScript = goredis.NewScript(`
local cur = redis.call('GET', KEYS[1])
if cur then
  local t = cjson.decode(cur)
  if t.state == 'pending' or t.evidence_hash == ARGV[4] then return cur end
end
redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[3])
redis.call('SET', KEYS[2], ARGV[2], 'PX', ARGV[5])
return false
`)

// releaseTaskScript deletes the in-flight record only while it still names ARGV[1] (the outbox write failed).
var releaseTaskScript = goredis.NewScript(`
local cur = redis.call('GET', KEYS[1])
if cur and cjson.decode(cur).task_id == ARGV[1] then redis.call('DEL', KEYS[1], KEYS[2]) end
return 0
`)

// completeTaskScript applies ai.summary_completed. KEYS[1] task record, KEYS[2] summary, KEYS[3] task→claim key;
// ARGV[1] task id, ARGV[2] echoed hash, ARGV[3] current hash, ARGV[4] summary JSON, ARGV[5] summary TTL ms,
// ARGV[6] claim id.
// Returns unknown, duplicate (the task already ended, or a summary of the current hash is already stored), stale or
// applied.
//
// A task that is not the claim's pending one (its record expired under a backlog, or a newer task replaced it) is
// late, not wrong: its result is still stored when the server sent that task for this claim (the task→claim key) and
// it never ended, its hash is the claim's current hash and no summary of that hash exists yet. Otherwise a backlog longer than SummaryTaskTTL would drop every result (review).
var completeTaskScript = goredis.NewScript(`
local function ended()
  local c = redis.call('GET', KEYS[3])
  if c and string.sub(c, -6) ~= ':ended' then redis.call('SET', KEYS[3], c .. ':ended', 'KEEPTTL') end
end
local function late()
  local c = redis.call('GET', KEYS[3])
  if not c then return 'unknown' end
  if string.sub(c, -6) == ':ended' then return 'duplicate' end
  if c ~= ARGV[6] or ARGV[2] ~= ARGV[3] then return 'unknown' end
  local s = redis.call('GET', KEYS[2])
  if s and cjson.decode(s).evidence_hash == ARGV[3] then return 'duplicate' end
  redis.call('SET', KEYS[2], ARGV[4], 'PX', ARGV[5])
  ended()
  return 'applied'
end
local cur = redis.call('GET', KEYS[1])
if not cur then return late() end
local t = cjson.decode(cur)
if t.task_id ~= ARGV[1] then return late() end
if t.state ~= 'pending' then return 'duplicate' end
ended()
if t.evidence_hash ~= ARGV[2] or ARGV[2] ~= ARGV[3] then
  t.state = 'stale'
  redis.call('SET', KEYS[1], cjson.encode(t), 'KEEPTTL')
  return 'stale'
end
t.state = 'done'
redis.call('SET', KEYS[1], cjson.encode(t), 'KEEPTTL')
redis.call('SET', KEYS[2], ARGV[4], 'PX', ARGV[5])
return 'applied'
`)

// failTaskScript applies ai.task_failed. KEYS[1] task record, KEYS[2] task→claim key; ARGV[1] task id, ARGV[2] error
// code, ARGV[3] new record TTL ms (0 = keep). Returns unknown, duplicate or failed. The task is marked ended either
// way, so a later ai.summary_completed of it is never applied (one terminal result per task_id).
var failTaskScript = goredis.NewScript(`
local c = redis.call('GET', KEYS[2])
if c and string.sub(c, -6) == ':ended' then return 'duplicate' end
if c then redis.call('SET', KEYS[2], c .. ':ended', 'KEEPTTL') end
local cur = redis.call('GET', KEYS[1])
if not cur then return 'unknown' end
local t = cjson.decode(cur)
if t.task_id ~= ARGV[1] then return 'unknown' end
if t.state ~= 'pending' then return 'duplicate' end
t.state = 'failed'
t.error_code = ARGV[2]
redis.call('SET', KEYS[1], cjson.encode(t), 'KEEPTTL')
if tonumber(ARGV[3]) > 0 then redis.call('PEXPIRE', KEYS[1], ARGV[3]) end
return 'failed'
`)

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
// only to its creator; else 404). No PostgreSQL transaction is open while Redis is called, and the outbox write is
// its own transaction.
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
	if s.Redis == nil {
		return out, errSummaryUnavailable
	}
	snap, err := s.EvidenceSnapshot(ctx, claimID)
	if errors.Is(err, errUnknownClaim) {
		return out, errNotFound
	}
	if err != nil {
		return out, err
	}
	var raw string
	err = boundedRedis(ctx, summaryRedisTimeout, func(ctx context.Context) error {
		var err error
		raw, err = s.Redis.Get(ctx, SummaryKey(s.NS, claimID)).Result()
		return err
	})
	if err != nil && !errors.Is(err, goredis.Nil) {
		s.warn(ctx, "ai summary store unavailable", err)
		return out, errSummaryUnavailable.Wrap(err)
	}
	if err == nil {
		var st storedSummary
		if json.Unmarshal([]byte(raw), &st) == nil && st.EvidenceHash == snap.EvidenceHash {
			return oapi.AiSummary{ClaimId: claimID, Summary: st.Summary, Model: st.Model,
				EvidenceCount: st.EvidenceCount, GeneratedAt: st.GeneratedAt}, nil
		}
	}
	if err := s.requestSummary(ctx, claimID, snap.EvidenceHash); err != nil {
		s.warn(ctx, "ai summary request failed", err)
		return out, errSummaryUnavailable.Wrap(err)
	}
	return out, errSummaryUnavailable
}

// requestSummary asks for a summary of hash unless a task is in flight or the last task was for the same hash. The
// in-flight record is set first (atomically, so one of many concurrent readers wins), then the task's outbox row is
// written; if that write fails the record is removed again so the next reader can retry.
func (s *Service) requestSummary(ctx context.Context, claimID, hash string) error {
	taskID := ids.NewULID()
	rec, err := json.Marshal(summaryTask{TaskID: taskID, EvidenceHash: hash, RequestedAt: s.Clock.Now().UTC(), State: taskPending})
	if err != nil {
		return err
	}
	keys := []string{SummaryTaskKey(s.NS, claimID), SummaryTaskClaimKey(s.NS, taskID)}
	reserved := false
	err = boundedRedis(ctx, summaryRedisTimeout, func(ctx context.Context) error {
		err := reserveTaskScript.Run(ctx, s.Redis, keys, rec, claimID, jitter(SummaryTaskTTL).Milliseconds(), hash,
			jitter(SummaryTTL).Milliseconds()).Err()
		if errors.Is(err, goredis.Nil) {
			reserved = true
			return nil
		}
		return err
	})
	if err != nil || !reserved {
		return err
	}
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := s.Out.Write(ctx, tx, outbox.Event{
			Topic: TopicAITasks, EventType: EventSummaryRequested, AggregateType: "claim", AggregateID: claimID,
			PartitionKey: claimID, Payload: summaryRequested{TaskID: taskID, ClaimID: claimID, EvidenceHash: hash},
		})
		return err
	})
	if err != nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), summaryRedisTimeout)
		defer cancel()
		if rerr := releaseTaskScript.Run(rctx, s.Redis, keys, taskID).Err(); rerr != nil {
			s.warn(ctx, "ai summary: release of an unsent task failed (it expires)", rerr)
		}
		return fmt.Errorf("ai.summary_requested outbox: %w", err)
	}
	return nil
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
	case p.TokensIn < 0, p.TokensOut < 0:
		return fmt.Errorf("%w: negative tokens", ErrInvalidResult)
	}
	return nil
}

// Outcomes of applying a result (logged by the worker; only Applied changes what readers see).
const (
	ResultApplied   = "applied"   // stored; served while the claim's hash stays the same
	ResultStale     = "stale"     // the task's hash is no longer current: not stored, the next reader asks again
	ResultDuplicate = "duplicate" // the task already had its terminal result
	ResultUnknown   = "unknown"   // no such task in flight (expired, replaced, or an unknown claim)
	ResultFailed    = "failed"    // ai.task_failed recorded
)

// ErrSummaryStore is returned when Redis fails while applying a result. The summary is weakly consistent, so the worker logs and
// skips it rather than holding the partition (the next reader asks again after the task record expires).
var ErrSummaryStore = errors.New("ai summary store unavailable")

// SummaryResults applies ai.results for summaries (the worker's ai-result-handler group). Pool reads the current
// evidence hash; Redis holds the task records and summaries.
type SummaryResults struct {
	Pool  *pgxpool.Pool
	Redis *goredis.Client
	NS    ns.NS
	Clock clock.Clock
}

// Completed applies one ai.summary_completed: stored only when p's task is the claim's pending task and p's hash is
// both the task's and the claim's current hash. Redelivery is harmless (duplicate). A PostgreSQL error is returned
// as is (the consumer retries); a Redis error wraps ErrSummaryStore.
func (r *SummaryResults) Completed(ctx context.Context, p SummaryCompleted) (string, error) {
	if err := p.Validate(); err != nil {
		return "", err
	}
	if r.Redis == nil {
		return "", fmt.Errorf("%w: no Redis configured", ErrSummaryStore)
	}
	var snap EvidenceSnapshot
	err := r.readTx(ctx, func(tx pgx.Tx) error {
		var err error
		snap, err = SnapshotOn(ctx, tx, p.ClaimID)
		return err
	})
	if errors.Is(err, errUnknownClaim) {
		return ResultUnknown, nil
	}
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(storedSummary{TaskID: p.TaskID, EvidenceHash: p.EvidenceHash, Summary: p.Summary,
		Model: p.Model, EvidenceCount: len(snap.Items), GeneratedAt: r.Clock.Now().UTC().Truncate(time.Millisecond)})
	if err != nil {
		return "", err
	}
	keys := []string{SummaryTaskKey(r.NS, p.ClaimID), SummaryKey(r.NS, p.ClaimID), SummaryTaskClaimKey(r.NS, p.TaskID)}
	res, err := completeTaskScript.Run(ctx, r.Redis, keys, p.TaskID, p.EvidenceHash, snap.EvidenceHash, raw,
		jitter(SummaryTTL).Milliseconds(), p.ClaimID).Text()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrSummaryStore, err)
	}
	return res, nil
}

// Failed applies one ai.task_failed with task=summary: the pending task ends as failed, so readers get 503 without a
// new request for the same hash until the record expires (SummaryTaskTTL; SummaryFailedTTL when retryable=false).
// A task id that is not in flight is unknown; a second terminal result is duplicate.
func (r *SummaryResults) Failed(ctx context.Context, taskID, errorCode string, retryable bool) (string, error) {
	// error_code: maxLength 64, no minLength in the schema, so an empty code is a valid failure.
	if !ids.ValidULID(taskID) || !utf8.ValidString(errorCode) || utf8.RuneCountInString(errorCode) > 64 {
		return "", fmt.Errorf("%w: task_id or error_code", ErrInvalidResult)
	}
	if r.Redis == nil {
		return "", fmt.Errorf("%w: no Redis configured", ErrSummaryStore)
	}
	taskKey := SummaryTaskClaimKey(r.NS, taskID)
	val, err := r.Redis.Get(ctx, taskKey).Result()
	if errors.Is(err, goredis.Nil) {
		return ResultUnknown, nil
	}
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrSummaryStore, err)
	}
	claimID, _, _ := strings.Cut(val, ":")
	var ttl int64
	if !retryable {
		ttl = jitter(SummaryFailedTTL).Milliseconds()
	}
	res, err := failTaskScript.Run(ctx, r.Redis, []string{SummaryTaskKey(r.NS, claimID), taskKey}, taskID, errorCode, ttl).Text()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrSummaryStore, err)
	}
	return res, nil
}

// readTx runs fn on one read-only REPEATABLE READ transaction (the claim check and the items from one snapshot).
func (r *SummaryResults) readTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := r.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return fmt.Errorf("begin read: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return fn(tx)
}
