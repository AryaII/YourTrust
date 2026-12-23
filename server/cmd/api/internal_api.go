package main

// internal_api.go: the internal read-only API that ai-service calls (api/internal.openapi.yaml, CI-D-001 (1)(2)).
// One group, /internal/ai, behind one X-Internal-Token check; each owner module registers its own route on it
// (claim: getClaimEvidenceSnapshot; bounty, agent A: getPrecheckInput). The check lives here, not in a module, so a
// module never imports another for it. Nginx does not route /internal/ to the server.

import (
	"crypto/sha256"
	"crypto/subtle"
	"log/slog"
	"net/http"
	"os"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
)

// HeaderInternalToken carries the shared secret of ai-service (securitySchemes.internalToken).
const HeaderInternalToken = "X-Internal-Token"

// internalTokenEnv names the shared secret. It is read here, not through config.Config (platform/config is agent
// A's); move it there when A's route joins the group. Never logged.
const internalTokenEnv = "AI_SERVICE_TOKEN"

// requireInternalToken refuses (401 UNAUTHORIZED) a request whose X-Internal-Token is not token, and every request
// when token is empty. The two values are compared as SHA-256 digests in constant time, so neither the content nor
// the length of the secret shows in the timing.
func requireInternalToken(token string) gin.HandlerFunc {
	want := sha256.Sum256([]byte(token))
	return func(c *gin.Context) {
		got := sha256.Sum256([]byte(c.GetHeader(HeaderInternalToken)))
		if token == "" || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			claim.WriteInternalError(c, http.StatusUnauthorized, claim.InternalUnauthorized,
				"missing or wrong X-Internal-Token, or no token configured")
			return
		}
		c.Next()
	}
}

// mountInternal adds /internal/ai with the token check and every module's internal route to e.
func mountInternal(e gin.IRouter, token string, pool *pgxpool.Pool, clk clock.Clock, log *slog.Logger) {
	if token == "" {
		log.Warn("internal API: " + internalTokenEnv + " is not set; every /internal/ai request is refused")
	}
	g := e.Group("/internal/ai", requireInternalToken(token))
	claim.RegisterInternal(g, claim.Deps{Pool: pool, Clock: clk, Log: log})
}

// internalToken reads the shared secret from the environment.
func internalToken() string { return os.Getenv(internalTokenEnv) }
