package main

import (
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// claimSearcher builds the Elasticsearch searcher of searchClaims (NFR-ES) on the alias <ns>_yt_claims. No URL, or a
// URL the client refuses, leaves search on PostgreSQL (nil; E36). An ES that is down at startup is not an error:
// the first failed search trips the claim module's breaker and searches use pg_trgm until ES answers again.
func claimSearcher(esURL string, pool *pgxpool.Pool, nsp ns.NS, log *slog.Logger) claim.Searcher {
	if esURL == "" {
		log.Warn("search: YT_ES_URL empty, keyword search uses PostgreSQL only")
		return nil
	}
	es, err := claim.NewESClient(esURL)
	if err != nil {
		log.Error("search: Elasticsearch misconfigured, keyword search uses PostgreSQL only", "err", err.Error())
		return nil
	}
	return claim.ESSearcher{ES: es, Alias: claim.ClaimsAlias(nsp), Pool: pool}
}
