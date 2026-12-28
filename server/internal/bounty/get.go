package bounty

// get.go: getBounty (GET /api/v1/bounties/{bounty_id}), the bounty detail by viewer (api/openapi.yaml BountyDetail,
// PRD 8.1 "按请求人返回视角字段"). Login required: guests see the hall cards only (listBounties).
//
// Who sees what:
//   - everyone logged in: the card (BountySummary), acceptance criteria, the taker (public nickname), the timeline,
//     the counters and timers, the hold, and the actions their role may take now;
//   - the poster, in addition: every submission and the reject reason; submissions carry their materials with
//     15-minute download links (CI-C-005 (1)), for the taker too;
//   - the taker, in addition: their own submissions (after a reopen, B8, a new taker does not see the earlier taker's)
//     and the reject reason;
//   - anyone else: submissions [] and reject_reason null.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Get builds the BountyDetail of bountyID as callerID sees it. cfg is read before tx opens (SubmitConfig: the
// submission limit decides whether "submit" is offered). tx should be a read-only REPEATABLE READ transaction, so the
// row, the timeline and the submissions come from one snapshot; every read runs on tx, the Directory's included (no
// second pool connection, AGENTS.md §8). Unknown or malformed id → 404.
func (s *Service) Get(ctx context.Context, tx pgx.Tx, cfg SubmitConfig, callerID, bountyID string, now time.Time) (oapi.BountyDetail, error) {
	if !ids.ValidULID(bountyID) {
		return oapi.BountyDetail{}, yterr.ErrNotFound
	}
	q := bountydb.New(tx)
	b, err := q.GetBounty(ctx, bountyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return oapi.BountyDetail{}, yterr.ErrNotFound
	}
	if err != nil {
		return oapi.BountyDetail{}, fmt.Errorf("get bounty: %w", err)
	}

	claims, err := s.Dir.ClaimRefs(ctx, tx, []string{b.ClaimID})
	if err != nil {
		return oapi.BountyDetail{}, err
	}
	claim, ok := claims[b.ClaimID]
	if !ok { // bounties.claim_id is a foreign key: a missing claim is a broken directory, not a user error
		return oapi.BountyDetail{}, fmt.Errorf("bounty %s: claim %s not in directory", b.ID, b.ClaimID)
	}
	users := []string{b.PosterID}
	if b.TakerID != nil {
		users = append(users, *b.TakerID)
	}
	nicks, err := s.Dir.Nicknames(ctx, tx, users)
	if err != nil {
		return oapi.BountyDetail{}, err
	}
	for _, u := range users {
		if _, ok := nicks[u]; !ok {
			return oapi.BountyDetail{}, fmt.Errorf("bounty %s: user %s not in directory", b.ID, u)
		}
	}
	events, err := q.ListBountyEvents(ctx, b.ID)
	if err != nil {
		return oapi.BountyDetail{}, fmt.Errorf("bounty events: %w", err)
	}

	d := detail(b, claim, nicks[b.PosterID], callerID, events)
	if b.TakerID != nil {
		d.Taker = alloc(d.Taker)
		d.Taker.Id, d.Taker.Nickname = *b.TakerID, nicks[*b.TakerID]
	}
	d.AllowedActions = viewerActions(b, d.MyRole, callerID, cfg, now)
	// my_favourite_id: the caller's own favourite of this bounty, any role; null for a guest and when not saved.
	if callerID != "" {
		if d.MyFavouriteId, err = s.Dir.FavouriteID(ctx, tx, callerID, b.ID); err != nil {
			return oapi.BountyDetail{}, fmt.Errorf("bounty %s: favourite: %w", b.ID, err)
		}
	}
	// arbitration_id: shown to every logged-in viewer (an id only; getArbitration lets in the parties and the
	// arbitrators, nobody else). Only a bounty that reached arbitrating can have one (B13).
	if s.Arbs != nil && hadArbitration(Status(b.Status)) {
		arb, err := s.Arbs.ForBounty(ctx, tx, b.ID)
		if err != nil {
			return oapi.BountyDetail{}, fmt.Errorf("bounty %s: arbitration: %w", b.ID, err)
		}
		if arb != "" {
			d.ArbitrationId = &arb
		}
	}

	if d.MyRole == oapi.BountyDetailMyRoleOther {
		d.RejectReason = nil
		return d, nil
	}
	subs, err := q.ListBountySubmissions(ctx, b.ID)
	if err != nil {
		return oapi.BountyDetail{}, fmt.Errorf("bounty submissions: %w", err)
	}
	for _, sub := range subs {
		if d.MyRole == oapi.BountyDetailMyRoleTaker && sub.TakerID != callerID {
			continue
		}
		out, err := s.submissionOf(ctx, sub)
		if err != nil {
			return oapi.BountyDetail{}, err
		}
		d.Submissions = append(d.Submissions, out)
	}
	return d, nil
}

// alloc returns a new zero value of the type p points to: the generated BountyDetail.taker is an anonymous struct,
// and this avoids repeating its declaration (and its generated field names) here.
func alloc[T any](_ *T) *T { return new(T) }

// submissionOf converts a bounty_submissions row for the poster or the taker (never called for anyone else).
// evidence_refs holds the storedEvidence list as Submit stored it: each item with material keys gets materials, one
// MaterialRef per key in the same order, with a download link signed now (CI-C-005 (1)); mats signs locally, so this
// takes no second connection inside the read transaction. An item stored before the material metadata existed has
// no materials. When a link cannot be signed (object store unconfigured or broken) that item is shown without
// materials and the cause is logged at WARN: the page, its actions and the other items still load (architecture
// 11.3, degrade). The pre-check reasons are ai_precheck_result.reasons (written by the FR-BT-5 result handler), []
// until then.
func (s *Service) submissionOf(ctx context.Context, row bountydb.BountySubmission) (oapi.Submission, error) {
	out := oapi.Submission{
		Id: row.ID, Seq: int(row.Seq), Note: row.Note, PrecheckStatus: oapi.SubmissionPrecheckStatus(row.PrecheckStatus),
		PrecheckReasons: []string{}, CreatedAt: row.CreatedAt.UTC(),
	}
	if row.AiProcess != nil { // FR-BT-11: only on a submission of UTrust AI, null otherwise
		var p oapi.AiProcess
		if err := json.Unmarshal(row.AiProcess, &p); err != nil {
			return oapi.Submission{}, fmt.Errorf("submission %s: ai_process: %w", row.ID, err)
		}
		out.AiProcess = &p // verifyProcess stored it whole, sources_dropped included
	}
	var stored []storedEvidence
	if err := json.Unmarshal(row.EvidenceRefs, &stored); err != nil {
		return oapi.Submission{}, fmt.Errorf("submission %s: evidence_refs: %w", row.ID, err)
	}
	out.Evidence = make([]oapi.SubmissionEvidence, 0, len(stored))
	for i, st := range stored {
		ev := st.SubmissionEvidence
		ev.Materials = nil
		if ev.MaterialKeys != nil && len(st.MaterialMeta) > 0 {
			keys := *ev.MaterialKeys
			if len(keys) != len(st.MaterialMeta) {
				return oapi.Submission{}, fmt.Errorf("submission %s item %d: %d keys, %d materials", row.ID, i, len(keys), len(st.MaterialMeta))
			}
			refs := make([]oapi.MaterialRef, 0, len(keys))
			for j, m := range st.MaterialMeta {
				u, err := s.Materials.DownloadURL(ctx, keys[j])
				if err != nil {
					s.warn(ctx, "bounty materials: download link not signed, item shown without materials",
						"submission_id", row.ID, "item", i, "err", err.Error())
					refs = nil
					break
				}
				refs = append(refs, oapi.MaterialRef{Id: m.ID, Mime: m.Mime, SizeBytes: int(m.Size), DownloadUrl: u})
			}
			if refs != nil {
				ev.Materials = &refs
			}
		}
		out.Evidence = append(out.Evidence, ev)
	}
	if len(row.AiPrecheckResult) > 0 {
		var r struct {
			Reasons []string `json:"reasons"`
		}
		if err := json.Unmarshal(row.AiPrecheckResult, &r); err != nil {
			return oapi.Submission{}, fmt.Errorf("submission %s: ai_precheck_result: %w", row.ID, err)
		}
		if r.Reasons != nil {
			out.PrecheckReasons = r.Reasons
		}
	}
	return out, nil
}

// viewerActions narrows AllowedActions (state table × role) to what the caller can do right now, with the same guards
// the action endpoints apply, so the page does not offer a button that can only fail:
//   - take: before the deadline (B2), not an excluded taker (TAKER_EXCLUDED), and not an AI-only bounty (E60: only the
//     AI account takes those, and it does not use the site). Reputation (E50) and the taker's open count (E51) are
//     left to the take endpoint;
//   - submit: not after the deadline (E53) and below the submission limit (B5);
//   - reject: before due_at (the reject endpoint refuses at or after it; accept stays allowed until the scan runs);
//   - request_arbitration: only on a mode=human bounty and only before due_at (B13, FR-AR-1: once the taker's 48 h
//     have passed the no-reply scan owns the bounty, CI-A-022 (3)); accept_result stays offered after due_at, as its
//     money result is the scan's;
//   - rate is not offered: its endpoint ships with ratings (FR-BT-8).
func viewerActions(b bountydb.Bounty, role oapi.BountyDetailMyRole, callerID string, cfg SubmitConfig, now time.Time) []oapi.BountyDetailAllowedActions {
	out := []oapi.BountyDetailAllowedActions{}
	for _, a := range AllowedActions(Status(b.Status), role) {
		ok := true
		switch a {
		case oapi.BountyDetailAllowedActionsTake:
			ok = now.Before(b.Deadline) && !slices.Contains(b.ExcludedTakerIds, callerID) && b.Mode == ModeHuman
		case oapi.BountyDetailAllowedActionsSubmit:
			ok = !now.After(b.Deadline) && int64(b.SubmissionCount) < cfg.maxSubmissions
		case oapi.BountyDetailAllowedActionsReject:
			ok = b.DueAt != nil && now.Before(*b.DueAt)
		case oapi.BountyDetailAllowedActionsRequestArbitration:
			ok = b.Mode == ModeHuman && b.DueAt != nil && now.Before(*b.DueAt)
		case oapi.BountyDetailAllowedActionsRate:
			ok = false
		}
		if ok {
			out = append(out, a)
		}
	}
	return out
}

// hadArbitration reports whether a bounty in status s may have an arbitration: B13 leads to arbitrating, and B14 to
// B16 leave it for completed or refunded. Other states never had one, so getBounty does not ask.
func hadArbitration(s Status) bool {
	return s == StatusArbitrating || s == StatusCompleted || s == StatusRefunded
}
