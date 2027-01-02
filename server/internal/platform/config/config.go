// Package config loads the process configuration from environment variables (AGENTS.md rule 8: secrets only via env).
// Business numbers are NOT here: they live in the config_params table (docs/conventions.md §10).
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the static, process-level configuration. Every field maps to one variable in .env.example.
type Config struct {
	Service         string        // api-server | worker (log field `service`)
	Env             string        // YT_ENV: dev | ci | prod
	NS              string        // YT_NS: dev namespace (docs/conventions.md §13); empty in CI and production
	HTTPAddr        string        // YT_HTTP_ADDR
	LogLevel        string        // YT_LOG_LEVEL: debug | info | warn | error
	PGDSN           string        // YT_PG_DSN
	RedisAddr       string        // YT_REDIS_ADDR
	RedisUsername   string        // YT_REDIS_USERNAME (ACL user of the namespace; empty = default user)
	RedisPassword   string        // YT_REDIS_PASSWORD
	KafkaBrokers    []string      // YT_KAFKA_BROKERS, comma separated
	ESURL           string        // YT_ES_URL
	MinIOEndpoint   string        // YT_MINIO_ENDPOINT
	MigrationsDir   string        // YT_MIGRATIONS_DIR
	ShutdownTimeout time.Duration // YT_SHUTDOWN_TIMEOUT (seconds or Go duration)
	ReadyTimeout    time.Duration // YT_READY_TIMEOUT: per-dependency timeout of /readyz
	JWTSecret       string        // YT_JWT_SECRET: HS256 key of the access token (secret, never logged)
	GatewaySecret   string        // YT_GATEWAY_SECRET: HMAC key of the mock payment gateway callback (secret, never logged)
	MockGatewayURL  string        // YT_MOCK_GATEWAY_URL: base of TopupOrder.pay_url (the mock gateway page)
	// AIServiceToken is AI_SERVICE_TOKEN, the X-Internal-Token shared with ai-service (api/internal.openapi.yaml,
	// CI-B-012 (3)); secret, never logged. Empty is allowed and means every /internal/ai request is refused.
	AIServiceToken string
	// MockGateway serves the mock payment page (CI-C-004 (1)). Fail closed: only YT_ENV exactly "dev" or "ci" turns
	// it on; an unset, empty or unknown YT_ENV counts as production, even though Env then defaults to "dev".
	MockGateway bool
	// Production is true unless YT_ENV is exactly "dev" or "ci" (fail closed, the same rule as MockGateway).
	Production bool
	// MinIOPublicURL is YT_MINIO_PUBLIC_URL: the origin (scheme, host, optional port; no path) that presigned material
	// links are signed for, i.e. the address the browser uses (CI-B-006 (4)). With compose that is the Nginx edge, e.g.
	// https://localhost, which proxies /yt-materials/ to MinIO unchanged. Stored as the browser sends Host (lower case, no
	// default port, no trailing slash; normalizeOrigin). Empty means
	// "sign for MinIOEndpoint" (today's behaviour). The API server and the worker validate it with CheckMinIOPublicURL.
	MinIOPublicURL string
	// DebugAddr is YT_DEBUG_ADDR (CI-O-007): the address of the pprof listener (platform/debugsrv), for example
	// 127.0.0.1:6060. Empty (the default) means off. Load refuses a value when Production is true.
	DebugAddr string
	// MetricsAddr is YT_METRICS_ADDR (CI-O-010): the address of the Prometheus listener (platform/metrics), for example
	// 127.0.0.1:9100 or :9100 inside the compose network. Empty (the default) means off. Allowed in every YT_ENV.
	MetricsAddr string
	// CertDetailKey is YT_CERT_DETAIL_KEY (CI-B-030 (2); added by a2, the one exception to the ownership of this
	// package): base64 of the 32-byte AES-256-GCM key of certifications.detail_enc. Secret, never logged. Read it with
	// CertDetailKeyBytes.
	CertDetailKey string
	// AdminTOTPKey is YT_ADMIN_TOTP_KEY (CI-A-035 (2), migration 0022): base64 of the 32-byte AES-256-GCM key that
	// seals admin_second_factors.secret_enc. A key of its own, never YT_CERT_DETAIL_KEY. Secret, never logged. Read it
	// with AdminTOTPKeyBytes.
	AdminTOTPKey string
}

// DevAdminTOTPKey is the fixed key of admin_second_factors.secret_enc when YT_ADMIN_TOTP_KEY is empty and YT_ENV is
// dev or ci. It is public (it is in the repository): a TOTP secret sealed with it is not protected.
const DevAdminTOTPKey = "yourtrust-dev-admin-totp-key-32b" // gitleaks:allow

// AdminTOTPKeyBytes returns the key of admin_second_factors.secret_enc by the rules of CertDetailKeyBytes: standard
// base64 of exactly 32 bytes; empty in dev or ci gives DevAdminTOTPKey and a warning to log once; empty in any other
// environment, or a malformed value anywhere, is an error and the API server refuses to start. Neither the warning
// nor the error contains the value.
func (c Config) AdminTOTPKeyBytes() (key []byte, warning string, err error) {
	v := strings.TrimSpace(c.AdminTOTPKey)
	if v == "" {
		if c.Production {
			return nil, "", errors.New("YT_ADMIN_TOTP_KEY is required outside dev and ci: base64 of a 32-byte key (openssl rand -base64 32)")
		}
		return []byte(DevAdminTOTPKey), "YT_ADMIN_TOTP_KEY is empty: admin TOTP secrets are sealed with the public development key", nil
	}
	k, err := base64.StdEncoding.DecodeString(v)
	if err != nil || len(k) != 32 {
		return nil, "", errors.New("YT_ADMIN_TOTP_KEY must be standard base64 of exactly 32 bytes")
	}
	return k, "", nil
}

// DevCertDetailKey is the fixed AES-256 key of certifications.detail_enc when YT_CERT_DETAIL_KEY is empty and YT_ENV
// is dev or ci (CI-B-030 (2)). It is public (it is in the repository): anything encrypted with it is not protected.
const DevCertDetailKey = "yourtrust-dev-cert-detail-key-32" // gitleaks:allow

// CertDetailKeyBytes returns the key of certifications.detail_enc (CI-B-030 (2)). YT_CERT_DETAIL_KEY must be standard
// base64 of exactly 32 bytes. Empty: in dev or ci the result is DevCertDetailKey with a warning to log once; in any
// other environment (Production) an error, and the API server refuses to start. A value that is set but is not 32
// bytes of base64 is an error everywhere. Neither the warning nor the error contains the value.
func (c Config) CertDetailKeyBytes() (key []byte, warning string, err error) {
	v := strings.TrimSpace(c.CertDetailKey)
	if v == "" {
		if c.Production {
			return nil, "", errors.New("YT_CERT_DETAIL_KEY is required outside dev and ci: base64 of a 32-byte key (openssl rand -base64 32)")
		}
		return []byte(DevCertDetailKey), "YT_CERT_DETAIL_KEY is empty: certification details are encrypted with the public development key", nil
	}
	k, err := base64.StdEncoding.DecodeString(v)
	if err != nil || len(k) != 32 {
		return nil, "", errors.New("YT_CERT_DETAIL_KEY must be standard base64 of exactly 32 bytes")
	}
	return k, "", nil
}

// DefaultMockGatewayURL is the default of YT_MOCK_GATEWAY_URL and the route prefix of the mock payment page
// (ledger.MockGatewayPath). The page is always mounted at this prefix, so YT_MOCK_GATEWAY_URL may only change the
// origin in front of it (for example https://localhost:8443/mock-gateway/topup), never the path.
const DefaultMockGatewayURL = "/mock-gateway/topup"

// MockGatewayEnvs are the YT_ENV values that serve the mock payment page.
var MockGatewayEnvs = map[string]bool{"dev": true, "ci": true}

// Load reads the environment. svc is the log `service` value of the calling binary.
func Load(svc string) (Config, error) {
	return load(svc, os.Getenv)
}

func load(svc string, get func(string) string) (Config, error) {
	c := Config{
		Service:        svc,
		Env:            def(get("YT_ENV"), "dev"),
		NS:             get("YT_NS"),
		HTTPAddr:       def(get("YT_HTTP_ADDR"), ":8080"),
		LogLevel:       def(get("YT_LOG_LEVEL"), "info"),
		PGDSN:          get("YT_PG_DSN"),
		RedisAddr:      def(get("YT_REDIS_ADDR"), "localhost:6379"),
		RedisUsername:  get("YT_REDIS_USERNAME"),
		RedisPassword:  get("YT_REDIS_PASSWORD"),
		KafkaBrokers:   splitList(def(get("YT_KAFKA_BROKERS"), "localhost:9092")),
		ESURL:          def(get("YT_ES_URL"), "http://localhost:9200"),
		MinIOEndpoint:  def(get("YT_MINIO_ENDPOINT"), "localhost:9000"),
		MigrationsDir:  def(get("YT_MIGRATIONS_DIR"), "../db/migrations"),
		JWTSecret:      get("YT_JWT_SECRET"),
		GatewaySecret:  get("YT_GATEWAY_SECRET"),
		MockGatewayURL: def(get("YT_MOCK_GATEWAY_URL"), DefaultMockGatewayURL),
		AIServiceToken: get("AI_SERVICE_TOKEN"),
		MockGateway:    MockGatewayEnvs[get("YT_ENV")],
		Production:     !MockGatewayEnvs[get("YT_ENV")],
		MinIOPublicURL: normalizeOrigin(get("YT_MINIO_PUBLIC_URL")),
		DebugAddr:      strings.TrimSpace(get("YT_DEBUG_ADDR")),
		MetricsAddr:    strings.TrimSpace(get("YT_METRICS_ADDR")),
		CertDetailKey:  get("YT_CERT_DETAIL_KEY"),
		AdminTOTPKey:   get("YT_ADMIN_TOTP_KEY"),
	}
	var err error
	if c.ShutdownTimeout, err = duration(get, "YT_SHUTDOWN_TIMEOUT", 15*time.Second); err != nil {
		return c, err
	}
	if c.ReadyTimeout, err = duration(get, "YT_READY_TIMEOUT", 2*time.Second); err != nil {
		return c, err
	}
	if c.NS != "" && !ValidNS(c.NS) {
		return c, fmt.Errorf("YT_NS %q: must match [a-z][a-z0-9]{1,15}", c.NS)
	}
	if c.DebugAddr != "" && c.Production {
		return c, errors.New("YT_DEBUG_ADDR is set but YT_ENV is not dev or ci: pprof is served in dev and ci only; unset YT_DEBUG_ADDR")
	}
	if c.PGDSN == "" {
		return c, fmt.Errorf("YT_PG_DSN is required")
	}
	return c, nil
}

// normalizeOrigin writes an origin the way a browser sends it in the Host header, which SigV4 signs: scheme and host
// in lower case, no default port (:443 for https, :80 for http), no trailing slash. Anything it cannot read as an
// http(s) origin comes back trimmed only, for CheckMinIOPublicURL to refuse.
func normalizeOrigin(v string) string {
	v = strings.TrimSuffix(strings.TrimSpace(v), "/")
	u, err := url.Parse(v)
	if err != nil {
		return v
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Opaque != "" || u.User != nil || u.Path != "" ||
		u.RawQuery != "" || u.ForceQuery || strings.Contains(v, "#") {
		return v
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if strings.Contains(host, ":") {
		host = "[" + host + "]" // IPv6 literal
	}
	if port != "" && !(scheme == "https" && port == "443") && !(scheme == "http" && port == "80") {
		host += ":" + port
	} else if port == "" && strings.HasSuffix(u.Host, ":") {
		host += ":" // keep the empty port for CheckMinIOPublicURL to refuse
	}
	return scheme + "://" + host
}

// CheckMinIOPublicURL validates YT_MINIO_PUBLIC_URL. The API server and the worker call it before they start; Load
// does not, so `api migrate` keeps working where the variable is not set. A value that is set must be http or https
// with a host and nothing else: no path, query, fragment or user info (the signer appends /<bucket>/<key>). In
// production it is required and must be https (an https page may not load an http link: mixed content). Elsewhere
// empty is allowed and comes back as a warning to log: links are then signed for MinIOEndpoint.
func (c Config) CheckMinIOPublicURL() (warning string, err error) {
	v := c.MinIOPublicURL
	if v == "" {
		if c.Production {
			return "", errors.New("YT_MINIO_PUBLIC_URL is required in production: the https origin browsers reach the materials bucket through")
		}
		return "YT_MINIO_PUBLIC_URL is empty: material links are signed for YT_MINIO_ENDPOINT, which a browser may not reach", nil
	}
	u, err := url.Parse(v)
	if err != nil {
		return "", fmt.Errorf("YT_MINIO_PUBLIC_URL %q: %w", v, err)
	}
	switch {
	case u.Scheme != "http" && u.Scheme != "https":
		return "", fmt.Errorf("YT_MINIO_PUBLIC_URL %q: scheme must be http or https", v)
	case u.Hostname() == "":
		return "", fmt.Errorf("YT_MINIO_PUBLIC_URL %q: host missing", v)
	case u.User != nil || u.Opaque != "" || u.Path != "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(v, "#"):
		return "", fmt.Errorf("YT_MINIO_PUBLIC_URL %q: scheme, host and optional port only", v)
	case c.Production && u.Scheme != "https":
		return "", fmt.Errorf("YT_MINIO_PUBLIC_URL %q: must be https in production", v)
	}
	if p := u.Port(); p != "" || strings.HasSuffix(u.Host, ":") {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("YT_MINIO_PUBLIC_URL %q: bad port", v)
		}
	}
	return "", nil
}

// ValidNS reports whether s is a legal namespace name: [a-z][a-z0-9]{1,15} (same rule as infra/ns/ns-create.sh).
func ValidNS(s string) bool {
	if len(s) < 2 || len(s) > 16 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for _, r := range s[1:] {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

func def(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func duration(get func(string) string, key string, d time.Duration) (time.Duration, error) {
	v := get(key)
	if v == "" {
		return d, nil
	}
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(n) * time.Second, nil
	}
	x, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return x, nil
}
