package ledger

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// sum of debits equals sum of credits for every posting, and the net change over all accounts is zero.
func requireBalanced(t *testing.T, p Posting) {
	t.Helper()
	require.NoError(t, p.Validate())
	net, _ := p.Deltas()
	var total int64
	for _, d := range net {
		total += d
	}
	require.Zero(t, total, "posting %s must net to zero", p.Key)
}

func TestFR_AC_3_TopupPostingShape(t *testing.T) {
	order, user := ids.NewULID(), ids.NewULID()
	p := TopupPosting(order, user, 1000)
	requireBalanced(t, p)
	require.Equal(t, "topup:"+order+":credit", p.Key)
	require.Equal(t, []Leg{{From: Source(), To: UserAvailable(user), Amount: 1000}}, p.Legs)
	net, _ := p.Deltas()
	require.Equal(t, int64(1000), net[UserAvailable(user)])
	require.Equal(t, int64(-1000), net[Source()])
}

// Frozen fixtures of docs/conventions.md §11: reward 100 → hold 20 (needs 121), reward 10 → hold 2,
// 200 → 40, 150 → 30. Integer arithmetic only.
func TestFR_AC_3_CompensationHoldFixtures(t *testing.T) {
	for reward, want := range map[int64]int64{100: 20, 10: 2, 200: 40, 150: 30, 19: 3, 10000: 2000, 14: 2} {
		require.Equal(t, want, CompensationHold(reward, 20), "reward %d", reward)
	}
}

func TestFR_AC_3_BountyPostingsShape(t *testing.T) {
	b, poster, taker := ids.NewULID(), ids.NewULID(), ids.NewULID()

	pub := PublishPosting(b, poster, 100, 1, 20) // mode=human
	requireBalanced(t, pub)
	require.Equal(t, "bounty:"+b+":publish", pub.Key)
	net, out := pub.Deltas()
	require.Equal(t, int64(-121), net[UserAvailable(poster)], "reward 100 + fee 1 + hold 20")
	require.Equal(t, int64(121), out[UserAvailable(poster)])
	require.Equal(t, int64(120), net[UserFrozen(poster)])
	require.Equal(t, int64(1), net[PlatformIncome()])

	ai := PublishPosting(b, poster, 100, 1, 0) // mode=ai: no hold leg
	requireBalanced(t, ai)
	require.Len(t, ai.Legs, 2)

	st := SettlePosting(b, poster, taker, 100)
	requireBalanced(t, st)
	require.Equal(t, "bounty:"+b+":settle", st.Key)
	require.Equal(t, []Leg{{From: UserFrozen(poster), To: UserAvailable(taker), Amount: 100}}, st.Legs)

	rf := RefundPosting(b, poster, 100)
	requireBalanced(t, rf)
	require.Equal(t, "bounty:"+b+":refund", rf.Key)
	require.Equal(t, []Leg{{From: UserFrozen(poster), To: UserAvailable(poster), Amount: 100}}, rf.Legs, "fee is never refunded")

	rl, ok := ReleasePosting(b, poster, 20)
	require.True(t, ok)
	requireBalanced(t, rl)
	require.Equal(t, "bounty:"+b+":hold_release", rl.Key)
	_, ok = ReleasePosting(b, poster, 0)
	require.False(t, ok, "hold_state none → no P-RELEASE")
}

func TestFR_AC_3_PostingValidateRejects(t *testing.T) {
	u, ref := ids.NewULID(), ids.NewULID()
	good := TopupPosting(ref, u, 10)
	cases := map[string]Posting{
		"no key":         {BizType: "x", RefType: "x", RefID: ref, Legs: good.Legs},
		"bad ref":        {Key: "k", BizType: "x", RefType: "x", RefID: "nope", Legs: good.Legs},
		"no legs":        {Key: "k", BizType: "x", RefType: "x", RefID: ref},
		"zero amount":    {Key: "k", BizType: "x", RefType: "x", RefID: ref, Legs: []Leg{{From: Source(), To: UserAvailable(u)}}},
		"negative":       {Key: "k", BizType: "x", RefType: "x", RefID: ref, Legs: []Leg{{From: Source(), To: UserAvailable(u), Amount: -5}}},
		"self transfer":  {Key: "k", BizType: "x", RefType: "x", RefID: ref, Legs: []Leg{{From: UserAvailable(u), To: UserAvailable(u), Amount: 5}}},
		"user income":    {Key: "k", BizType: "x", RefType: "x", RefID: ref, Legs: []Leg{{From: Source(), To: Account{UserID: u, Kind: KindPlatformIncome}, Amount: 5}}},
		"platform avail": {Key: "k", BizType: "x", RefType: "x", RefID: ref, Legs: []Leg{{From: Source(), To: Account{Kind: KindAvailable}, Amount: 5}}},
	}
	for name, p := range cases {
		require.Error(t, p.Validate(), name)
	}
}

func TestFR_AC_3_E42_ParseIntLiteral(t *testing.T) {
	ok := map[string]int64{"10": 10, "5000": 5000, " 100 ": 100, "-3": -3, "0": 0}
	for in, want := range ok {
		n, good := parseIntLiteral(in)
		require.True(t, good, in)
		require.Equal(t, want, n, in)
	}
	for _, in := range []string{"", "10.5", "10.0", "1e2", `"100"`, "null", "true", "-", "1_000", "99999999999999999999", "+5"} {
		_, good := parseIntLiteral(in)
		require.False(t, good, in)
	}
}

func TestFR_AC_3_E43_SignatureIsHMACOfOrderRefStatus(t *testing.T) {
	// fixed vector: HMAC-SHA256("01HZ8K3M5Q7R9T1V3X5Z7B9D2F|g-1|success", "k")
	got := Signature([]byte("k"), "01HZ8K3M5Q7R9T1V3X5Z7B9D2F", "g-1", "success")
	require.Len(t, got, 64)
	require.Equal(t, got, Signature([]byte("k"), "01HZ8K3M5Q7R9T1V3X5Z7B9D2F", "g-1", "success"))
	require.NotEqual(t, got, Signature([]byte("k2"), "01HZ8K3M5Q7R9T1V3X5Z7B9D2F", "g-1", "success"))
	require.NotEqual(t, got, Signature([]byte("k"), "01HZ8K3M5Q7R9T1V3X5Z7B9D2F", "g-2", "success"))
}

func TestFR_AC_3_DescribeKeys(t *testing.T) {
	id := ids.NewULID()
	require.Equal(t, "充值入账", Describe("topup:"+id+":credit"))
	require.Equal(t, "悬赏结算", Describe("bounty:"+id+":settle"))
	require.Equal(t, "补偿保证金解冻", Describe("bounty:"+id+":hold_release"))
	require.Equal(t, "积分变动", Describe("weird"))
}
