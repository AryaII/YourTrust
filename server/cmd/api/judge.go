package main

import (
	"log/slog"
	"net/url"

	"github.com/AryaII/yourtrust/server/internal/lookup"
)

// judgeClient builds the ai-service client of judgeSameClaim (FR-PL-6). The address is YT_AI_SERVICE_URL (compose sets
// it; platform/config does not hold it, like the MinIO variables of materials.go), the token is AI_SERVICE_TOKEN
// (config.Config.AIServiceToken). Either one empty, or an address that is not an http(s) URL, leaves the AI
// unconfigured: every judgement answers result=unavailable (E15) and manual confirmation works as before.
func judgeClient(token string, log *slog.Logger) lookup.Judge {
	raw := getenv("YT_AI_SERVICE_URL")
	u, err := url.Parse(raw)
	switch {
	case raw == "" || token == "":
		log.Warn("judge: YT_AI_SERVICE_URL or AI_SERVICE_TOKEN is empty, judgeSameClaim answers unavailable")
		return lookup.AIJudge{}
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		log.Error("judge: YT_AI_SERVICE_URL is not an http(s) URL, judgeSameClaim answers unavailable")
		return lookup.AIJudge{}
	}
	return lookup.AIJudge{URL: raw, Token: token}
}
