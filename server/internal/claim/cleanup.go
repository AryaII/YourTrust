package claim

// The clean-up job of unused uploads (CI-O-012 (3), docs/deferred.md row 5). An upload that no record refers to a day
// after it was stored is deleted from the object store. The worker runs it every hour (cmd/worker/upload_cleanup_job.go).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
)

const (
	// UnusedUploadAge: an object is deleted only when its last modification is older than this. Uploads are used
	// within minutes of their presigned link (LinkTTL), so a day leaves a wide margin for a request in flight.
	UnusedUploadAge = 24 * time.Hour
	// CleanupDeletePerPrefix caps the objects one run deletes under each prefix (so at most twice this per run).
	CleanupDeletePerPrefix = 500
	// CleanupScanPerPrefix caps the objects one run lists under each prefix. A run that stops at the cap resumes
	// after the last listed key on the next run of this process, so referenced objects early in key order cannot
	// keep later ones from ever being looked at.
	CleanupScanPerPrefix = 5000
	// cleanupRefChunk is the number of keys per reference query.
	cleanupRefChunk = 1000
	// cleanupLockKey is the session advisory lock that lets one clean-up run at a time over all worker instances:
	// the ASCII bytes of "yt-clnup". Any constant unique in this database.
	cleanupLockKey int64 = 0x79742d636c6e7570
	// cleanupUnlockTimeout bounds the unlock at the end of a run (on a cancelled run too).
	cleanupUnlockTimeout = 5 * time.Second
)

// CleanupPrefixes are the purposes whose uploads the job looks at, in this order.
var CleanupPrefixes = []Purpose{PurposeEvidence, PurposeCertification}

// StoredObject is one entry of an object-store listing.
type StoredObject struct {
	Key      string
	Modified time.Time
}

// ObjectSweeper lists and deletes objects of the materials bucket. MinIOMaterials implements it.
type ObjectSweeper interface {
	// ListObjects lists at most limit objects whose key starts with prefix, in key order, after startAfter ("" = from
	// the first). more reports that the listing stopped at limit.
	ListObjects(ctx context.Context, prefix, startAfter string, limit int) (objs []StoredObject, more bool, err error)
	// RemoveObject deletes one object; deleting a missing object is not an error.
	RemoveObject(ctx context.Context, key string) error
}

// Querier is what a reference query runs on: the job's own pool connection (claimdb.DBTX; accountdb.DBTX and
// bounty.Querier have the same methods).
type Querier = claimdb.DBTX

// Referencer answers which of keys one module's records refer to, as a set. An error means "unknown".
type Referencer struct {
	Name string // for the log: evidence, certification, bounty_submission
	Refs func(ctx context.Context, q Querier, keys []string) (map[string]bool, error)
}

// ReferencedEvidenceMaterialKeys returns which of keys an evidence material refers to (evidence_materials.object_key,
// any evidence status), as a set. One statement for the whole list; an empty list sends nothing. Read-only, no lock.
func ReferencedEvidenceMaterialKeys(ctx context.Context, q Querier, keys []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(keys) == 0 {
		return out, nil
	}
	found, err := claimdb.New(q).ReferencedEvidenceMaterialKeys(ctx, keys)
	if err != nil {
		return nil, fmt.Errorf("referenced evidence material keys: %w", err)
	}
	for _, k := range found {
		out[k] = true
	}
	return out, nil
}

// CleanupResult counts one run. Skipped: another instance held the lock and this run did nothing.
type CleanupResult struct {
	Skipped    bool
	Listed     int // objects listed
	Old        int // of those, older than UnusedUploadAge
	Referenced int // of the old ones, referred to by a record
	Deleted    int
	Failed     int // deletions the store refused
}

// UploadCleanup is the job. Refs must name every module whose records refer to uploads: claim's evidence materials,
// account's certification requests and bounty's submissions (wired in cmd/worker).
//
// One run: take the session advisory lock on one pool connection (none other is used; no transaction is opened, so
// nothing else is locked while the store answers); list each prefix; ask every Referencer about the old keys; only if
// all of them answered, delete the old keys none of them named, up to CleanupDeletePerPrefix per prefix; unlock. The
// log holds counts only, never a key (CI-O-012 (3)).
//
// A record that refers to an old object and commits between the reference query and the delete would refer to a
// deleted object. That needs a client to use an upload more than UnusedUploadAge after its link was signed, inside a
// window of milliseconds; the materials check refuses the key once the object is gone.
type UploadCleanup struct {
	Pool  *pgxpool.Pool
	Store ObjectSweeper
	Refs  []Referencer
	Clock clock.Clock
	Log   *slog.Logger

	mu     sync.Mutex
	cursor map[Purpose]string // where the next listing of each prefix starts
}

var (
	uploadsDeleted = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "yt_unused_uploads_deleted_total",
		Help: "Uploads the clean-up job deleted because no record referred to them a day after they were stored, by key prefix (evidence, certification).",
	}, []string{"prefix"})
	uploadsDeletedOnce sync.Once
)

// countDeleted adds n to yt_unused_uploads_deleted_total{prefix}. The counter is registered at the first run, so the
// API server, which never runs the job, does not export it.
func countDeleted(p Purpose, n int) {
	uploadsDeletedOnce.Do(func() { metrics.Registry.MustRegister(uploadsDeleted) })
	uploadsDeleted.WithLabelValues(string(p)).Add(float64(n))
}

// errCleanupRefs marks a run that deleted nothing because a reference query failed.
var errCleanupRefs = errors.New("upload clean-up: a reference query failed, nothing deleted")

// RunOnce runs the job once (see UploadCleanup).
func (c *UploadCleanup) RunOnce(ctx context.Context) (CleanupResult, error) {
	var res CleanupResult
	if c.Log == nil {
		c.Log = slog.Default()
	}
	conn, err := c.Pool.Acquire(ctx)
	if err != nil {
		return res, fmt.Errorf("upload clean-up: %w", err)
	}
	defer conn.Release()
	var leader bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, cleanupLockKey).Scan(&leader); err != nil {
		return res, fmt.Errorf("upload clean-up lock: %w", err)
	}
	if !leader {
		res.Skipped = true
		return res, nil
	}
	defer func() {
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupUnlockTimeout)
		defer cancel()
		if _, err := conn.Exec(uctx, `SELECT pg_advisory_unlock($1)`, cleanupLockKey); err != nil {
			// A connection that may still hold the lock must not go back to the pool: closing it releases the lock.
			_ = conn.Conn().Close(uctx)
		}
	}()

	cutoff := c.Clock.Now().Add(-UnusedUploadAge)
	type listing struct {
		prefix Purpose
		old    []string
		last   string
		more   bool
	}
	lists := make([]listing, 0, len(CleanupPrefixes))
	var all []string
	for _, p := range CleanupPrefixes {
		objs, more, err := c.Store.ListObjects(ctx, p.prefix(), c.startAfter(p), CleanupScanPerPrefix)
		if err != nil {
			return res, fmt.Errorf("upload clean-up: list %s: %w", p, err)
		}
		l := listing{prefix: p, more: more}
		for _, o := range objs {
			l.last = o.Key
			if o.Modified.Before(cutoff) {
				l.old = append(l.old, o.Key)
			}
		}
		res.Listed += len(objs)
		res.Old += len(l.old)
		all = append(all, l.old...)
		lists = append(lists, l)
	}

	referenced := map[string]bool{}
	for _, r := range c.Refs {
		for i := 0; i < len(all); i += cleanupRefChunk {
			got, err := r.Refs(ctx, conn, all[i:min(i+cleanupRefChunk, len(all))])
			if err != nil {
				c.Log.ErrorContext(ctx, "upload clean-up: reference query failed, nothing deleted", "refs", r.Name, "err", err.Error())
				return res, errCleanupRefs
			}
			for k := range got {
				referenced[k] = true
			}
		}
	}

	for _, k := range all { // counted before the deletes, so a capped run logs the whole window (review nit)
		if referenced[k] {
			res.Referenced++
		}
	}
	for _, l := range lists {
		deleted, capped := 0, false
		for _, k := range l.old {
			if referenced[k] {
				continue
			}
			if deleted == CleanupDeletePerPrefix {
				capped = true
				break
			}
			if err := c.Store.RemoveObject(ctx, k); err != nil {
				if ctx.Err() != nil {
					return res, ctx.Err()
				}
				res.Failed++
				continue
			}
			deleted++
		}
		if deleted > 0 {
			countDeleted(l.prefix, deleted)
		}
		res.Deleted += deleted
		// Resume after this listing next time, unless the cap stopped the deletes (then the same window again).
		switch {
		case capped:
		case l.more:
			c.setStartAfter(l.prefix, l.last)
		default:
			c.setStartAfter(l.prefix, "")
		}
	}
	return res, nil
}

func (c *UploadCleanup) startAfter(p Purpose) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cursor[p]
}

func (c *UploadCleanup) setStartAfter(p Purpose, key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cursor == nil {
		c.cursor = map[Purpose]string{}
	}
	c.cursor[p] = key
}

// LogResult writes one INFO line with the counts of a run (never a key).
func (c *UploadCleanup) LogResult(ctx context.Context, res CleanupResult) {
	if res.Skipped {
		c.Log.InfoContext(ctx, "upload clean-up skipped: another instance is running it")
		return
	}
	c.Log.InfoContext(ctx, "upload clean-up", "listed", res.Listed, "old", res.Old, "referenced", res.Referenced,
		"deleted", res.Deleted, "failed", res.Failed)
}
