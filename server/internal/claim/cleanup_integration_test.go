//go:build integration

package claim

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// fakeSweeper is an in-memory bucket.
type fakeSweeper struct {
	mu      sync.Mutex
	objs    map[string]time.Time
	removed []string
}

// hangingSweeper is a view of a fakeSweeper whose ListObjects sends on listing, then waits until release is closed:
// a run that is still in progress.
type hangingSweeper struct {
	*fakeSweeper
	listing, release chan struct{}
}

func (h hangingSweeper) ListObjects(ctx context.Context, prefix, startAfter string, limit int) ([]StoredObject, bool, error) {
	h.listing <- struct{}{}
	select {
	case <-h.release:
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
	return h.fakeSweeper.ListObjects(ctx, prefix, startAfter, limit)
}

func newFakeSweeper() *fakeSweeper { return &fakeSweeper{objs: map[string]time.Time{}} }

func (f *fakeSweeper) put(key string, modified time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objs[key] = modified
}

func (f *fakeSweeper) has(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.objs[key]
	return ok
}

func (f *fakeSweeper) ListObjects(_ context.Context, prefix, startAfter string, limit int) ([]StoredObject, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var keys []string
	for k := range f.objs {
		if strings.HasPrefix(k, prefix) && k > startAfter {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	more := len(keys) > limit
	if more {
		keys = keys[:limit]
	}
	out := make([]StoredObject, 0, len(keys))
	for _, k := range keys {
		out = append(out, StoredObject{Key: k, Modified: f.objs[k]})
	}
	return out, more, nil
}

func (f *fakeSweeper) RemoveObject(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objs, key)
	f.removed = append(f.removed, key)
	return nil
}

func (f *fakeSweeper) removedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.removed)
}

// setRefs is a Referencer over a fixed set (the bounty side in these tests; its query is tested in module bounty).
func setRefs(name string, set map[string]bool) Referencer {
	return Referencer{Name: name, Refs: func(_ context.Context, _ Querier, keys []string) (map[string]bool, error) {
		out := map[string]bool{}
		for _, k := range keys {
			if set[k] {
				out[k] = true
			}
		}
		return out, nil
	}}
}

type cleanupEnv struct {
	h    *harness
	clk  *clock.Fake
	logs *strings.Builder
	mu   *sync.Mutex
}

// newCleanup builds the job on the harness pool with the production reference queries of claim and account and refs
// as the third (bounty) side.
func (e cleanupEnv) newCleanup(store ObjectSweeper, bountySide Referencer) *UploadCleanup {
	return &UploadCleanup{
		Pool: e.h.pool, Store: store, Clock: e.clk, Log: logging.NewTo(lockedWriter{e.mu, e.logs}, "worker", "debug"),
		Refs: []Referencer{
			{Name: "evidence", Refs: ReferencedEvidenceMaterialKeys},
			{Name: "certification", Refs: func(ctx context.Context, q Querier, keys []string) (map[string]bool, error) {
				return account.ReferencedCertificationKeys(ctx, q, keys)
			}},
			bountySide,
		},
	}
}

func newCleanupEnv(t *testing.T, maxConns int32) cleanupEnv {
	h := newHarness(t, maxConns, nil)
	return cleanupEnv{h: h, clk: clock.NewFake(time.Now().UTC().Truncate(time.Second)), logs: &strings.Builder{}, mu: &sync.Mutex{}}
}

// evidenceWithMaterial stores an evidence item whose material is key (through createEvidence), so evidence_materials
// refers to key.
func (e cleanupEnv) evidenceWithMaterial(t *testing.T, key string) {
	u := e.h.user()
	c := testenv.NewClaim(t, e.h.pool, e.h.user(), false).ID
	e.h.mats.mu.Lock()
	e.h.mats.objects[key] = fakeObject{owner: u, mime: "image/png", size: 10}
	e.h.mats.mu.Unlock()
	w := e.h.evidence(u, c, "", map[string]any{"stance": "refute", "body": "截图", "material_keys": []string{key}})
	require.Equal(t, 201, w.Code, w.Body.String())
}

// certificationWith stores a certification request (status st) whose material_keys hold keys.
func (e cleanupEnv) certificationWith(t *testing.T, st string, keys ...string) {
	_, err := e.h.pool.Exec(context.Background(), `INSERT INTO certifications (id, user_id, type, status, material_keys, created_at, updated_at)
		VALUES ($1, $2, 'media', $3, $4, now(), now())`, ids.NewULID(), e.h.user(), st, keys)
	require.NoError(t, err)
}

func objKey(p Purpose) string { return p.Key(ids.NewULID()) }

func deletedMetric(p Purpose) float64 {
	return metrics.Value("yt_unused_uploads_deleted_total", map[string]string{"prefix": string(p)})
}

// TestUploadCleanup_Integration (CI-O-012 (3)): an old object that a record refers to stays (evidence material,
// certification request of any status, bounty submission); an old object nobody refers to goes; a young one stays
// even when nobody refers to it. The counter goes up by the deletions per prefix, and the log holds counts, no key.
func TestUploadCleanup_Integration(t *testing.T) {
	e := newCleanupEnv(t, 0)
	store := newFakeSweeper()
	now := e.clk.Now()
	old, young := now.Add(-UnusedUploadAge-time.Minute), now.Add(-UnusedUploadAge+time.Minute)

	evRef, certRef, certRejected, bountyRef := objKey(PurposeEvidence), objKey(PurposeCertification), objKey(PurposeCertification), objKey(PurposeEvidence)
	evGone, certGone, evYoung, certYoung := objKey(PurposeEvidence), objKey(PurposeCertification), objKey(PurposeEvidence), objKey(PurposeCertification)
	for _, k := range []string{evRef, certRef, certRejected, bountyRef, evGone, certGone} {
		store.put(k, old)
	}
	store.put(evYoung, young)
	store.put(certYoung, young)
	e.evidenceWithMaterial(t, evRef)
	e.certificationWith(t, "approved", certRef)
	e.certificationWith(t, "rejected", certRejected)

	evBefore, certBefore := deletedMetric(PurposeEvidence), deletedMetric(PurposeCertification)
	job := e.newCleanup(store, setRefs("bounty_submission", map[string]bool{bountyRef: true}))
	res, err := job.RunOnce(context.Background())
	require.NoError(t, err)
	job.LogResult(context.Background(), res)

	for _, k := range []string{evRef, certRef, certRejected, bountyRef} {
		assert.True(t, store.has(k), "a referenced old object stays")
	}
	assert.False(t, store.has(evGone), "an unreferenced old evidence upload goes")
	assert.False(t, store.has(certGone), "an unreferenced old certification upload goes")
	assert.True(t, store.has(evYoung), "a young evidence upload stays")
	assert.True(t, store.has(certYoung), "a young certification upload stays")
	assert.Equal(t, 2, res.Deleted)
	assert.Equal(t, 4, res.Referenced)
	assert.False(t, res.Skipped)
	assert.Equal(t, evBefore+1, deletedMetric(PurposeEvidence))
	assert.Equal(t, certBefore+1, deletedMetric(PurposeCertification))

	e.mu.Lock()
	logs := e.logs.String()
	e.mu.Unlock()
	assert.Contains(t, logs, `"deleted":2`)
	for _, k := range []string{evRef, certRef, evGone, certGone, evYoung} {
		assert.NotContains(t, logs, k, "the log holds counts, never a key")
	}
	assert.NotContains(t, logs, "evidence/")
	assert.NotContains(t, logs, "certification/")
}

// TestUploadCleanup_ReferenceQueryFails_Integration: when any of the three reference queries fails, the run deletes
// nothing, also what the queries that did answer would have allowed. The failing side is tried in each position.
func TestUploadCleanup_ReferenceQueryFails_Integration(t *testing.T) {
	e := newCleanupEnv(t, 0)
	failing := Referencer{Name: "broken", Refs: func(context.Context, Querier, []string) (map[string]bool, error) {
		return nil, errors.New("relation does not exist")
	}}
	for pos := 0; pos < 3; pos++ {
		store := newFakeSweeper()
		k := objKey(PurposeEvidence)
		store.put(k, e.clk.Now().Add(-48*time.Hour))
		job := e.newCleanup(store, setRefs("bounty_submission", nil))
		job.Refs[pos] = failing
		res, err := job.RunOnce(context.Background())
		require.Error(t, err, "position %d", pos)
		assert.Zero(t, res.Deleted, "position %d", pos)
		assert.Zero(t, store.removedCount(), "position %d", pos)
		assert.True(t, store.has(k), "position %d", pos)
	}
	// the database itself fails: a cancelled run deletes nothing either
	store := newFakeSweeper()
	k := objKey(PurposeCertification)
	store.put(k, e.clk.Now().Add(-48*time.Hour))
	ctx, cancel := context.WithCancel(context.Background())
	job := e.newCleanup(store, Referencer{Name: "bounty_submission", Refs: func(context.Context, Querier, []string) (map[string]bool, error) {
		cancel()
		return nil, context.Canceled
	}})
	_, err := job.RunOnce(ctx)
	require.Error(t, err)
	assert.True(t, store.has(k))
}

// TestUploadCleanup_OneInstanceAtATime_Integration: while one run holds the lock (its listing waits in the store), a
// second run, here a second job as another worker instance would build it, is skipped and deletes nothing; the
// first then deletes the object once. After it, the lock is free again. On a pool of 2, so the run uses one
// connection only.
func TestUploadCleanup_OneInstanceAtATime_Integration(t *testing.T) {
	e := newCleanupEnv(t, 2)
	store := newFakeSweeper()
	k := objKey(PurposeEvidence)
	store.put(k, e.clk.Now().Add(-48*time.Hour))
	slow := hangingSweeper{fakeSweeper: store, listing: make(chan struct{}, 4), release: make(chan struct{})}

	first := e.newCleanup(slow, setRefs("bounty_submission", nil))
	type out struct {
		res CleanupResult
		err error
	}
	done := make(chan out, 1)
	go func() {
		r, err := first.RunOnce(context.Background())
		done <- out{r, err}
	}()
	select {
	case <-slow.listing:
	case <-time.After(10 * time.Second):
		t.Fatal("the first run never listed")
	}

	second := e.newCleanup(store, setRefs("bounty_submission", nil)) // another instance, same bucket, no hang
	res, err := second.RunOnce(context.Background())
	require.NoError(t, err)
	assert.True(t, res.Skipped, "a second run while the first holds the lock is skipped")
	assert.Zero(t, res.Deleted)
	assert.Zero(t, store.removedCount(), "the skipped run deleted nothing")

	close(slow.release)
	var got out
	select {
	case got = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the first run never finished")
	}
	require.NoError(t, got.err)
	assert.Equal(t, 1, got.res.Deleted)
	assert.Equal(t, []string{k}, store.removed, "deleted once")

	res, err = second.RunOnce(context.Background())
	require.NoError(t, err)
	assert.False(t, res.Skipped, "the lock is free after the first run")
}

// TestUploadCleanup_CapAndCursor_Integration: one run deletes at most CleanupDeletePerPrefix objects per prefix and the
// next run deletes the rest. A listing that stops at CleanupScanPerPrefix resumes after its last key on the next run,
// so unreferenced objects behind a full window of referenced ones are reached.
func TestUploadCleanup_CapAndCursor_Integration(t *testing.T) {
	e := newCleanupEnv(t, 0)
	old := e.clk.Now().Add(-48 * time.Hour)

	store := newFakeSweeper()
	for i := 0; i < CleanupDeletePerPrefix+7; i++ {
		store.put(fmt.Sprintf("evidence/u/%05d", i), old)
	}
	job := e.newCleanup(store, setRefs("bounty_submission", nil))
	res, err := job.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, CleanupDeletePerPrefix, res.Deleted)
	res, err = job.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 7, res.Deleted)
	assert.Equal(t, CleanupDeletePerPrefix+7, store.removedCount())

	store = newFakeSweeper()
	referenced := map[string]bool{}
	for i := 0; i < CleanupScanPerPrefix; i++ { // a full window of referenced objects first in key order
		k := fmt.Sprintf("certification/a/%05d", i)
		store.put(k, old)
		referenced[k] = true
	}
	late := "certification/z/late"
	store.put(late, old)
	job = e.newCleanup(store, setRefs("bounty_submission", referenced))
	res, err = job.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Zero(t, res.Deleted, "the first window holds only referenced objects")
	assert.True(t, store.has(late))
	res, err = job.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, res.Deleted, "the next run resumes after the first window")
	assert.False(t, store.has(late))
	res, err = job.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, CleanupScanPerPrefix, res.Listed, "after the end of the listing it starts again from the first key")
}
