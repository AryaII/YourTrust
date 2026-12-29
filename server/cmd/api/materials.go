package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// getenv reads the MinIO variables that platform/config does not hold yet (CI-B-007). Tests replace it.
var getenv = os.Getenv

// bucketCheckTimeout bounds the startup bucket check of materialStore. Tests shorten it.
var bucketCheckTimeout = 2 * time.Second

// materialStore builds the object store of evidence materials (FR-CL-5, CI-B-006): MinIO when YT_MINIO_ENDPOINT,
// YT_MINIO_ACCESS_KEY and YT_MINIO_SECRET_KEY are set, in the bucket <ns>-yt-materials. Otherwise, or when the
// endpoint is malformed (logged as an error, never with the secret), materials are refused (claim.NoMaterials) and
// presignUpload answers 503: evidence with a source link still works (architecture 11.3, degrade instead of failing).
// Browser links are signed for publicURL (config.Config.MinIOPublicURL, integration finding 1), or for
// YT_MINIO_ENDPOINT when it is empty; the server's own calls always use YT_MINIO_ENDPOINT.
func materialStore(nsp ns.NS, publicURL string, log *slog.Logger) (claim.MaterialVerifier, claim.Uploader, claim.CertificationVerifier) {
	cfg := claim.MinIOConfigFromEnv(getenv, nsp.Bucket(claim.MaterialsBucket), publicURL)
	if publicURL != "" && cfg.Bucket != claim.MaterialsBucket {
		// The edge forwards only /yt-materials/ (CI-A-015): links to <ns>-yt-materials on it end at the web site.
		log.Warn("materials: YT_MINIO_PUBLIC_URL is set in a namespace; the edge does not route this bucket",
			"bucket", cfg.Bucket)
	}
	if !cfg.Configured() {
		log.Warn("materials: object store not configured, evidence materials are refused")
		return claim.NoMaterials{}, nil, claim.NoMaterials{}
	}
	m, err := claim.NewMinIOMaterials(cfg)
	if err != nil {
		log.Error("materials: object store misconfigured, evidence materials are refused", "err", err.Error())
		return claim.NoMaterials{}, nil, claim.NoMaterials{}
	}
	// A missing bucket would look like "no such object" on every material; say it once at startup instead. Not fatal:
	// the bucket may be created after the API starts.
	ctx, cancel := context.WithTimeout(context.Background(), bucketCheckTimeout)
	defer cancel()
	if err := m.CheckBucket(ctx); err != nil {
		log.Error("materials: object store bucket check failed", "err", err.Error())
	}
	return m, m, m
}

// bountyMaterials adapts claim's material store to bounty.Materials (CI-C-005 (1), CI-A-004 (4)): module bounty may
// not import claim, so the types and the two error kinds are translated here. With claim.NoMaterials every bounty
// material is refused too.
type bountyMaterials struct{ m claim.MaterialVerifier }

func (b bountyMaterials) Verify(ctx context.Context, userID string, keys []string) ([]bounty.Material, error) {
	ms, err := b.m.Verify(ctx, userID, keys)
	if err != nil {
		return nil, bountyMaterialError(err)
	}
	out := make([]bounty.Material, 0, len(ms))
	for _, m := range ms {
		out = append(out, bounty.Material{Key: m.Key, Mime: m.Mime, Size: m.Size})
	}
	return out, nil
}

func (b bountyMaterials) DownloadURL(ctx context.Context, key string) (string, error) {
	u, err := b.m.DownloadURL(ctx, key)
	if err != nil {
		return "", bountyMaterialError(err)
	}
	return u, nil
}

// bountyMaterialError keeps the cause and adds bounty's error kind, so errors.Is works on either side.
func bountyMaterialError(err error) error {
	switch {
	case errors.Is(err, claim.ErrMaterialInvalid):
		return fmt.Errorf("%w: %w", bounty.ErrMaterialInvalid, err)
	case errors.Is(err, claim.ErrMaterialsUnavailable):
		return fmt.Errorf("%w: %w", bounty.ErrMaterialsUnavailable, err)
	}
	return err
}

// accountCertMaterials adapts claim's certification check to account.CertMaterials (FR-AC-2, CI-B-030 (5)): module
// account may not import claim. The check itself stays in claim, next to the evidence check it shares (prefix,
// owner, stat, size, type, first bytes); only the prefix differs. With claim.NoMaterials every material is
// unavailable.
type accountCertMaterials struct{ m claim.CertificationVerifier }

func (a accountCertMaterials) VerifyCertification(ctx context.Context, userID string, keys []string) error {
	_, err := a.m.VerifyCertification(ctx, userID, keys)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, claim.ErrMaterialInvalid):
		return fmt.Errorf("%w: %w", account.ErrMaterialInvalid, err)
	case errors.Is(err, claim.ErrMaterialsUnavailable):
		return fmt.Errorf("%w: %w", account.ErrMaterialsUnavailable, err)
	}
	return err
}
