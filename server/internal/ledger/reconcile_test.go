package ledger

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// NFR-CONS, CI-A-008 (3): the §7 invariant Σ(user available + frozen) = Σ top-ups + adjustments − Σ consumption, where
// consumption is exactly the legs that credit platform_income from a user account. One test per posting type of
// docs/state-machines.md §7 shows on which side of the rule it falls, and that the invariant still holds after it.
// Postings that have no constructor yet (M7, P2, FR-AD-7) are written leg by leg as §7 lists them.

var (
	rcPoster, rcTaker, rcTipper, rcAuthor = ids.NewULID(), ids.NewULID(), ids.NewULID(), ids.NewULID()
	rcArb1, rcArb2, rcArb3                = ids.NewULID(), ids.NewULID(), ids.NewULID()
	rcBounty, rcOrder, rcShop, rcApproval = ids.NewULID(), ids.NewULID(), ids.NewULID(), ids.NewULID()
)

func platformPayable() Account { return Account{Kind: KindPlatformPayable} }

// invariantTerms are the three right-hand terms of the §7 invariant for one posting, read off its legs by the kind of
// the counterparty: a top-up comes from source, an adjustment from or to platform_payable, consumption by the rule.
func invariantTerms(p Posting) (topups, adjustments, consumption int64) {
	for _, l := range p.Legs {
		switch {
		case l.From.Kind == KindSource && l.To.IsUser():
			topups += l.Amount
		case l.From.Kind == KindPlatformPayable && l.To.IsUser():
			adjustments += l.Amount
		case l.From.IsUser() && l.To.Kind == KindPlatformPayable:
			adjustments -= l.Amount
		}
	}
	return topups, adjustments, Consumption(p)
}

// userDelta is the change of Σ(user available + frozen) the posting makes.
func userDelta(p Posting) int64 {
	net, _ := p.Deltas()
	var d int64
	for a, n := range net {
		if a.IsUser() {
			d += n
		}
	}
	return d
}

// requireRuleSide checks the posting's consumption and that the invariant holds for it.
func requireRuleSide(t *testing.T, p Posting, wantConsumption int64) {
	t.Helper()
	require.NoError(t, p.Validate())
	topups, adjustments, consumption := invariantTerms(p)
	assert.Equal(t, wantConsumption, consumption, "consumption of %s", p.Key)
	assert.Equal(t, topups+adjustments-consumption, userDelta(p),
		"Σ user balances moves by top-ups + adjustments − consumption (%s)", p.Key)
}

func TestNfrCons_ConsumptionRule_PTopup(t *testing.T) {
	requireRuleSide(t, TopupPosting(rcOrder, rcPoster, 1500), 0) // a top-up, not consumption
}

func TestNfrCons_ConsumptionRule_PPublish(t *testing.T) {
	// reward 99, fee 1, hold floor(99×20/100) = 19: only the fee leaves the user for platform_income.
	p := PublishPosting(rcBounty, rcPoster, 99, 1, 19)
	requireRuleSide(t, p, 1)
	var consuming []Leg
	for _, l := range p.Legs {
		if IsConsumption(l) {
			consuming = append(consuming, l)
		}
	}
	assert.Equal(t, []Leg{{From: UserAvailable(rcPoster), To: PlatformIncome(), Amount: 1}}, consuming,
		"the fee leg is the only consumption; freezing reward and hold is a movement inside one user")
}

func TestNfrCons_ConsumptionRule_PSettle(t *testing.T) {
	requireRuleSide(t, SettlePosting(rcBounty, rcPoster, rcTaker, 99), 0) // between users
}

func TestNfrCons_ConsumptionRule_PRefund(t *testing.T) {
	requireRuleSide(t, RefundPosting(rcBounty, rcPoster, 99), 0) // inside one user
}

func TestNfrCons_ConsumptionRule_PRelease(t *testing.T) {
	p, ok := ReleasePosting(rcBounty, rcPoster, 19)
	require.True(t, ok)
	requireRuleSide(t, p, 0) // inside one user
	_, ok = ReleasePosting(rcBounty, rcPoster, 0)
	assert.False(t, ok, "mode=ai: no hold, no posting")
}

func TestNfrCons_ConsumptionRule_PMediate(t *testing.T) {
	// F = 33, round 1 ratio 70: taker floor(33×70/100) = 23, poster the remaining 10. Between users and inside one.
	p := bountyPosting(rcBounty, "mediate", []Leg{
		{From: UserFrozen(rcPoster), To: UserAvailable(rcTaker), Amount: 23},
		{From: UserFrozen(rcPoster), To: UserAvailable(rcPoster), Amount: 10},
	})
	requireRuleSide(t, p, 0)
}

func TestNfrCons_ConsumptionRule_PCompensate(t *testing.T) {
	// conventions §3 worked example F = 150: hold 30 = taker 15 + 3 arbitrators × 4 + platform 3. Only the platform
	// part is consumption; the taker and arbitrator parts move between users.
	p := bountyPosting(rcBounty, "compensate", []Leg{
		{From: UserFrozen(rcPoster), To: UserAvailable(rcTaker), Amount: 15},
		{From: UserFrozen(rcPoster), To: UserAvailable(rcArb1), Amount: 4},
		{From: UserFrozen(rcPoster), To: UserAvailable(rcArb2), Amount: 4},
		{From: UserFrozen(rcPoster), To: UserAvailable(rcArb3), Amount: 4},
		{From: UserFrozen(rcPoster), To: PlatformIncome(), Amount: 3},
	})
	requireRuleSide(t, p, 3)
}

func TestNfrCons_ConsumptionRule_PTip(t *testing.T) {
	requireRuleSide(t, TipPosting(ids.NewULID(), TipIdem(rcTipper, "k-1"), rcTipper, rcAuthor, 50), 0)
}

func TestNfrCons_ConsumptionRule_PShop(t *testing.T) {
	p := Posting{Key: "shop:" + rcShop + ":pay", BizType: "shop", RefType: "shop_order", RefID: rcShop,
		Legs: []Leg{{From: UserAvailable(rcPoster), To: PlatformIncome(), Amount: 120}}}
	requireRuleSide(t, p, 120)
}

func TestNfrCons_ConsumptionRule_PAdjust(t *testing.T) {
	// An adjustment in either direction is against platform_payable: an adjustment, not consumption.
	credit := Posting{Key: "adjust:" + rcApproval + ":post", BizType: "adjust", RefType: "approval_request",
		RefID: rcApproval, Legs: []Leg{{From: platformPayable(), To: UserAvailable(rcPoster), Amount: 600}}}
	requireRuleSide(t, credit, 0)
	debit := credit
	debit.Legs = []Leg{{From: UserAvailable(rcPoster), To: platformPayable(), Amount: 600}}
	requireRuleSide(t, debit, 0)
}

// TestNfrCons_ConsumptionRule_NotFromAUser: a leg into platform_income that does not come from a user account is not
// consumption, and a leg out of platform_income back to a user (a returned fee) is not a negative consumption: no
// §7 posting does either, so the invariant does not hold for them and the reconciliation reports them.
func TestNfrCons_ConsumptionRule_NotFromAUser(t *testing.T) {
	assert.False(t, IsConsumption(Leg{From: Source(), To: PlatformIncome(), Amount: 5}))
	assert.False(t, IsConsumption(Leg{From: platformPayable(), To: PlatformIncome(), Amount: 5}))
	refund := bountyPosting(rcBounty, "fee_refund", []Leg{{From: PlatformIncome(), To: UserAvailable(rcPoster), Amount: 1}})
	topups, adjustments, consumption := invariantTerms(refund)
	assert.Zero(t, consumption)
	assert.NotEqual(t, topups+adjustments-consumption, userDelta(refund), "a returned fee breaks the invariant")
}

// cleanTerms: two users whose records and ledger agree. Poster: top-up 1000, adjustment +50, publish fee 1 and shop
// 120 (consumption 121), one live bounty 99 + 19 frozen, one settled bounty 33 paid out, tip 7 sent. Taker: top-up
// 100, reward 33 earned, tip 7 received.
func cleanTerms() map[string]*userTerms {
	return map[string]*userTerms{
		rcPoster: {available: 1000 + 50 - 121 - 118 - 33 - 7, frozen: 118, topups: 1000, adjust: 50, tipsOut: 7, shop: 120,
			ledgerConsumption: 121, ext: External{Consumption: 1, Frozen: 118, Out: 33}},
		rcTaker: {available: 100 + 33 + 7, topups: 100, tipsIn: 7, ext: External{In: 33}},
	}
}

// TestNfrCons_CompareUsersClean: the formulas give no diff on consistent terms, scoped or over every user (the §7
// line: Σ balances 771 + 118 + 140 = 1029 = top-ups 1100 + adjustments 50 − consumption 121; transfers cancel).
func TestNfrCons_CompareUsersClean(t *testing.T) {
	assert.Empty(t, compareUsers(cleanTerms(), false))
	assert.Empty(t, compareUsers(cleanTerms(), true))
}

// TestNfrCons_CompareUsersEachTerm: every term of the per-user formulas moves the result in its own direction.
func TestNfrCons_CompareUsersEachTerm(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(m map[string]*userTerms)
		want   []Diff
	}{
		{"one point too many available", func(m map[string]*userTerms) { m[rcPoster].available++ },
			[]Diff{{DiffAvailable, rcPoster, 771, 772}, {DiffInvariant, "all", 1029, 1030}}},
		{"frozen without a live bounty", func(m map[string]*userTerms) { m[rcPoster].ext.Frozen = 0 },
			[]Diff{{DiffAvailable, rcPoster, 889, 771}, {DiffFrozen, rcPoster, 0, 118}}},
		{"ledger consumption without a record", func(m map[string]*userTerms) { m[rcTaker].ledgerConsumption = 5 },
			[]Diff{{DiffConsumption, rcTaker, 0, 5}}},
		{"adjustment counts with its sign", func(m map[string]*userTerms) { m[rcPoster].adjust = -50 },
			[]Diff{{DiffAvailable, rcPoster, 671, 771}, {DiffInvariant, "all", 929, 1029}}},
		{"tip received without a sender", func(m map[string]*userTerms) { m[rcPoster].tipsOut = 0 },
			[]Diff{{DiffAvailable, rcPoster, 778, 771}}},
		{"reward earned that nobody paid", func(m map[string]*userTerms) { m[rcPoster].ext.Out = 0 },
			[]Diff{{DiffAvailable, rcPoster, 804, 771}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := cleanTerms()
			tc.mutate(m)
			assert.Equal(t, tc.want, compareUsers(m, true))
			var scoped []Diff
			for _, d := range tc.want {
				if d.Kind != DiffInvariant {
					scoped = append(scoped, d)
				}
			}
			assert.Equal(t, scoped, compareUsers(m, false), "a scoped run has no global line")
		})
	}
}

// TestNfrCons_CompareUsersGlobalOnly: points that appear in a user's balance together with a record saying the user
// received them from another user, while no user paid them, look consistent per user; only the global §7 line (every
// user) catches money created this way.
func TestNfrCons_CompareUsersGlobalOnly(t *testing.T) {
	m := cleanTerms()
	m[rcTaker].available += 40 // 40 points from nowhere ...
	m[rcTaker].ext.In += 40    // ... and a record that says the taker earned them, with no payer
	assert.Empty(t, compareUsers(m, false), "per user the taker looks consistent")
	assert.Equal(t, []Diff{{DiffInvariant, "all", 1029, 1069}}, compareUsers(m, true))
}

func TestNfrCons_DiffString(t *testing.T) {
	d := Diff{Kind: DiffAvailable, Ref: rcPoster, Expected: 10, Actual: 11}
	assert.Equal(t, "balance_available "+rcPoster+": expected 10, actual 11", d.String())
	var r Report
	r.Add(d)
	assert.Equal(t, 1, r.DiffCount())
}
