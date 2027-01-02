package main

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/moderation"
)

// moderationTargets adapts the exported functions of modules claim, bounty and account to moderation.Targets, so
// createReport (FR-MD-1) learns who a target is about without module moderation reading their tables. It lives in
// cmd/ (the composition root), so none of these modules imports another. Read-only, no lock, on the caller's
// transaction (AGENTS.md §8).
type moderationTargets struct{}

var _ moderation.Targets = moderationTargets{}

// Subject: a claim, comment or evidence item through claim.Directory.ReportSubject (getClaim's visibility rule); a
// bounty's poster through bounty.PartiesOf; a user is its own subject when the row exists.
func (moderationTargets) Subject(ctx context.Context, tx pgx.Tx, targetType, targetID, reporterID string) (string, error) {
	switch targetType {
	case claim.ReportClaim, claim.ReportComment, claim.ReportEvidence:
		s, err := claim.Directory{}.ReportSubject(ctx, tx, targetType, targetID, reporterID)
		if errors.Is(err, claim.ErrNotFound) {
			return "", moderation.ErrUnknownTarget
		}
		return s, err
	case "bounty":
		p, err := bounty.PartiesOf(ctx, tx, targetID)
		if errors.Is(err, bounty.ErrBountyNotFound) {
			return "", moderation.ErrUnknownTarget
		}
		if err != nil {
			return "", err
		}
		return p.PosterID, nil
	case "user":
		n, err := account.Directory{}.Nicknames(ctx, tx, []string{targetID})
		if err != nil {
			return "", err
		}
		if _, ok := n[targetID]; !ok {
			return "", moderation.ErrUnknownTarget
		}
		return targetID, nil
	default:
		return "", moderation.ErrUnknownTarget
	}
}
