package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// getenv reads the MinIO variables that platform/config does not hold yet (CI-B-007). Tests replace it.
var getenv = os.Getenv

// materialStore builds the object store of evidence materials (FR-CL-5, CI-B-006): MinIO when YT_MINIO_ENDPOINT,
// YT_MINIO_ACCESS_KEY and YT_MINIO_SECRET_KEY are set, in the bucket <ns>-yt-materials. Otherwise, or when the
// endpoint is malformed (logged as an error, never with the secret), materials are refused (claim.NoMaterials) and
// presignUpload answers 503: evidence with a source link still works (architecture 11.3, degrade instead of failing).
func materialStore(nsp ns.NS, log *slog.Logger) (claim.MaterialVerifier, claim.Uploader) {
	cfg := claim.MinIOConfigFromEnv(getenv, nsp.Bucket(claim.MaterialsBucket))
	if !cfg.Configured() {
		log.Warn("materials: object store not configured, evidence materials are refused")
		return claim.NoMaterials{}, nil
	}
	m, err := claim.NewMinIOMaterials(cfg)
	if err != nil {
		log.Error("materials: object store misconfigured, evidence materials are refused", "err", err.Error())
		return claim.NoMaterials{}, nil
	}
	// A missing bucket would look like "no such object" on every material; say it once at startup instead. Not fatal:
	// the bucket may be created after the API starts.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := m.CheckBucket(ctx); err != nil {
		log.Error("materials: object store bucket check failed", "err", err.Error())
	}
	return m, m
}
