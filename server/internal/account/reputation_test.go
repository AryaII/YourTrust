package account

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account/accountdb"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
)

// mapParams is an IntParams over a map; a missing key is an error like a missing config_params row.
type mapParams map[string]int64

func (m mapParams) Int(_ context.Context, key string) (int64, error) {
	v, ok := m[key]
	if !ok {
		return 0, fmt.Errorf("config_params %q: no rows", key)
	}
	return v, nil
}

// seededSteps are the values of db/migrations/0002_seed_config.up.sql = docs/state-machines.md §8.
var seededSteps = map[string]int64{
	ReasonEvidenceSupportedVerdict: 3, ReasonReviewAgreed: 2, ReasonReviewDisagreed: -1, ReasonBountyAccepted: 5,
	ReasonVerdictOverturnedAuthor: -3, ReasonVerdictOverturnedReviewer: -2, ReasonOverturnEvidenceAuthor: 3,
	ReasonPenaltyFakeEvidence: -10, ReasonPenaltyPrivacyLeak: -10, ReasonPenaltyVoteManipulation: -5,
	ReasonPenaltyMaliciousReport: -3, ReasonPenaltyOther: -2,
}

// seqFor is the verdict_seq a test change needs: round 0 for the verdict rules, none for the others.
func seqFor(reason string) *int32 {
	if !verdictReasons[reason] {
		return nil
	}
	z := int32(0)
	return &z
}

func seededParams() mapParams {
	m := mapParams{}
	for r, v := range seededSteps {
		m[StepParam(r)] = v
	}
	return m
}

func TestFR_RV_7_LoadSteps_EveryReasonFromConfig(t *testing.T) {
	steps, err := LoadSteps(context.Background(), seededParams())
	require.NoError(t, err)
	assert.Equal(t, Steps(seededSteps), steps)
	assert.Len(t, StepReasons(), 12, "the 12 reason codes of docs/state-machines.md §8")
}

func TestFR_RV_7_LoadSteps_MissingOrOutOfRangeParamIsAnError(t *testing.T) {
	p := seededParams()
	delete(p, StepParam(ReasonReviewAgreed))
	_, err := LoadSteps(context.Background(), p)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reputation.delta.review_agreed")

	p = seededParams()
	p[StepParam(ReasonPenaltyOther)] = -(MaxReputationStep + 1)
	_, err = LoadSteps(context.Background(), p)
	require.Error(t, err)
}

// fakeRepQ is reputationQueries in memory, recording the lock order.
type fakeRepQ struct {
	score  map[repKey]int64
	events map[string]int64 // dedupe key -> delta
	locked []repKey
}

func newFakeRepQ() *fakeRepQ {
	return &fakeRepQ{score: map[repKey]int64{}, events: map[string]int64{}}
}

func (f *fakeRepQ) EnsureReputationRow(_ context.Context, a accountdb.EnsureReputationRowParams) error {
	k := repKey{a.UserID, a.Domain}
	if _, ok := f.score[k]; !ok {
		f.score[k] = 0
	}
	return nil
}

func (f *fakeRepQ) LockReputation(_ context.Context, a accountdb.LockReputationParams) (int32, error) {
	k := repKey{a.UserID, a.Domain}
	f.locked = append(f.locked, k)
	return int32(f.score[k]), nil //nolint:gosec // test values are small
}

func (f *fakeRepQ) InsertReputationEvent(_ context.Context, a accountdb.InsertReputationEventParams) (int64, error) {
	seq := int32(0)
	if a.VerdictSeq != nil {
		seq = *a.VerdictSeq
	}
	key := fmt.Sprint(a.UserID, a.Domain, a.Reason, a.RefType, a.RefID, seq)
	if _, ok := f.events[key]; ok {
		return 0, nil
	}
	f.events[key] = int64(a.Delta)
	return 1, nil
}

func (f *fakeRepQ) SetReputationScore(_ context.Context, a accountdb.SetReputationScoreParams) error {
	f.score[repKey{a.UserID, a.Domain}] = int64(a.Score)
	return nil
}

func TestFR_RV_7_Apply_FloorZeroRecordsTheAppliedPart(t *testing.T) {
	q := newFakeRepQ()
	u := ids.NewULID()
	ch := func(reason string) ReputationChange {
		return ReputationChange{UserID: u, Domain: "health", Reason: reason, RefType: "ticket", RefID: ids.NewULID(), VerdictSeq: seqFor(reason)}
	}
	out, err := applyReputation(context.Background(), q, seededSteps, time.Now(), []ReputationChange{
		ch(ReasonPenaltyFakeEvidence), // 0 - 10 → 0, recorded as 0
		ch(ReasonBountyAccepted),      // +5 → 5
		ch(ReasonPenaltyFakeEvidence), // 5 - 10 → 0, recorded as -5
		ch(ReasonReviewAgreed),        // +2 → 2
	})
	require.NoError(t, err)
	var deltas, scores []int64
	for _, a := range out {
		assert.True(t, a.Applied)
		deltas = append(deltas, a.Delta)
		scores = append(scores, a.Score)
	}
	assert.Equal(t, []int64{0, 5, -5, 2}, deltas)
	assert.Equal(t, []int64{0, 5, 0, 2}, scores)
	var sum int64
	for _, d := range q.events {
		sum += d
	}
	assert.Equal(t, q.score[repKey{u, "health"}], sum, "score = Σ recorded deltas")
}

func TestFR_RV_7_Apply_LocksInAscendingOrder(t *testing.T) {
	q := newFakeRepQ()
	a, b := "01J00000000000000000000002", "01J00000000000000000000001"
	ref := ids.NewULID()
	_, err := applyReputation(context.Background(), q, seededSteps, time.Now(), []ReputationChange{
		{UserID: a, Domain: "technology", Reason: ReasonReviewAgreed, RefType: "review_vote", RefID: ref, VerdictSeq: seqFor(ReasonReviewAgreed)},
		{UserID: a, Domain: "health", Reason: ReasonReviewAgreed, RefType: "review_vote", RefID: ref, VerdictSeq: seqFor(ReasonReviewAgreed)},
		{UserID: b, Domain: "technology", Reason: ReasonReviewAgreed, RefType: "review_vote", RefID: ref, VerdictSeq: seqFor(ReasonReviewAgreed)},
		{UserID: a, Domain: "health", Reason: ReasonReviewDisagreed, RefType: "review_vote", RefID: ref, VerdictSeq: seqFor(ReasonReviewDisagreed)},
	})
	require.NoError(t, err)
	assert.Equal(t, []repKey{{b, "technology"}, {a, "health"}, {a, "technology"}}, q.locked, "each (user, domain) once, ascending")
}

func TestFR_RV_7_Apply_ConfiguredStepIsUsed(t *testing.T) {
	p := seededParams()
	p[StepParam(ReasonReviewAgreed)] = 7 // FR-AD-7: the owner changes the step in config_params
	steps, err := LoadSteps(context.Background(), p)
	require.NoError(t, err)
	q := newFakeRepQ()
	out, err := applyReputation(context.Background(), q, steps, time.Now(), []ReputationChange{
		{UserID: ids.NewULID(), Domain: "finance", Reason: ReasonReviewAgreed, RefType: "review_vote", RefID: ids.NewULID(), VerdictSeq: seqFor(ReasonReviewAgreed)},
	})
	require.NoError(t, err)
	assert.Equal(t, int64(7), out[0].Delta)
}

func TestFR_RV_6_Apply_RefusesWhatNoRuleNames(t *testing.T) {
	ok := ReputationChange{UserID: ids.NewULID(), Domain: "health", Reason: ReasonBountyAccepted, RefType: "bounty", RefID: ids.NewULID()}
	bad := map[string]func(c *ReputationChange){
		"unknown reason (no 'buy' or 'transfer' rule)": func(c *ReputationChange) { c.Reason = "purchase" },
		"bad domain":                       func(c *ReputationChange) { c.Domain = "all" },
		"bad user":                         func(c *ReputationChange) { c.UserID = "x" },
		"empty ref_type":                   func(c *ReputationChange) { c.RefType = "" },
		"bad ref":                          func(c *ReputationChange) { c.RefID = "" },
		"verdict_seq negative":             func(c *ReputationChange) { z := int32(-1); c.VerdictSeq = &z },
		"bounty rule with a verdict_seq":   func(c *ReputationChange) { z := int32(0); c.VerdictSeq = &z },
		"verdict rule without verdict_seq": func(c *ReputationChange) { c.Reason = ReasonReviewAgreed },
	}
	for name, mut := range bad {
		t.Run(name, func(t *testing.T) {
			c := ok
			mut(&c)
			q := newFakeRepQ()
			_, err := applyReputation(context.Background(), q, seededSteps, time.Now(), []ReputationChange{ok, c})
			require.Error(t, err)
			assert.Empty(t, q.events, "nothing is written when one change is invalid")
		})
	}
	_, err := applyReputation(context.Background(), newFakeRepQ(), seededSteps, time.Now(), []ReputationChange{{
		UserID: ok.UserID, Domain: "health", Reason: "purchase", RefType: "shop_order", RefID: ok.RefID}})
	assert.True(t, errors.Is(err, ErrUnknownReputationReason))
}

// TestFR_RV_6_Apply_HandBuiltStepsCannotAddARule: a caller that builds its own Steps can neither add a reason (a
// "purchase", the dev-only dev_seed) nor apply a step outside ±MaxReputationStep; only the §8 reasons pass.
func TestFR_RV_6_Apply_HandBuiltStepsCannotAddARule(t *testing.T) {
	u, ref := ids.NewULID(), ids.NewULID()
	for name, tc := range map[string]struct {
		steps  Steps
		reason string
	}{
		"purchase in the caller's steps":   {Steps{"purchase": 50}, "purchase"},
		"dev_seed through ApplyReputation": {Steps{DevSeedReason: 85}, DevSeedReason},
		"a §8 reason with a huge step":     {Steps{ReasonReviewAgreed: MaxReputationStep + 1}, ReasonReviewAgreed},
	} {
		t.Run(name, func(t *testing.T) {
			q := newFakeRepQ()
			_, err := applyReputation(context.Background(), q, tc.steps, time.Now(), []ReputationChange{{
				UserID: u, Domain: "health", Reason: tc.reason, RefType: "shop_order", RefID: ref}})
			require.Error(t, err)
			assert.Empty(t, q.events)
		})
	}
	// A §8 reason with a step the owner configured differently still works (FR-AD-7).
	_, err := applyReputation(context.Background(), newFakeRepQ(), Steps{ReasonReviewAgreed: 4}, time.Now(), []ReputationChange{{
		UserID: u, Domain: "health", Reason: ReasonReviewAgreed, RefType: "review_vote", RefID: ref, VerdictSeq: seqFor(ReasonReviewAgreed)}})
	require.NoError(t, err)
}

func TestFR_RV_7_BountyAcceptedHandler_SkipsWhatIsNotAnAcceptance(t *testing.T) {
	h := &BountyAcceptedHandler{} // no DB: every case below must return before the transaction
	bid := ids.NewULID()
	ev := func(typ, to, reason string) kafka.Record {
		return kafka.Record{Value: []byte(fmt.Sprintf(`{"event_id":"0b9f6e2e-6b0c-4c43-9a4e-6c1f0a2f8a11","event_type":%q,`+
			`"payload":{"bounty_id":%q,"from_status":"x","to_status":%q,"reason":%q,"actor_type":"system"}}`, typ, bid, to, reason))}
	}
	for _, r := range []kafka.Record{
		ev("bounty.published", "open", "published"),
		ev("bounty.status_changed", "completed", "mediated"),  // B16
		ev("bounty.status_changed", "completed", "forced"),    // B17
		ev("bounty.status_changed", "refunded", "arbitrated"), // B15
		ev("bounty.status_changed", "rejected", "rejected"),
	} {
		require.NoError(t, h.Handle(context.Background(), r))
	}
	err := h.Handle(context.Background(), kafka.Record{Value: []byte(`not json`)})
	assert.True(t, kafka.IsPermanent(err))
	err = h.Handle(context.Background(), kafka.Record{Value: []byte(`{"event_id":"nope","event_type":"bounty.status_changed",` +
		`"payload":{"bounty_id":"` + bid + `","to_status":"completed","reason":"accepted"}}`)})
	assert.True(t, kafka.IsPermanent(err))
}

// TestFR_RV_6_NoOperationBuysTransfersOrExchangesReputation walks api/openapi.yaml: no operation is about reputation
// by name, and no operation that changes anything (POST, PUT, PATCH, DELETE) takes a reputation or score field in its
// parameters or body, at any depth. Reputation is only read (getMe, public profiles, bounty thresholds).
func TestFR_RV_6_NoOperationBuysTransfersOrExchangesReputation(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromFile(filepath.Join("..", "..", "..", "api", "openapi.yaml"))
	require.NoError(t, err)
	forbidden := regexp.MustCompile(`(?i)reputation|^score$|credit_score`)
	var walked, writes int
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			walked++
			assert.NotRegexp(t, `(?i)reputation`, op.OperationID, "%s %s", method, path)
			assert.NotRegexp(t, `(?i)reputation`, path, "%s %s", method, path)
			if method == "GET" || method == "HEAD" {
				continue
			}
			writes++
			for _, p := range append(item.Parameters, op.Parameters...) {
				assert.NotRegexp(t, forbidden, p.Value.Name, "%s %s parameter", method, path)
			}
			if op.RequestBody == nil || op.RequestBody.Value == nil {
				continue
			}
			for ct, mt := range op.RequestBody.Value.Content {
				for _, f := range schemaFields(mt.Schema, map[*openapi3.Schema]bool{}) {
					if allowedWriteFields[f] {
						continue
					}
					assert.NotRegexp(t, forbidden, f, "%s %s (%s) body field", method, path, ct)
				}
			}
		}
	}
	assert.GreaterOrEqual(t, walked, 100, "the whole API was walked")
	assert.Greater(t, writes, 40)
}

// allowedWriteFields name reputation without changing it: min_reputation is the threshold a poster sets for the
// takers of a bounty (FR-BT-3); it is compared with the taker's score, never added to it.
var allowedWriteFields = map[string]bool{"min_reputation": true}

func schemaFields(ref *openapi3.SchemaRef, seen map[*openapi3.Schema]bool) []string {
	if ref == nil || ref.Value == nil || seen[ref.Value] {
		return nil
	}
	s := ref.Value
	seen[s] = true
	var out []string
	for name, p := range s.Properties {
		out = append(out, name)
		out = append(out, schemaFields(p, seen)...)
	}
	out = append(out, schemaFields(s.Items, seen)...)
	for _, group := range [][]*openapi3.SchemaRef{s.AllOf, s.OneOf, s.AnyOf} {
		for _, x := range group {
			out = append(out, schemaFields(x, seen)...)
		}
	}
	if s.AdditionalProperties.Schema != nil {
		out = append(out, schemaFields(s.AdditionalProperties.Schema, seen)...)
	}
	return out
}

// TestFR_RV_6_OnlyApplyReputationWritesReputation walks the Go and SQL sources of the server: the only statements
// that write user_domain_reputation or reputation_events are the queries of ApplyReputation (and the generated code
// of them). Tests, which build fixtures, are not counted.
func TestFR_RV_6_OnlyApplyReputationWritesReputation(t *testing.T) {
	write := regexp.MustCompile(`(?is)(INSERT\s+INTO|UPDATE|DELETE\s+FROM)\s+(user_domain_reputation|reputation_events)\b`)
	var writers []string
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !(strings.HasSuffix(p, ".go") || strings.HasSuffix(p, ".sql")) || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p) //nolint:gosec // a path under the server tree
		if err != nil {
			return err
		}
		if write.Match(b) {
			rel, _ := filepath.Rel(root, p)
			writers = append(writers, filepath.ToSlash(rel))
		}
		return nil
	})
	require.NoError(t, err)
	sort.Strings(writers)
	assert.Equal(t, []string{"internal/account/accountdb/reputation.sql.go", "internal/account/queries/reputation.sql"}, writers)
}
