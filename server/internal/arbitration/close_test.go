package arbitration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/arbitration/arbitrationdb"
)

// FR-AR-5: a case that would close for the taker while the compensation percentages could not be read fails before
// any query (tx is nil here, so a query would panic) and pays nothing; the same for fewer or more than three active
// arbitrators. The read error itself never reaches a vote that does not close for the taker (module.go).
func TestFR_AR_5_CloseRefusesWithoutInput(t *testing.T) {
	s := &Service{}
	bid := "01J0000000000000000000000B"
	a := arbitrationdb.Arbitration{ID: "01J0000000000000000000000A", Kind: KindBounty, BountyID: &bid, Status: StatusDeciding, CompensationHold: 40}
	member := func(id, status string) arbitrationdb.ArbitrationMember {
		return arbitrationdb.ArbitrationMember{ArbitratorID: id, Status: status}
	}
	three := []arbitrationdb.ArbitrationMember{member("A1", MemberActive), member("A2", MemberActive), member("A3", MemberActive)}
	ok := CompensationConfig{PctTaker: 10, PctArbitrators: 9}
	broken := CompensationConfig{err: errors.New("config arbitration.compensation_pct_taker: missing")}

	_, err := s.closeBounty(context.Background(), nil, a, three, caseClose{Outcome: OutcomeTaker, ClosedBy: ClosedByVote, Pay: broken}, time.Now())
	require.ErrorContains(t, err, "compensation percentages")

	for name, ms := range map[string][]arbitrationdb.ArbitrationMember{
		"two active":            three[:2],
		"two active, 1 recused": {three[0], three[1], member("A3", MemberRecused)},
		"four active":           append(append([]arbitrationdb.ArbitrationMember{}, three...), member("A4", MemberActive)),
	} {
		_, err := s.closeBounty(context.Background(), nil, a, ms, caseClose{Outcome: OutcomeTaker, ClosedBy: ClosedByVote, Pay: ok}, time.Now())
		require.ErrorIs(t, err, errNotThreeArbitrators, name)
	}
}
