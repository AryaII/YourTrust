package claim

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// Object storage of evidence materials (FR-CL-5, CI-B-006 (4), owner decision 2026-12-22).
const (
	// MaterialsBucket is the bucket name before the namespace prefix (ns.Bucket; infra/ns creates <ns>-yt-materials).
	MaterialsBucket = "yt-materials"
	// LinkTTL is the life of an upload link and of a download link (CI-B-006 (4): 15 minutes).
	LinkTTL = 15 * time.Minute
	// DefaultRegion is MinIO's default region. Setting it explicitly means signing never asks the server for the
	// bucket location (MaterialVerifier.DownloadURL must be local).
	DefaultRegion = "us-east-1"
	// VerifyTimeout bounds one Verify call (stat and the first bytes of up to 5 objects): it runs while the request's
	// idempotency key row and one pool connection are held.
	VerifyTimeout = 3 * time.Second
	sniffBytes    = 512
)

// Purpose is what an uploaded object is for (PresignRequest.purpose, CI-B-030 (5)). It decides the key prefix, and
// the prefix decides who may use the key: createEvidence and bounty submissions take evidence keys only, a
// certification request certification keys only, and download links are signed for evidence keys only. So no module
// has to ask another which keys it has used.
type Purpose string

const (
	PurposeEvidence      Purpose = "evidence"      // the default: evidence/<user_id>/<ulid>, readable through download links
	PurposeCertification Purpose = "certification" // certification/<user_id>/<ulid>: moderators only, never signed for download
)

// prefix is the key prefix of p.
func (p Purpose) prefix() string { return string(p) + "/" }

// ParsePurpose maps a PresignRequest.purpose value to a Purpose; an unknown value is false.
func ParsePurpose(s string) (Purpose, bool) {
	switch Purpose(s) {
	case PurposeEvidence, PurposeCertification:
		return Purpose(s), true
	}
	return "", false
}

// MaterialMIMEs are the accepted material types (PresignRequest.mime, evidence_materials.mime).
var MaterialMIMEs = map[string]bool{"image/jpeg": true, "image/png": true, "image/webp": true, "application/pdf": true}

// MaterialKey returns a new evidence object key for userID: evidence/<user_id>/<ulid> (CI-B-006 (4)).
func MaterialKey(userID string) string { return PurposeEvidence.Key(userID) }

// Key returns a new object key of purpose p for userID: <purpose>/<user_id>/<ulid> (CI-B-030 (5)).
func (p Purpose) Key(userID string) string { return p.prefix() + userID + "/" + ids.NewULID() }

// keyOwner returns the user id of an evidence key (evidence/<user_id>/<ulid>), or false.
func keyOwner(key string) (string, bool) { return PurposeEvidence.owner(key) }

// owner returns the user id of a key of the form <purpose>/<user_id>/<ulid>, or false. The uploader is taken from the
// prefix only (CI-B-006 (4)): presignUpload never signs a key outside the caller's prefix.
func (p Purpose) owner(key string) (string, bool) {
	rest, ok := strings.CutPrefix(key, p.prefix())
	if !ok {
		return "", false
	}
	user, id, ok := strings.Cut(rest, "/")
	if !ok || !ids.ValidULID(user) || !ids.ValidULID(id) {
		return "", false
	}
	return user, true
}

// MinIOConfig is the object-store configuration. Secrets come from the environment only (AGENTS.md rule 8).
type MinIOConfig struct {
	Endpoint string // YT_MINIO_ENDPOINT: the address the server calls (host:port, or http(s)://host:port)
	// PublicURL is the origin signed into browser links: config.Config.MinIOPublicURL (YT_MINIO_PUBLIC_URL, e.g. the
	// Nginx edge https://localhost, which passes /yt-materials/ to MinIO with the browser's Host). Empty means Endpoint.
	PublicURL string
	AccessKey string // YT_MINIO_ACCESS_KEY
	SecretKey string // YT_MINIO_SECRET_KEY (never logged)
	Region    string // YT_MINIO_REGION (default DefaultRegion)
	Bucket    string // ns.Bucket(MaterialsBucket)
}

// MinIOConfigFromEnv reads the MinIO variables with get (os.Getenv in cmd/api). publicURL is
// config.Config.MinIOPublicURL, already normalised by config.Load and checked by config.CheckMinIOPublicURL before
// the server starts. platform/config holds only it and YT_MINIO_ENDPOINT; the other variables are read here until it
// holds them (CI-B-007).
func MinIOConfigFromEnv(get func(string) string, bucket, publicURL string) MinIOConfig {
	c := MinIOConfig{
		Endpoint: get("YT_MINIO_ENDPOINT"), PublicURL: publicURL,
		AccessKey: get("YT_MINIO_ACCESS_KEY"), SecretKey: get("YT_MINIO_SECRET_KEY"), Region: get("YT_MINIO_REGION"),
		Bucket: bucket,
	}
	if c.PublicURL == "" {
		c.PublicURL = c.Endpoint
	}
	if c.Region == "" {
		c.Region = DefaultRegion
	}
	return c
}

// Configured reports whether the store can be used (an endpoint and both credentials).
func (c MinIOConfig) Configured() bool {
	return c.Endpoint != "" && c.AccessKey != "" && c.SecretKey != "" && c.Bucket != ""
}

// endpoint splits "http(s)://host:port" or a bare "host:port" (http) into minio-go's host and Secure flag.
func endpoint(s string) (host string, secure bool, err error) {
	if !strings.Contains(s, "://") {
		return s, false, nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || (u.Path != "" && u.Path != "/") {
		return "", false, fmt.Errorf("minio endpoint %q: want http(s)://host[:port]", s)
	}
	return u.Host, u.Scheme == "https", nil
}

// MinIOMaterials is the production MaterialVerifier and upload presigner. api talks to MinIO on the internal endpoint
// (bucket check, stat, read); pub only signs links for browsers on the public URL (scheme, host and port from it) and
// never sends a request: the region is set and lookups are path-style, so a link is <public URL>/<bucket>/<key>.
type MinIOMaterials struct {
	api, pub *minio.Client
	bucket   string
	timeout  time.Duration
}

// NewMinIOMaterials builds the store. It does not contact MinIO; CheckBucket does.
func NewMinIOMaterials(c MinIOConfig) (*MinIOMaterials, error) {
	if !c.Configured() {
		return nil, errors.New("minio: endpoint, access key, secret key and bucket are required")
	}
	client := func(ep string) (*minio.Client, error) {
		host, secure, err := endpoint(ep)
		if err != nil {
			return nil, err
		}
		return minio.New(host, &minio.Options{
			Creds: credentials.NewStaticV4(c.AccessKey, c.SecretKey, ""), Secure: secure,
			Region: c.Region, BucketLookup: minio.BucketLookupPath,
		})
	}
	api, err := client(c.Endpoint)
	if err != nil {
		return nil, err
	}
	pub, err := client(c.PublicURL)
	if err != nil {
		return nil, err
	}
	return &MinIOMaterials{api: api, pub: pub, bucket: c.Bucket, timeout: VerifyTimeout}, nil
}

// Upload is a signed upload link (PresignResponse).
type Upload struct {
	Key     string
	URL     string
	Headers map[string]string
	Expires time.Duration
}

// PresignUpload signs a PUT of exactly size bytes of type mime to a new key of purpose under userID's prefix. Content-Type,
// Content-Length and If-None-Match: * are signed headers: MinIO refuses an upload of another type or size, and a
// second PUT to the same key (412), so once Verify has looked at the object nobody can swap its bytes during the
// rest of the link's life (review finding). Verify checks type and size again.
func (m *MinIOMaterials) PresignUpload(ctx context.Context, userID string, purpose Purpose, mime string, size int64) (Upload, error) {
	if _, ok := ParsePurpose(string(purpose)); !ok {
		return Upload{}, fmt.Errorf("presign upload: unknown purpose %q", purpose)
	}
	key := purpose.Key(userID)
	h := http.Header{}
	h.Set("Content-Type", mime)
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	h.Set("If-None-Match", "*")
	u, err := m.pub.PresignHeader(ctx, http.MethodPut, m.bucket, key, LinkTTL, nil, h)
	if err != nil {
		return Upload{}, fmt.Errorf("presign upload: %w", err)
	}
	return Upload{
		Key: key, URL: u.String(), Headers: map[string]string{"Content-Type": mime, "If-None-Match": "*"}, Expires: LinkTTL,
	}, nil
}

// CheckBucket reports whether the bucket exists. Call it at startup: a HEAD on an object in a missing bucket is a
// 404 without a body, which minio-go reports as NoSuchKey, so Verify alone would call it an invalid material.
func (m *MinIOMaterials) CheckBucket(ctx context.Context) error {
	ok, err := m.api.BucketExists(ctx, m.bucket)
	if err != nil {
		return fmt.Errorf("minio bucket %s: %w", m.bucket, err)
	}
	if !ok {
		return fmt.Errorf("minio bucket %s does not exist", m.bucket)
	}
	return nil
}

// ListObjects implements ObjectSweeper (the clean-up job): at most limit objects under prefix, in key order, after
// startAfter. Stopping early cancels the listing, so minio-go's goroutine ends.
func (m *MinIOMaterials) ListObjects(ctx context.Context, prefix, startAfter string, limit int) ([]StoredObject, bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var out []StoredObject
	for o := range m.api.ListObjects(ctx, m.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true, StartAfter: startAfter}) {
		if o.Err != nil {
			return nil, false, fmt.Errorf("minio list %s: %w", prefix, o.Err)
		}
		if len(out) == limit {
			return out, true, nil
		}
		out = append(out, StoredObject{Key: o.Key, Modified: o.LastModified})
	}
	if err := ctx.Err(); err != nil { // a cancelled listing closes the channel without an error entry
		return nil, false, err
	}
	return out, false, nil
}

// RemoveObject implements ObjectSweeper: one delete, bounded by the store timeout. MinIO answers a missing key with
// success.
func (m *MinIOMaterials) RemoveObject(ctx context.Context, key string) error {
	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	if err := m.api.RemoveObject(ctx, m.bucket, key, minio.RemoveObjectOptions{}); err != nil {
		return fmt.Errorf("minio remove: %w", err)
	}
	return nil
}

// Verify implements MaterialVerifier for evidence keys (createEvidence, bounty submissions).
func (m *MinIOMaterials) Verify(ctx context.Context, userID string, keys []string) ([]Material, error) {
	return m.verify(ctx, PurposeEvidence, userID, keys)
}

// VerifyCertification implements CertificationVerifier: the checks of Verify, for certification keys.
func (m *MinIOMaterials) VerifyCertification(ctx context.Context, userID string, keys []string) ([]Material, error) {
	return m.verify(ctx, PurposeCertification, userID, keys)
}

// verify: each key must be under userID's prefix of purpose, exist, be 1 byte to MaxMaterialBytes, carry an accepted
// type, and start with the bytes of that type (the stored Content-Type alone is the uploader's word). A key of
// another purpose or user, a missing object or a failed check is ErrMaterialInvalid; MinIO unreachable or slower than
// the timeout is ErrMaterialsUnavailable.
func (m *MinIOMaterials) verify(ctx context.Context, purpose Purpose, userID string, keys []string) ([]Material, error) {
	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	out := make([]Material, 0, len(keys))
	for i, key := range keys {
		if owner, ok := purpose.owner(key); !ok || owner != userID {
			return nil, fmt.Errorf("material %d: not the caller's key: %w", i, ErrMaterialInvalid)
		}
		st, err := m.api.StatObject(ctx, m.bucket, key, minio.StatObjectOptions{})
		if err != nil {
			return nil, storeError(i, err)
		}
		mime := strings.ToLower(strings.TrimSpace(strings.Split(st.ContentType, ";")[0]))
		if !MaterialMIMEs[mime] || st.Size < 1 || st.Size > MaxMaterialBytes {
			return nil, fmt.Errorf("material %d: type or size: %w", i, ErrMaterialInvalid)
		}
		head, err := m.head(ctx, key, st.Size, st.ETag)
		if err != nil {
			return nil, storeError(i, err)
		}
		if sniff(head) != mime {
			return nil, fmt.Errorf("material %d: content is not %s: %w", i, mime, ErrMaterialInvalid)
		}
		out = append(out, Material{Key: key, Mime: mime, Size: st.Size})
	}
	return out, nil
}

// head reads the first sniffBytes bytes of key, of the version whose ETag the stat saw (so the size and type checked
// and the bytes sniffed belong to the same object).
func (m *MinIOMaterials) head(ctx context.Context, key string, size int64, etag string) ([]byte, error) {
	opts := minio.GetObjectOptions{}
	if err := opts.SetRange(0, min(size, sniffBytes)-1); err != nil {
		return nil, err
	}
	if err := opts.SetMatchETag(etag); err != nil {
		return nil, err
	}
	obj, err := m.api.GetObject(ctx, m.bucket, key, opts)
	if err != nil {
		return nil, err
	}
	defer func() { _ = obj.Close() }()
	return io.ReadAll(io.LimitReader(obj, sniffBytes))
}

// sniff returns the accepted type that b starts with, or "". WebP is RIFF....WEBP (http.DetectContentType knows it
// too, but the check is spelled out so it does not depend on the Go version).
func sniff(b []byte) string {
	switch t := http.DetectContentType(b); {
	case t == "image/jpeg", t == "image/png", t == "application/pdf":
		return t
	case len(b) >= 12 && string(b[0:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "image/webp"
	}
	return ""
}

// storeError: a missing object is the client's mistake (ErrMaterialInvalid); anything else means the store cannot
// answer now (ErrMaterialsUnavailable), including the timeout.
func storeError(i int, err error) error {
	if minio.ToErrorResponse(err).Code == "NoSuchKey" {
		return fmt.Errorf("material %d: no such object: %w", i, ErrMaterialInvalid)
	}
	return fmt.Errorf("material %d: %w: %w", i, err, ErrMaterialsUnavailable)
}

// DownloadURL implements MaterialVerifier: a GET link valid LinkTTL, signed for the public URL. With the region
// set it is local signing only (no request to MinIO). Only evidence keys are signed (CI-B-030 (5)): a certification
// material, or any other key, is ErrMaterialInvalid and never gets a link.
func (m *MinIOMaterials) DownloadURL(ctx context.Context, key string) (string, error) {
	if _, ok := keyOwner(key); !ok {
		return "", fmt.Errorf("presign download: not an evidence key: %w", ErrMaterialInvalid)
	}
	u, err := m.pub.PresignedGetObject(ctx, m.bucket, key, LinkTTL, nil)
	if err != nil {
		return "", fmt.Errorf("presign download: %w", err)
	}
	return u.String(), nil
}
