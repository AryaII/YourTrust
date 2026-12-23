package bounty

// api.go is the only part of this package other modules may use (make lint-deps). It also declares what this
// module needs from others: Directory is filled by cmd/api so that bounty never reads the claim or user tables
// through another module's package (AGENTS.md §3).

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// RecentBountyWindow is how long an ended bounty still counts as "recent" for ClaimBountyIDs
// (docs/contract-issues.md CI-B-004 (2), owner decision 2026-12-22: 30 days).
const RecentBountyWindow = 30 * 24 * time.Hour

// MaxClaimBountyIDs caps ClaimBountyIDs (docs/contract-issues.md CI-A-006, owner decision 2026-12-22: 50).
const MaxClaimBountyIDs = 50

// ClaimBountyIDs lists the bounty ids of claimID for ClaimDetail.bounty_ids ("open or recent bounties",
// CI-B-004 (2), CI-A-006): every bounty that has not ended (open, in_progress, ai_precheck, pending_acceptance,
// rejected, arbitrating), plus every bounty that reached a terminal status (completed, refunded, cancelled) at or
// after now − RecentBountyWindow. An open bounty whose deadline has passed is still listed until the B3 scan refunds
// it (CI-045). Newest first (created_at, then id, descending), at most MaxClaimBountyIDs: on a claim with more, the
// oldest are left out, whatever their status. claimID must be the canonical uppercase ULID as stored
// (ids.ValidULID); an unknown or malformed id gives an empty, non-nil slice.
//
// Read-only, on the caller's transaction tx: it never takes a second pool connection (AGENTS.md §8) and sees the same
// snapshot as the rest of the caller's reads. now comes from the caller's clock.
func ClaimBountyIDs(ctx context.Context, tx pgx.Tx, claimID string, now time.Time) ([]string, error) {
	out := []string{}
	if !ids.ValidULID(claimID) {
		return out, nil
	}
	rows, err := bountydb.New(tx).ListClaimBountyIDs(ctx, bountydb.ListClaimBountyIDsParams{
		ClaimID: claimID, EndedSince: now.Add(-RecentBountyWindow), MaxIds: MaxClaimBountyIDs,
	})
	if err != nil {
		return nil, fmt.Errorf("claim bounty ids: %w", err)
	}
	return append(out, rows...), nil
}

// RecordPrecheckTask remembers, on the caller's transaction, that taskID is the ai.precheck_requested task of
// submissionID, so that an ai.task_failed (which carries only the task_id) finds its submission (B9b, E54). The
// ai-task-dispatcher calls it in the transaction that writes the task (docs/contract-issues.md CI-A-013 (1)). It
// writes nothing when the submission already has a task or an outcome; recorded reports whether it wrote.
func RecordPrecheckTask(ctx context.Context, tx pgx.Tx, submissionID, taskID string, now time.Time) (recorded bool, err error) {
	if !ids.ValidULID(submissionID) || !ids.ValidULID(taskID) {
		return false, errors.New("record precheck task: malformed id")
	}
	n, err := bountydb.New(tx).RecordPrecheckTask(ctx, bountydb.RecordPrecheckTaskParams{ID: submissionID, TaskID: taskID, Now: now})
	if err != nil {
		return false, fmt.Errorf("record precheck task: %w", err)
	}
	return n == 1, nil
}

// ClaimInfo is what a bounty needs to know about its claim.
type ClaimInfo struct {
	ID     string
	Title  string
	Domain string // yt_domain code
	Folded bool   // claims.status = 'folded' (E34: no new bounty)
}

// ErrClaimNotFound is returned by Directory.Claim when the claim does not exist.
var ErrClaimNotFound = errors.New("claim not found")

// TakerInfo is what B2 (take) needs to know about the would-be taker.
type TakerInfo struct {
	Kind       string // users.kind: "human" or "ai"
	Reputation int64  // user_domain_reputation.score in the requested domain; 0 when the user has no row there
}

// Directory reads data owned by module B (claims, users, reputation). Until B exposes it in claim/api.go and
// account/api.go, cmd/api provides a read-only adapter (docs/contract-issues.md CI-040).
//
// All methods run on the caller's transaction tx, never on a second pool connection: a request that already holds
// a transaction connection and waits for another one can exhaust the pool. Claim must lock the claim row against
// concurrent changes (FOR SHARE), so a claim cannot be folded between the check and the commit (E34).
type Directory interface {
	Claim(ctx context.Context, tx pgx.Tx, id string) (ClaimInfo, error) // ErrClaimNotFound when absent
	Nickname(ctx context.Context, tx pgx.Tx, userID string) (string, error)
	// Taker returns the kind of userID and its reputation in domain (a yt_domain code). The user exists: the caller
	// is authenticated.
	Taker(ctx context.Context, tx pgx.Tx, userID, domain string) (TakerInfo, error)

	// The bounty hall (listBounties) reads the following without locks; they may run in a read-only transaction.

	// ClaimRefs returns ID, Title and Domain of each id that names a claim (Folded is not filled). Absent ids are
	// left out of the map.
	ClaimRefs(ctx context.Context, tx pgx.Tx, ids []string) (map[string]ClaimInfo, error)
	// Nicknames returns the public nickname of each id that names a user. Absent ids are left out of the map.
	Nicknames(ctx context.Context, tx pgx.Tx, userIDs []string) (map[string]string, error)
	// DomainClaimIDs returns the id of every claim in domain (a yt_domain code), for the hall's domain filter. The
	// list is unbounded (docs/contract-issues.md CI-A-011).
	DomainClaimIDs(ctx context.Context, tx pgx.Tx, domain string) ([]string, error)
}
