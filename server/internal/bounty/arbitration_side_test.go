package bounty

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// FR-AR-2: CloseArbitration applies B15 (outcome poster) only. B14 (taker, FR-AR-5) and B16 (mediated, FR-AR-3) answer
// ErrOutcomeNotBuilt before any query (the transaction is nil here, so a query would panic), and so does an unknown
// outcome. B15 itself is covered end to end by cmd/api TestFR_AR_2_VotePosterWins_Integration.
func TestFR_AR_2_CloseArbitrationOutcomes(t *testing.T) {
	side := ArbitrationSide{}
	for _, o := range []string{ArbitrationOutcomeTaker, ArbitrationOutcomeMediated, "", "upheld"} {
		err := side.CloseArbitration(context.Background(), nil, "01J0000000000000000000000C", o, time.Now())
		require.ErrorIs(t, err, ErrOutcomeNotBuilt, o)
	}
	r, ok := Lookup(StatusArbitrating, TrigArbitratedPoster)
	require.True(t, ok)
	assert.Equal(t, "B15", r.ID)
	assert.Equal(t, StatusRefunded, r.To)
	assert.Equal(t, []Posting{PRefund, PRelease}, r.Postings)
}
