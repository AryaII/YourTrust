// Package gateway holds the checks for the edge Nginx (NFR-GW, PRD 9 网关; architecture §4).
//
// The gateway itself is configuration, not Go: infra/nginx/nginx.conf (reverse proxy, rate limits with 429, TLS
// termination, gzip, admin IP allow list) and infra/nginx/gen-cert.sh (self-signed dev certificate). Agents cannot
// run Docker, so the TestNfrGw_* tests in this package parse nginx.conf and check it against the contracts:
// every OpenAPI path reaches the API upstream under a rate limit, the limits equal the seeded config_params, the
// error bodies Nginx writes itself are the standard body with the platform wording, and the TLS files match
// docker-compose.yml and gen-cert.sh. The running gateway is proved by `make smoke` (CI job compose-smoke).
package gateway
