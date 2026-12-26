//go:build integration

package review

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/claim"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// FR-RV-3 (PRD 3.3): 「定论条件：有权威一手来源加至少 2 条独立证据，或评审员意见一致；不满足时保持「尚无定论」」. In the
// contract (docs/state-machines.md §3, CI-001, CI-002) the evidence half is the entry condition of a review (C1: at
// least review.min_evidence independent active evidence items: distinct authors and distinct sources, CI-B-018,
// independent_integration_test.go), "authoritative first-hand source" is the reviewers' judgement, and a verdict
// comes only from two identical non-insufficient votes of a panel (C2). Everything else keeps the claim at
// no_verdict (C3) or in_review.

// overrideParams answers some config_params keys itself and the rest from the database, so a test can change a
// parameter without touching the shared config_params table.
type overrideParams struct {
	base intParams
	vals map[string]int64
}

func (p overrideParams) Int(ctx context.Context, key string) (int64, error) {
	if v, ok := p.vals[key]; ok {
		return v, nil
	}
	return p.base.Int(ctx, key)
}

func (p overrideParams) JSON(ctx context.Context, key string, v any) error {
	return p.base.JSON(ctx, key, v)
}

// requireNoVerdict asserts the claim has no verdict: the given state, verdict NULL and no observation deadline.
func (h *harness) requireNoVerdict(claimID, wantState string) {
	h.t.Helper()
	st, verdict, due := h.state(claimID)
	require.Equal(h.t, wantState, st)
	require.Nil(h.t, verdict, "no verdict without two agreeing reviewers")
	require.Nil(h.t, due, "no observation period without a verdict")
}

// TestFR_RV_3_EvidenceAndVotesAloneNeverDecide_Integration: the review module does not derive a verdict from evidence
// or community votes. With five active items from an official-looking source, all supporting, and a crowd of
// credible votes in the database (fixtures; the API path is TestFR_RV_3_NoAgreementProductionWiring in cmd/api), C1
// opens a review (in_review, still no verdict); two agreeing votes of three do not decide before the third is in.
// Only the closed panel (C2) sets the verdict.
func TestFR_RV_3_EvidenceAndVotesAloneNeverDecide_Integration(t *testing.T) {
	h := newHarness(t, 0)
	for range 3 {
		h.reviewer("health", 80)
	}
	c, _ := h.claim()
	for i := range 5 {
		id := h.evidence(c, testenv.NewUser(t, h.pool, "human"))
		h.exec(`UPDATE evidences SET source_url = $2 WHERE id = $1`, id,
			"https://www.nhc.gov.cn/notice/"+strings.Repeat("a", i+1))
	}
	for range 20 {
		h.exec(`INSERT INTO votes (id, claim_id, user_id, kind, value) VALUES ($1, $2, $3, 'credibility', 'credible')`,
			ids.NewULID(), c, testenv.NewUser(t, h.pool, "human"))
	}
	h.requireNoVerdict(c, "no_verdict")

	res := h.open(c)
	require.NotEmpty(t, res.PanelID, res.Skip)
	h.requireNoVerdict(c, "in_review")

	tasks := h.tasks(c)
	require.Len(t, tasks, 3)
	h.voteAll(tasks, DecisionSupported, DecisionSupported)
	h.requireNoVerdict(c, "in_review")

	h.voteAll3(tasks, []string{DecisionSupported, DecisionSupported, DecisionSupported})
	st, verdict, due := h.state(c)
	assert.Equal(t, "provisional", st)
	require.NotNil(t, verdict)
	assert.Equal(t, "supported", *verdict)
	assert.NotNil(t, due)
}

// TestFR_RV_3_NoAgreementStaysNoVerdict_Integration: every way three votes can fail to agree on a pole leaves the claim
// at no_verdict (尚无定论) with no verdict and no observation deadline; the panel closes with result no_verdict,
// claim.status_changed goes back to no_verdict with a null verdict, and there is no dissenter.
func TestFR_RV_3_NoAgreementStaysNoVerdict_Integration(t *testing.T) {
	for _, votes := range [][]string{
		{DecisionSupported, DecisionRefuted, DecisionInsufficient},
		{DecisionInsufficient, DecisionInsufficient, DecisionSupported},
		{DecisionRefuted, DecisionInsufficient, DecisionInsufficient},
		{DecisionInsufficient, DecisionInsufficient, DecisionInsufficient},
	} {
		t.Run(strings.Join(votes, "-"), func(t *testing.T) {
			h := newHarness(t, 0)
			c, tasks := h.openPanel()
			h.voteAll(tasks, votes...)
			h.requireNoVerdict(c, "no_verdict")
			closed := h.events(c, "review.panel_closed")
			require.Len(t, closed, 1)
			assert.Equal(t, "no_verdict", closed[0]["result"])
			assert.Nil(t, closed[0]["dissent_reviewer_id"])
			assert.Nil(t, closed[0]["dissent_decision"])
			changed := h.events(c, "claim.status_changed")
			require.Len(t, changed, 2)
			assert.Equal(t, "in_review", changed[1]["from_status"])
			assert.Equal(t, "no_verdict", changed[1]["to_status"])
			assert.Nil(t, changed[1]["verdict"])
			assert.Equal(t, 1, h.count(`SELECT count(*) FROM review_panels WHERE claim_id = $1 AND status = 'closed'
				AND dissent_reviewer_id IS NULL`, c))
		})
	}
}

// TestFR_RV_3_MinEvidenceIsTheParameter_Integration: the evidence half of the condition is the parameter
// review.min_evidence, which the Service reads through Params (KeyMinEvidence), not a constant; the test overrides it
// to 3 without touching the shared config_params table. Two active items keep the claim at no_verdict (C1 skips it,
// and the scan's candidate query, given the Service's configured minimum, does not list it); the third opens the
// review.
func TestFR_RV_3_MinEvidenceIsTheParameter_Integration(t *testing.T) {
	h := newHarness(t, 0)
	h.svc.Params = overrideParams{base: h.svc.Params, vals: map[string]int64{KeyMinEvidence: 3}}
	for range 3 {
		h.reviewer("health", 80)
	}
	c, _ := h.claim()
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	assert.Equal(t, SkipFewEvidence, h.open(c).Skip)
	cfg, err := h.svc.LoadConfig(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 3, cfg.MinEvidence)
	ids2, _, err := claim.ReviewEntryCandidates(context.Background(), h.pool, cfg.MinEvidence, 10000, claim.EntryCursor{})
	require.NoError(t, err)
	assert.NotContains(t, ids2, c, "the scan does not list a claim below the parameter")
	h.requireNoVerdict(c, "no_verdict")

	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	res := h.open(c)
	require.NotEmpty(t, res.PanelID, res.Skip)
	h.requireNoVerdict(c, "in_review")
}
