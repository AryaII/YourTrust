package bounty

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// FR-BT-2 at the domain level: for every rule that ends a bounty, the postings never touch platform_income (the
// 1-point fee is never returned), a mode=human bounty gets its hold back exactly once and ends 'released', a mode=ai
// bounty posts no P-RELEASE and stays 'none'. P-MEDIATE and P-COMPENSATE (B14, B16) ship with M7 and are refused.
func TestFR_BT_2_TerminalRulesNeverRefundFee(t *testing.T) {
	taker, bountyID, posterID := ids.NewULID(), ids.NewULID(), ids.NewULID()
	for _, r := range Rules {
		if !r.To.Terminal() {
			continue
		}
		for _, mode := range []string{ModeHuman, ModeAI} {
			b := bountydb.Bounty{
				ID: bountyID, PosterID: posterID, TakerID: &taker,
				Mode: mode, Reward: 100, Fee: 1, Status: string(r.From), HoldState: HoldNone,
			}
			if mode == ModeHuman {
				b.CompensationHold, b.HoldState = 20, HoldHeld
			}
			ps, hold, err := rulePostings(b, r)
			if contains(r.Postings, PMediate) || contains(r.Postings, PCompensate) {
				require.Error(t, err, "%s %s: M7 postings are not implemented yet", r.ID, r.Trigger)
				continue
			}
			require.NoError(t, err, "%s %s", r.ID, r.Trigger)

			released := int64(0)
			for _, p := range ps {
				require.NoError(t, p.Validate())
				for _, l := range p.Legs {
					assert.NotEqual(t, ledger.KindPlatformIncome, l.From.Kind, "%s: platform_income debited (fee refund)", r.ID)
					assert.NotEqual(t, ledger.KindPlatformIncome, l.To.Kind, "%s: platform_income touched", r.ID)
				}
				if p.Key == "bounty:"+b.ID+":hold_release" {
					released += p.Legs[0].Amount
				}
			}
			net := map[ledger.Account]int64{}
			for _, p := range ps {
				n, _ := p.Deltas()
				for a, d := range n {
					net[a] += d
				}
			}
			// reward and hold leave the poster's frozen account completely; nothing else of the poster moves out.
			assert.Equal(t, -(b.Reward + b.CompensationHold), net[ledger.UserFrozen(b.PosterID)], "%s %s frozen", r.ID, mode)
			if mode == ModeHuman {
				assert.Equal(t, int64(20), released, "%s: hold released once", r.ID)
				assert.Equal(t, HoldReleased, hold, r.ID)
			} else {
				assert.Zero(t, released, "%s: nothing to release for mode=ai", r.ID)
				assert.Equal(t, HoldNone, hold, r.ID)
			}
		}
	}
}

// B4 is the only cancel rule, and only from open (E2: once taken, the poster cannot cancel).
func TestFR_BT_2_E2_CancelOnlyFromOpen(t *testing.T) {
	for _, s := range AllStatuses {
		r, ok := Lookup(s, TrigCancel)
		if s == StatusOpen {
			require.True(t, ok)
			assert.Equal(t, "B4", r.ID)
			assert.Equal(t, StatusCancelled, r.To)
			assert.Equal(t, "cancelled", r.Reason)
			assert.Equal(t, []Posting{PRefund, PRelease}, r.Postings)
			continue
		}
		assert.False(t, ok, "cancel from %s must be illegal", s)
	}
}

func contains(ps []Posting, p Posting) bool {
	for _, x := range ps {
		if x == p {
			return true
		}
	}
	return false
}
