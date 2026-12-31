package main

// Agent B: the clean-up of unused uploads (CI-O-012 (3), docs/deferred.md row 5). Registered from init; main.go is
// not edited.

import (
	"context"
	"os"
	"time"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// uploadCleanupEvery is the period of the job (CI-O-012 (3): every hour).
const uploadCleanupEvery = time.Hour

// uploadCleanupTimeout bounds one run, so a store that stops answering cannot keep the run's pool connection.
const uploadCleanupTimeout = 10 * time.Minute

// jobUploadCleanup is the name of the job.
const jobUploadCleanup = "upload-cleanup"

func init() {
	register(Job{Name: jobUploadCleanup, Run: runUploadCleanup})
}

// uploadRefs are the three modules whose records refer to uploads. A module added later that stores upload keys must
// be listed here, or the job would delete its objects.
func uploadRefs() []claim.Referencer {
	return []claim.Referencer{
		{Name: "evidence", Refs: claim.ReferencedEvidenceMaterialKeys},
		{Name: "certification", Refs: func(ctx context.Context, q claim.Querier, keys []string) (map[string]bool, error) {
			return account.ReferencedCertificationKeys(ctx, q, keys)
		}},
		{Name: "bounty_submission", Refs: func(ctx context.Context, q claim.Querier, keys []string) (map[string]bool, error) {
			return bounty.ReferencedMaterialKeys(ctx, q, keys)
		}},
	}
}

// runUploadCleanup runs claim.UploadCleanup at start and then every uploadCleanupEvery until ctx ends. Without a
// configured object store it logs once and stays idle. A failed run is logged and retried at the next tick.
func runUploadCleanup(ctx context.Context, d Deps) error {
	log := d.Log.With("job", jobUploadCleanup)
	mc := claim.MinIOConfigFromEnv(os.Getenv, ns.NS(d.Cfg.NS).Bucket(claim.MaterialsBucket), d.Cfg.MinIOPublicURL)
	if !mc.Configured() {
		log.Warn("upload clean-up: object store not configured, the job is idle")
		<-ctx.Done()
		return ctx.Err()
	}
	store, err := claim.NewMinIOMaterials(mc)
	if err != nil {
		log.Error("upload clean-up: object store misconfigured, the job is idle", "err", err.Error())
		<-ctx.Done()
		return ctx.Err()
	}
	job := &claim.UploadCleanup{Pool: d.Pool, Store: store, Refs: uploadRefs(), Clock: clock.Real{}, Log: log}
	for {
		rctx, cancel := context.WithTimeout(ctx, uploadCleanupTimeout)
		res, err := job.RunOnce(rctx)
		cancel()
		switch {
		case err != nil && ctx.Err() == nil:
			log.ErrorContext(ctx, "upload clean-up failed", "err", err.Error(), "deleted", res.Deleted)
		case err == nil:
			job.LogResult(ctx, res)
		}
		t := time.NewTimer(uploadCleanupEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}
