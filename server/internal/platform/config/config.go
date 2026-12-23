// Package config loads the process configuration from environment variables (AGENTS.md rule 8: secrets only via env).
// Business numbers are NOT here: they live in the config_params table (docs/conventions.md §10).
package config

import (
	"fmt"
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
	if c.PGDSN == "" {
		return c, fmt.Errorf("YT_PG_DSN is required")
	}
	return c, nil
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
