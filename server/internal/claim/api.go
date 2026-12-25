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
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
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
