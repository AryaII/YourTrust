package ledger

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFR_CL_6_TipPostingShape: P-TIP is one leg tipper.available → author.available, key tip:{idem}:pay with
// idem = <tipper>.<Idempotency-Key>, ref the tips row; it validates and nets to zero.
func TestFR_CL_6_TipPostingShape(t *testing.T) {
	const tip, tipper, author = "01J0000000000000000000T1P0", "01J00000000000000000000AAA", "01J00000000000000000000BBB"
	idem := TipIdem(tipper, "click-123_ab")
	require.Equal(t, tipper+".click-123_ab", idem)
	p := TipPosting(tip, idem, tipper, author, 30)
	require.NoError(t, p.Validate())
	require.Equal(t, "tip:"+tipper+".click-123_ab:pay", p.Key)
	require.Len(t, strings.Split(p.Key, ":"), 3, "the posting key keeps three parts")
	require.Equal(t, BizTip, p.BizType)
	require.Equal(t, RefTip, p.RefType)
	require.Equal(t, tip, p.RefID)
	require.Equal(t, []Leg{{From: UserAvailable(tipper), To: UserAvailable(author), Amount: 30}}, p.Legs)
	net, _ := p.Deltas()
	require.Equal(t, int64(-30), net[UserAvailable(tipper)])
	require.Equal(t, int64(30), net[UserAvailable(author)])
	require.Equal(t, "证据打赏", Describe(p.Key))
}

// TestFR_CL_6_TipPostingRejectsSelf: a posting from an account to itself never validates (the tipper ≠ author rule
// has a third guard below the handler check and the trigger).
func TestFR_CL_6_TipPostingRejectsSelf(t *testing.T) {
	const u = "01J00000000000000000000AAA"
	require.Error(t, TipPosting("01J0000000000000000000T1P0", TipIdem(u, "k-12345678"), u, u, 1).Validate())
	require.Error(t, TipPosting("01J0000000000000000000T1P0", TipIdem(u, "k-12345678"), u, "01J00000000000000000000BBB", 0).Validate())
}
