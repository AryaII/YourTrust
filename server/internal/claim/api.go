package claim

// api.go is the only part of this package other modules may use (make lint-deps). It also declares what this module
// needs from others; cmd/api fills it in, so claim never reads another module's tables (AGENTS.md §3).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// UserDirectory gives the public nickname of a user (module account owns the users table). It runs on the caller's
// transaction, never on a second pool connection (AGENTS.md §8).
type UserDirectory interface {
	Nickname(ctx context.Context, tx pgx.Tx, userID string) (string, error)
	// Nicknames returns the nicknames of userIDs; an unknown id is absent from the map.
	Nicknames(ctx context.Context, tx pgx.Tx, userIDs []string) (map[string]string, error)
}

// Votes gives the vote data of a claim to getClaim (module vote owns the votes table; cmd/api adapts vote.Reader).
// Both run on the querier they are given: the caller's transaction or, outside any transaction, the pool; never on a
// second pool connection inside a transaction (AGENTS.md §8).
type Votes interface {
	// Stats counts the votes of claimID.
	Stats(ctx context.Context, tx pgx.Tx, claimID string) (oapi.ClaimStats, error)
	// Mine returns userID's votes on claimID (like false and credibility null when there are none). getClaim calls it
	// on the pool, with no transaction open.
	Mine(ctx context.Context, q claimdb.DBTX, claimID, userID string) (oapi.MyVotes, error)
	// RecentVoters returns, per claim id, the distinct users who cast or changed a vote at or after since, for all
	// claimIDs in one query (ClaimSummary.recent_participants, CI-C-010 (3)). A claim without such votes is absent.
	RecentVoters(ctx context.Context, tx pgx.Tx, claimIDs []string, since time.Time) (map[string][]string, error)
}

// Tips gives Evidence.tips_total to listEvidences (module ledger owns the tips table; cmd/api adapts
// ledger.TipTotals, CI-A-016 (3)). One query for all ids of the page, on the caller's transaction, never on a second
// pool connection (AGENTS.md §8).
type Tips interface {
	// Totals returns Σ tip points per evidence id; an id without a tip is absent from the map (its total is 0).
	Totals(ctx context.Context, tx pgx.Tx, evidenceIDs []string) (map[string]int64, error)
}

// NoTips is Tips with no tip anywhere (every total 0): the default when Deps.Tips is nil (unit tests).
type NoTips struct{}

// Totals returns an empty map.
func (NoTips) Totals(context.Context, pgx.Tx, []string) (map[string]int64, error) {
	return map[string]int64{}, nil
}

// Material is one verified evidence material: an object the caller uploaded through presignUpload.
type Material struct {
	Key  string // the object key the client sent in material_keys
	Mime string // image/jpeg, image/png, image/webp or application/pdf (evidence_materials.mime)
	Size int64  // bytes, 1 to MaxMaterialBytes (evidence_materials.size_bytes)
}

// MaxMaterialBytes is the largest material (PRD 13.2: 10 MB; PresignRequest.size_bytes, evidence_materials).
const MaxMaterialBytes = 10 << 20

// MaterialVerifier checks evidence materials against the object store (presignUpload: "the server verifies the
// object (size, mime) when the evidence is created"). Module claim owns it (FR-CL-5, CI-A-004 (4)); module bounty
// may use it for submission materials, injected by cmd/api. Implementations never use PostgreSQL (so they never take
// a second pool connection inside a transaction, AGENTS.md §8).
type MaterialVerifier interface {
	// Verify returns one Material per key, in order, when every key names an object that userID uploaded, of an
	// allowed type and at most MaxMaterialBytes. A key that fails → an error wrapping ErrMaterialInvalid; the object
	// store not configured or unreachable → an error wrapping ErrMaterialsUnavailable. It asks the object store over
	// the network: callers run it before they lock shared rows, and implementations bound it with a short timeout.
	Verify(ctx context.Context, userID string, keys []string) ([]Material, error)
	// DownloadURL returns a short-lived URL that reads the object of key (MaterialRef.download_url). It must be pure
	// local signing (no network I/O; for MinIO the region is configured so no bucket-location lookup happens), and must
	// not fail for a key that Verify accepted: it is called inside transactions, for every material of a page.
	DownloadURL(ctx context.Context, key string) (string, error)
}

var (
	// ErrMaterialInvalid: a material key names no usable object of the caller (missing, foreign, too large, wrong type).
	ErrMaterialInvalid = errors.New("material invalid")
	// ErrMaterialsUnavailable: material upload cannot be checked now (object store not wired yet, or down).
	ErrMaterialsUnavailable = errors.New("materials unavailable")
)

// NoMaterials is the MaterialVerifier when no object store is configured (cmd/api; MinIOMaterials otherwise): every
// material is refused as unavailable, so only evidence with a source link can be created. It never accepts a key it
// cannot check.
type NoMaterials struct{}

// Verify always fails with ErrMaterialsUnavailable.
func (NoMaterials) Verify(context.Context, string, []string) ([]Material, error) {
	return nil, ErrMaterialsUnavailable
}

// DownloadURL always fails with ErrMaterialsUnavailable (no material can have been stored through it).
func (NoMaterials) DownloadURL(context.Context, string) (string, error) {
	return "", ErrMaterialsUnavailable
}

// VerifyCertification always fails with ErrMaterialsUnavailable.
func (NoMaterials) VerifyCertification(context.Context, string, []string) ([]Material, error) {
	return nil, ErrMaterialsUnavailable
}

// CertificationVerifier checks the materials of a certification request (createCertification, CI-B-030 (5)). Module
// claim owns the object-store check because it already verifies evidence and bounty materials; module account
// uses it through cmd/api (account may not import claim). The checks are those of MaterialVerifier.Verify, for
// keys of the form certification/<user_id>/<ulid> of userID only: an evidence key, another user's key or any other
// shape is ErrMaterialInvalid. No download link is ever signed for these keys. *MinIOMaterials and NoMaterials
// implement it.
type CertificationVerifier interface {
	VerifyCertification(ctx context.Context, userID string, keys []string) ([]Material, error)
}

// Names of this module's caches in cache_requests_total{cache} (platform/metrics, docs/conventions.md §8); the
// module README lists what one hit or miss of each is.
const (
	CacheNamePage   = "claim_page"   // yt:claim:<id>: one read per getClaim (PageCache)
	CacheNameCounts = "claim_counts" // yt:claim:cnt:<id>: one per distinct claim of a list (SummaryCounts.Fill)
	CacheNameHot    = "hot_list"     // the ZSET yt:hot:claims: one per hot-list request (HotPage)
)

// PageCacheKey is the Redis key of the cached claim page of claimID (yt:claim:<id>, conventions §9; NFR-CACHE).
func PageCacheKey(n ns.NS, claimID string) string { return n.RedisKey("claim", claimID) }

// PageGenKey is the Redis key of the page generation of claimID (yt:claim:gen:<id>). PageCache.Forget sets it to a fresh ULID; a
// reader writes its PostgreSQL result back only while the generation is the one it saw before reading.
func PageGenKey(n ns.NS, claimID string) string { return n.RedisKey("claim", "gen", claimID) }

// PageGenTTL is the life of a generation key: far longer than any page read (2 s), so a writer's increment is still
// there when a reader that started before it tries to write back.
const PageGenTTL = time.Hour

// PageCache invalidates cached claim pages. Every module that changes what getClaim shows calls Forget after its
// transaction commits and before it answers: votes (module vote, through cmd/api), comments, evidence and bindings
// (this module), and, when they come, folding and verdicts (moderation, P1). A failure is logged and left to the TTL
// (60 s ±10%). The zero value (nil Redis) is a no-op.
type PageCache struct {
	Redis *goredis.Client
	NS    ns.NS
	Log   *slog.Logger
}

// forgetTimeout bounds one invalidation; it runs on a context the client cannot cancel.
const forgetTimeout = 500 * time.Millisecond

// Forget drops the cached page of claimID (new generation and delete in one MULTI).
func (p PageCache) Forget(ctx context.Context, claimID string) {
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), forgetTimeout)
	defer cancel()
	if err := forgetClaim(fctx, p.Redis, p.NS, claimID); err != nil && p.Log != nil {
		p.Log.WarnContext(ctx, "claim cache invalidation failed", "claim_id", claimID, "err", err.Error())
	}
}

// ErrNotFound is returned by Directory when the claim id names no claim.
var ErrNotFound = errors.New("claim not found")

// Info is what other modules may know about a claim before they write something that hangs off it.
type Info struct {
	ID        string
	CreatorID string
	Domain    string
	Folded    bool // status = folded: no votes, comments or evidence (E34)
}

// Directory reads claims for other modules on the caller's transaction (no second pool connection, AGENTS.md §8).
type Directory struct{}

// Head is the title and the creator of a claim, for the text of a notification (module notification, FR-AC-5).
type Head struct {
	Title     string
	CreatorID string
}

// Heads returns the title and the creator of each id of claimIDs that names a claim (folded ones too); other ids are
// absent. Read-only, no lock, on the caller's transaction.
func (Directory) Heads(ctx context.Context, tx pgx.Tx, claimIDs []string) (map[string]Head, error) {
	out := make(map[string]Head, len(claimIDs))
	if len(claimIDs) == 0 {
		return out, nil
	}
	rows, err := claimdb.New(tx).FavouriteClaimTitles(ctx, claimIDs)
	if err != nil {
		return nil, fmt.Errorf("claim heads: %w", err)
	}
	for _, r := range rows {
		out[r.ID] = Head{Title: r.Title, CreatorID: r.CreatorID}
	}
	return out, nil
}

// Claim reads the claim and locks its row FOR SHARE until tx ends: a fold that runs at the same time waits for the
// caller's write, and a write after the fold sees Folded. Unknown id → ErrNotFound. A transaction that holds this
// FOR SHARE lock must not UPDATE the same claims row later: two such transactions would deadlock upgrading their
// share locks (40P01). A caller that needs to update the row must lock it FOR NO KEY UPDATE instead.
func (Directory) Claim(ctx context.Context, tx pgx.Tx, id string) (Info, error) {
	row, err := claimdb.New(tx).GetClaimForShare(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Info{}, ErrNotFound
	}
	if err != nil {
		return Info{}, fmt.Errorf("claim %s: %w", id, err)
	}
	return Info{ID: row.ID, CreatorID: row.CreatorID, Domain: row.Domain, Folded: row.Status == "folded"}, nil
}

// ── Verdict state (docs/state-machines.md §3), for module review (FR-RV-1) ──
//
// Module review owns review_panels and review_votes; this module owns claims and evidences. Review changes a claim's
// verdict state only through Verdicts, on its own transaction, after Verdicts.Lock: the claim row is locked FOR NO KEY
// UPDATE first, so the state read and the update cannot be split by another transition.

// Verdict states of claims.verdict_state (docs/state-machines.md §3).
const (
	VerdictNone        = "no_verdict"
	VerdictInReview    = "in_review"
	VerdictProvisional = "provisional"
	VerdictFinal       = "final"
)

// ErrVerdictConflict is returned by Verdicts.Transition when the claim is no longer in the state (or version) the
// caller read: an illegal or lost transition (409 ILLEGAL_STATE_TRANSITION, docs/state-machines.md §0 rule 1). Nothing
// was written.
var ErrVerdictConflict = errors.New("claim verdict state changed")

// ReviewClaim is what module review needs to know about a claim, read under the claim lock.
type ReviewClaim struct {
	ID           string
	CreatorID    string
	Domain       string // yt_domain code
	Folded       bool
	VerdictState string
	Verdict      *string // supported | refuted; nil without a verdict
	VerdictSeq   int32
	Version      int32
	// ActiveEvidence is the number of active evidence items; LatestEvidenceAt the creation time of the newest one
	// (the zero time when there is none).
	ActiveEvidence   int64
	LatestEvidenceAt time.Time
	// EvidenceAuthors are the authors of every evidence item, folded or not (an interest in the claim, CI-B-017).
	EvidenceAuthors []string
	// DueAt is claims.due_at: the end of the observation of a provisional claim (nil while a review arbitration pauses
	// it, C7) and, once final, the end of the observation that made it final (C4 keeps it, FR-RV-4); nil otherwise.
	DueAt *time.Time
}

// VerdictChange is one transition of §3 on a claim locked by Verdicts.Lock.
type VerdictChange struct {
	ClaimID    string
	From, To   string     // verdict_state codes
	Verdict    *string    // the new claims.verdict (nil clears it)
	DueAt      *time.Time // the new claims.due_at (nil clears it): now + observation hours on C2
	Version    int32      // claims.version as read by Lock
	VerdictSeq int32      // claims.verdict_seq after the change (C6: the value read + 1); carried in claim.status_changed
	// NextRound opens the next verdict round: claims.verdict_seq + 1 (C6, FR-RV-5). Every other transition keeps it.
	NextRound bool
	Now       time.Time
}

// Verdicts reads and changes claims.verdict_state on the caller's transaction (no second pool connection, AGENTS.md
// §8).
type Verdicts struct {
	Out outbox.Writer // claim.status_changed
}

// Lock reads claimID with its evidence facts and locks the claim row FOR NO KEY UPDATE until tx ends. Unknown id →
// ErrNotFound. Call it in a transaction that does not hold Directory.Claim's FOR SHARE lock on the same claim.
func (Verdicts) Lock(ctx context.Context, tx pgx.Tx, claimID string) (ReviewClaim, error) {
	row, err := claimdb.New(tx).LockClaimForReview(ctx, claimID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReviewClaim{}, ErrNotFound
	}
	if err != nil {
		return ReviewClaim{}, fmt.Errorf("lock claim %s: %w", claimID, err)
	}
	return reviewClaim(ctx, tx, claimdb.TryLockClaimForReviewRow(row))
}

// TryLock is Lock for a scan (docs/state-machines.md §0 rule 3): FOR NO KEY UPDATE SKIP LOCKED. ok is false when the
// claim is unknown or another transaction holds its lock (the next run retries); nothing is locked then.
func (Verdicts) TryLock(ctx context.Context, tx pgx.Tx, claimID string) (c ReviewClaim, ok bool, err error) {
	rows, err := claimdb.New(tx).TryLockClaimForReview(ctx, claimID)
	if err != nil {
		return ReviewClaim{}, false, fmt.Errorf("try lock claim %s: %w", claimID, err)
	}
	if len(rows) == 0 {
		return ReviewClaim{}, false, nil
	}
	c, err = reviewClaim(ctx, tx, rows[0])
	return c, err == nil, err
}

// reviewClaim adds the evidence facts to a locked claim row.
func reviewClaim(ctx context.Context, tx pgx.Tx, row claimdb.TryLockClaimForReviewRow) (ReviewClaim, error) {
	db := claimdb.New(tx)
	ev, err := db.ClaimActiveEvidence(ctx, row.ID)
	if err != nil {
		return ReviewClaim{}, fmt.Errorf("claim %s active evidence: %w", row.ID, err)
	}
	authors, err := db.ClaimEvidenceAuthors(ctx, row.ID)
	if err != nil {
		return ReviewClaim{}, fmt.Errorf("claim %s evidence authors: %w", row.ID, err)
	}
	latest := ev.Latest
	if ev.N == 0 {
		latest = time.Time{}
	}
	return ReviewClaim{
		ID: row.ID, CreatorID: row.CreatorID, Domain: row.Domain, Folded: row.Status == "folded",
		VerdictState: row.VerdictState, Verdict: row.Verdict, VerdictSeq: row.VerdictSeq, Version: row.Version,
		ActiveEvidence: ev.N, LatestEvidenceAt: latest, EvidenceAuthors: authors, DueAt: row.DueAt,
	}, nil
}

// ActiveEvidenceAfter counts the active evidence items of claimID created after after and at or before until, on tx
// (C4's "no new evidence during the observation", FR-RV-4). Call it after Lock or TryLock.
func (Verdicts) ActiveEvidenceAfter(ctx context.Context, tx pgx.Tx, claimID string, after, until time.Time) (int64, error) {
	n, err := claimdb.New(tx).ActiveEvidenceAfter(ctx, claimdb.ActiveEvidenceAfterParams{
		ClaimID: claimID, After: after, Until: until,
	})
	if err != nil {
		return 0, fmt.Errorf("claim %s evidence after %s: %w", claimID, after, err)
	}
	return n, nil
}

// FirstActiveEvidenceAfter returns the creation time of the oldest active item of claimID created after after and at
// or before until, nil when there is none (C8 and C9: evidence between the deciding panel's close and the
// arbitration's acceptance sends the claim to C5, CI-B-020 (6)). On tx, no lock.
func (Verdicts) FirstActiveEvidenceAfter(ctx context.Context, tx pgx.Tx, claimID string, after, until time.Time) (*time.Time, error) {
	ts, err := claimdb.New(tx).FirstActiveEvidenceAfter(ctx, claimdb.FirstActiveEvidenceAfterParams{
		ClaimID: claimID, After: after, Until: until,
	})
	if err != nil {
		return nil, fmt.Errorf("claim %s first evidence after %s: %w", claimID, after, err)
	}
	if len(ts) == 0 {
		return nil, nil
	}
	return &ts[0], nil
}

// Peeked is what Peek reads about a claim, without a lock.
type Peeked struct {
	ID           string
	CreatorID    string
	VerdictState string
	Verdict      *string // supported | refuted; nil without a verdict
}

// Peek reads claimID's creator and verdict without a lock, on q (the caller's transaction, also a read-only one).
// Unknown id → ErrNotFound. For module review's read-only exports to module arbitration (CI-A-027 (1)); a caller that
// changes the claim uses Verdicts.Lock instead.
func Peek(ctx context.Context, q claimdb.DBTX, claimID string) (Peeked, error) {
	r, err := claimdb.New(q).PeekClaimForReview(ctx, claimID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Peeked{}, ErrNotFound
	}
	if err != nil {
		return Peeked{}, fmt.Errorf("claim %s: %w", claimID, err)
	}
	return Peeked{ID: r.ID, CreatorID: r.CreatorID, VerdictState: r.VerdictState, Verdict: r.Verdict}, nil
}

// VerifyFacts returns claimID's title and its current evidence_hash (the hash getClaimEvidenceSnapshot computes,
// components.schemas.EvidenceHash over the active evidence) for module bounty's getVerifyInput (CI-A-030 (2)). A claim
// in any state is served (the caller decides what a folded claim means); unknown id → ErrNotFound. Read-only, no lock,
// on q: the pool or the caller's transaction (never a second pool connection while one is open, AGENTS.md §8). Two
// statements: on a REPEATABLE READ transaction they see one snapshot; on READ COMMITTED a title edit (titles do not
// change today) or an evidence write between them is possible, which the hash check of the evidence route catches.
// claims has no body column; if it gets one, it is returned here too.
func VerifyFacts(ctx context.Context, q claimdb.DBTX, claimID string) (title string, evidenceHash string, err error) {
	db := claimdb.New(q)
	c, err := db.GetClaim(ctx, claimID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("verify facts: claim %s: %w", claimID, err)
	}
	rows, err := db.ListEvidenceSnapshot(ctx, claimID)
	if err != nil {
		return "", "", fmt.Errorf("verify facts: evidences of %s: %w", claimID, err)
	}
	items := make([]SnapshotItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, SnapshotItem{EvidenceID: r.ID, Stance: r.Stance, Body: r.Body, SourceURL: r.SourceUrl})
	}
	return c.Title, EvidenceHash(items), nil
}

// SetDue changes only claims.due_at of a claim locked by Lock (C7: nil pauses the observation; C8: the restarted
// deadline), with the state and the version read under the lock in WHERE, and version + 1. No event: neither the
// verdict state nor the verdict changes. 0 rows → ErrVerdictConflict, nothing written.
func (Verdicts) SetDue(ctx context.Context, tx pgx.Tx, claimID, state string, version int32, due *time.Time, now time.Time) error {
	n, err := claimdb.New(tx).SetVerdictDue(ctx, claimdb.SetVerdictDueParams{
		DueAt: due, Now: now, ID: claimID, State: state, Version: version,
	})
	if err != nil {
		return fmt.Errorf("claim %s due_at: %w", claimID, err)
	}
	if n == 0 {
		return ErrVerdictConflict
	}
	return nil
}

// Settlement is what the reputation settlement of a verdict reads about the claim (docs/state-machines.md §8,
// FR-RV-4).
type Settlement struct {
	ClaimID      string
	Domain       string // yt_domain code
	VerdictState string
	Verdict      *string
	VerdictSeq   int32
	DueAt        *time.Time
	// Evidence are the active items created at or before DueAt (the end of the observation that made the verdict
	// final), oldest first; empty when DueAt is nil.
	Evidence []SettlementItem
}

// SettlementItem is one evidence item a settlement judges.
type SettlementItem struct {
	ID        string
	AuthorID  string
	Stance    string // support | refute
	CreatedAt time.Time
}

// Settle reads claimID for its reputation settlement on tx and holds the claim row FOR SHARE until tx ends: a
// transition (FOR NO KEY UPDATE) waits for the settlement, two settlements of one claim do not wait for each other.
// Unknown id → ErrNotFound.
func (Verdicts) Settle(ctx context.Context, tx pgx.Tx, claimID string) (Settlement, error) {
	db := claimdb.New(tx)
	row, err := db.LockClaimForSettlement(ctx, claimID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Settlement{}, ErrNotFound
	}
	if err != nil {
		return Settlement{}, fmt.Errorf("claim %s for settlement: %w", claimID, err)
	}
	out := Settlement{
		ClaimID: row.ID, Domain: row.Domain, VerdictState: row.VerdictState, Verdict: row.Verdict,
		VerdictSeq: row.VerdictSeq, DueAt: row.DueAt,
	}
	if row.DueAt == nil {
		return out, nil
	}
	items, err := db.SettlementEvidence(ctx, claimdb.SettlementEvidenceParams{ClaimID: claimID, Cutoff: *row.DueAt})
	if err != nil {
		return Settlement{}, fmt.Errorf("claim %s settlement evidence: %w", claimID, err)
	}
	for _, it := range items {
		out.Evidence = append(out.Evidence, SettlementItem{ID: it.ID, AuthorID: it.AuthorID, Stance: it.Stance, CreatedAt: it.CreatedAt})
	}
	return out, nil
}

// ObservationCursor is the position of the observation scan: the (due_at, id) of the last claim it listed. The zero
// value starts from the oldest deadline.
type ObservationCursor struct {
	Due time.Time
	ID  string
}

// ObservationDue lists up to limit provisional claims whose observation ended at or before now (C4), oldest deadline
// first, after cursor, without locking them. A claim whose due_at is NULL (observation paused, C7) is never listed.
// It returns the cursor for the next call: the zero cursor (start again) when fewer than limit claims were left. q is
// the pool or a transaction.
func ObservationDue(ctx context.Context, q claimdb.DBTX, now time.Time, limit int32, cursor ObservationCursor) ([]string, ObservationCursor, error) {
	p := claimdb.ObservationDueParams{Now: now, Lim: limit}
	if cursor.ID != "" {
		p.AfterDue, p.AfterID = &cursor.Due, &cursor.ID
	}
	rows, err := claimdb.New(q).ObservationDue(ctx, p)
	if err != nil {
		return nil, ObservationCursor{}, fmt.Errorf("observation due: %w", err)
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.ID)
	}
	next := ObservationCursor{}
	if len(rows) == int(limit) && len(rows) > 0 {
		last := rows[len(rows)-1]
		next = ObservationCursor{Due: last.DueAt, ID: last.ID}
	}
	return out, next, nil
}

// ReopenCandidates lists up to limit claims that new evidence may send back to review (C5, C6; FR-RV-5), oldest
// due_at first, after cursor, without locking them: provisional claims with an active item created during the current
// observation (observation long, ending at due_at; a paused one, due_at NULL, is never listed, CI-021) and final claims
// with an active item created after due_at; only items created at or before now count. It returns the cursor for the
// next call: the zero cursor (start again) when fewer than limit claims were left. q is the pool or a transaction.
// The two halves are read separately, each at most limit after cursor in (due_at, id) order, and merged (CI-B-021
// (9)): the first limit of the merge are the first limit of the union, so the paging is the single query's.
func ReopenCandidates(ctx context.Context, q claimdb.DBTX, now time.Time, observation time.Duration, limit int32, cursor ObservationCursor) ([]string, ObservationCursor, error) {
	var after *time.Time
	var afterID *string
	if cursor.ID != "" {
		after, afterID = &cursor.Due, &cursor.ID
	}
	db := claimdb.New(q)
	prov, err := db.ReopenProvisional(ctx, claimdb.ReopenProvisionalParams{
		ObservationHours: int32(observation / time.Hour), Now: now, AfterDue: after, AfterID: afterID, Lim: limit, //nolint:gosec // ≤ 24*365 h (review.LoadConfig)
	})
	if err != nil {
		return nil, ObservationCursor{}, fmt.Errorf("reopen candidates (provisional): %w", err)
	}
	fin, err := db.ReopenFinal(ctx, claimdb.ReopenFinalParams{Now: now, AfterDue: after, AfterID: afterID, Lim: limit})
	if err != nil {
		return nil, ObservationCursor{}, fmt.Errorf("reopen candidates (final): %w", err)
	}
	a := make([]ObservationCursor, len(prov))
	for i, r := range prov {
		a[i] = ObservationCursor{Due: r.DueAt, ID: r.ID}
	}
	b := make([]ObservationCursor, len(fin))
	for i, r := range fin {
		b[i] = ObservationCursor{Due: r.DueAt, ID: r.ID}
	}
	rows := mergeByDue(a, b, int(limit))
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	next := ObservationCursor{}
	if len(rows) == int(limit) && len(rows) > 0 {
		next = rows[len(rows)-1]
	}
	return out, next, nil
}

// mergeByDue merges two lists sorted by (Due, ID) into the first limit of their union, in that order. The halves are
// two statements without a shared snapshot, so a claim that went from provisional to final between them can be in
// both: it is kept once. IDs are ULIDs (0-9 and upper-case letters, fixed length), whose byte order is PostgreSQL's
// order of the bpchar column, so the cursor means the same on both sides.
func mergeByDue(a, b []ObservationCursor, limit int) []ObservationCursor {
	out := make([]ObservationCursor, 0, min(limit, len(a)+len(b)))
	seen := make(map[string]bool, min(limit, len(a)+len(b)))
	less := func(x, y ObservationCursor) bool {
		if !x.Due.Equal(y.Due) {
			return x.Due.Before(y.Due)
		}
		return x.ID < y.ID
	}
	for len(out) < limit && (len(a) > 0 || len(b) > 0) {
		var next ObservationCursor
		if len(b) == 0 || (len(a) > 0 && less(a[0], b[0])) {
			next, a = a[0], a[1:]
		} else {
			next, b = b[0], b[1:]
		}
		if !seen[next.ID] {
			seen[next.ID] = true
			out = append(out, next)
		}
	}
	return out
}

// Independence is the independent evidence of a claim (C1, CI-B-018; the note after docs/state-machines.md §3): among
// its active items, the number of distinct authors and the number of distinct sources. The entry condition needs both
// to reach review.min_evidence.
type Independence struct {
	Authors int64
	Sources int64
}

// EvidenceSource is one active evidence item as the independence rule sees it.
type EvidenceSource struct {
	ID        string
	AuthorID  string
	SourceURL *string // nil: an item with materials and no link
}

// Independent reads the active evidence of claimID on tx and counts its distinct authors and sources (CountIndependent).
// Call it after Lock, in the same transaction, so the count and the transition see the same evidence. strip is
// config_params lookup.strip_params, read before the transaction (AGENTS.md §8).
func (Verdicts) Independent(ctx context.Context, tx pgx.Tx, claimID string, strip []string) (Independence, error) {
	rows, err := claimdb.New(tx).ClaimActiveEvidenceSources(ctx, claimID)
	if err != nil {
		return Independence{}, fmt.Errorf("claim %s evidence sources: %w", claimID, err)
	}
	items := make([]EvidenceSource, len(rows))
	for i, r := range rows {
		items[i] = EvidenceSource{ID: r.ID, AuthorID: r.AuthorID, SourceURL: r.SourceUrl}
	}
	return CountIndependent(items, strip), nil
}

// CountIndependent counts distinct authors and distinct sources of items (the active evidence of one claim). A source
// is the source link normalised by lookup.NormalizeURL with strip (so two links that differ only in what the rules of
// testdata/url_normalize.json remove are one source); a link the normaliser refuses is compared as stored; an item
// with no link (materials only) is a source of its own.
func CountIndependent(items []EvidenceSource, strip []string) Independence {
	authors := make(map[string]struct{}, len(items))
	sources := make(map[string]struct{}, len(items))
	for _, it := range items {
		authors[it.AuthorID] = struct{}{}
		var key string
		switch {
		case it.SourceURL == nil:
			key = "material:" + it.ID
		default:
			if n, err := lookup.NormalizeURL(*it.SourceURL, strip); err == nil {
				key = "url:" + n.URL
			} else {
				key = "raw:" + *it.SourceURL
			}
		}
		sources[key] = struct{}{}
	}
	return Independence{Authors: int64(len(authors)), Sources: int64(len(sources))}
}

// claimStatusChanged is the payload of claim.status_changed (events/schemas/domain-events.v1.json).
type claimStatusChanged struct {
	ClaimID    string  `json:"claim_id"`
	FromStatus string  `json:"from_status"`
	ToStatus   string  `json:"to_status"`
	Verdict    *string `json:"verdict"`
	VerdictSeq int32   `json:"verdict_seq"`
}

// Transition applies ch in tx: the claims row (state and version in WHERE, version + 1) and the claim.status_changed
// outbox row, in the caller's transaction (§0 rule 2). 0 rows → ErrVerdictConflict and nothing is written. The caller
// drops the cached claim page (PageCache.Forget) after the commit.
func (v Verdicts) Transition(ctx context.Context, tx pgx.Tx, ch VerdictChange) error {
	n, err := claimdb.New(tx).UpdateVerdictState(ctx, claimdb.UpdateVerdictStateParams{
		ToState: ch.To, Verdict: ch.Verdict, DueAt: ch.DueAt, NextRound: ch.NextRound, Now: ch.Now, ID: ch.ClaimID,
		FromState: ch.From, Version: ch.Version,
	})
	if err != nil {
		return fmt.Errorf("claim %s %s -> %s: %w", ch.ClaimID, ch.From, ch.To, err)
	}
	if n == 0 {
		return ErrVerdictConflict
	}
	if _, err := v.Out.Write(ctx, tx, outbox.Event{
		Topic: TopicClaim, EventType: "claim.status_changed", Version: 1, AggregateType: "claim", AggregateID: ch.ClaimID,
		PartitionKey: ch.ClaimID,
		Payload: claimStatusChanged{
			ClaimID: ch.ClaimID, FromStatus: ch.From, ToStatus: ch.To, Verdict: ch.Verdict, VerdictSeq: ch.VerdictSeq,
		},
	}); err != nil {
		return fmt.Errorf("outbox claim.status_changed: %w", err)
	}
	return nil
}

// EntryCursor is the position of the review entry scan: the (newest evidence time, claim id) of the last claim it
// checked. The zero value starts from the newest.
type EntryCursor struct {
	Latest time.Time
	ID     string
}

// ReviewEntryCandidates lists up to limit normal claims without a verdict that have at least minEvidence active
// evidence items, newest evidence first, after cursor: the claims the review entry scan (C1) checks. It returns the
// cursor for the next call, which is the zero cursor (start again) when fewer than limit claims were left. q is the
// pool or a transaction.
func ReviewEntryCandidates(ctx context.Context, q claimdb.DBTX, minEvidence int64, limit int32, cursor EntryCursor) ([]string, EntryCursor, error) {
	p := claimdb.ReviewEntryCandidatesParams{MinEvidence: minEvidence, Lim: limit}
	if cursor.ID != "" {
		p.AfterLatest, p.AfterID = &cursor.Latest, &cursor.ID
	}
	rows, err := claimdb.New(q).ReviewEntryCandidates(ctx, p)
	if err != nil {
		return nil, EntryCursor{}, fmt.Errorf("review entry candidates: %w", err)
	}
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	next := EntryCursor{}
	if len(rows) == int(limit) && len(rows) > 0 {
		last := rows[len(rows)-1]
		next = EntryCursor{Latest: last.Latest, ID: last.ID}
	}
	return ids, next, nil
}

// Viewable reports whether viewerID ("" = guest) may see claimID by the rule of getClaim: an unknown claim is not
// viewable, a folded one only to its creator (PRD 13 "已折叠：仅作者和后台"). It takes no lock, so it is safe in a
// read-only transaction; q is the pool or a transaction.
func Viewable(ctx context.Context, q claimdb.DBTX, claimID, viewerID string) (bool, error) {
	row, err := claimdb.New(q).GetClaim(ctx, claimID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim %s: %w", claimID, err)
	}
	return visible(Viewer{LoggedIn: viewerID != "", UserID: viewerID}, row.Status, row.CreatorID), nil
}

// Report target types that live in this module (ReportRequest.target_type).
const (
	ReportClaim    = "claim"
	ReportComment  = "comment"
	ReportEvidence = "evidence"
)

// ReportSubject returns the user a report on (targetType, id) is about, for module moderation (FR-MD-1): the creator
// of a claim, the author of a comment or of an evidence item. The target must exist and be visible to viewerID by
// getClaim's rule (a comment or evidence item through its claim: a folded claim only to its creator); otherwise, and
// for a target type of another module, ErrNotFound. Read-only, no lock, on q (the caller's transaction, AGENTS.md §8).
func (Directory) ReportSubject(ctx context.Context, q claimdb.DBTX, targetType, id, viewerID string) (string, error) {
	var subject, status, creator string
	var err error
	switch targetType {
	case ReportClaim:
		var r claimdb.GetClaimRow
		r, err = claimdb.New(q).GetClaim(ctx, id)
		subject, status, creator = r.CreatorID, r.Status, r.CreatorID
	case ReportComment:
		var r claimdb.ReportCommentTargetRow
		r, err = claimdb.New(q).ReportCommentTarget(ctx, id)
		subject, status, creator = r.AuthorID, r.ClaimStatus, r.ClaimCreatorID
	case ReportEvidence:
		var r claimdb.ReportEvidenceTargetRow
		r, err = claimdb.New(q).ReportEvidenceTarget(ctx, id)
		subject, status, creator = r.AuthorID, r.ClaimStatus, r.ClaimCreatorID
	default:
		return "", ErrNotFound
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("report target %s %s: %w", targetType, id, err)
	}
	if !visible(Viewer{LoggedIn: viewerID != "", UserID: viewerID}, status, creator) {
		return "", ErrNotFound
	}
	return subject, nil
}

// ActiveEvidenceCounts returns the number of active evidence items per claim id, for all ids in one query; a claim
// without any is absent. q is the pool or a transaction.
func ActiveEvidenceCounts(ctx context.Context, q claimdb.DBTX, claimIDs []string) (map[string]int64, error) {
	out := make(map[string]int64, len(claimIDs))
	if len(claimIDs) == 0 {
		return out, nil
	}
	rows, err := claimdb.New(q).ActiveEvidenceCounts(ctx, claimIDs)
	if err != nil {
		return nil, fmt.Errorf("active evidence counts: %w", err)
	}
	for _, r := range rows {
		out[r.ClaimID] = r.N
	}
	return out, nil
}

// ReviewEntry opens a review panel when a claim meets the entry condition (C1). Module review implements it;
// cmd/api passes it as Deps.Reviews. createEvidence calls AfterEvidence after its transaction commits, never inside
// it: the evidence transaction holds the claim's FOR SHARE lock, and C1 must update the claim row (40P01 otherwise).
// AfterEvidence never fails the request: a problem is logged and the review entry scan retries.
type ReviewEntry interface {
	AfterEvidence(ctx context.Context, claimID string)
}

// NoReviews is ReviewEntry when no review module is wired (module tests): nothing happens.
type NoReviews struct{}

// AfterEvidence does nothing.
func (NoReviews) AfterEvidence(context.Context, string) {}

// AuthorCounts returns the public counts of userID for getUserProfile (FR-AC-7): claims created that are not folded,
// and active evidence on claims that are not folded. One read on q (the pool or a transaction), no lock.
func AuthorCounts(ctx context.Context, q claimdb.DBTX, userID string) (claims, evidences int64, err error) {
	r, err := claimdb.New(q).AuthorCounts(ctx, userID)
	if err != nil {
		return 0, 0, fmt.Errorf("author counts: %w", err)
	}
	return r.Claims, r.Evidences, nil
}

// Favourite target types (api/openapi.yaml FavouriteRequest.target_type; FR-CL-7).
const (
	FavouriteClaim  = "claim"
	FavouriteBounty = "bounty"
)

// FavouriteID returns userID's favourite of (targetType, targetID), or nil when there is none (FR-CL-7). For module
// bounty's BountyDetail.my_favourite_id (docs/deferred.md row 27) as well as getClaim: one indexed read
// (uq_favourites) on q, the caller's transaction or the pool, no lock.
func FavouriteID(ctx context.Context, q claimdb.DBTX, userID, targetType, targetID string) (*string, error) {
	id, err := claimdb.New(q).MyFavouriteID(ctx, claimdb.MyFavouriteIDParams{UserID: userID, TargetType: targetType, TargetID: targetID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("favourite of %s: %w", targetType, err)
	}
	return &id, nil
}
