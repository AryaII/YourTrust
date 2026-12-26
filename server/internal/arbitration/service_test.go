package arbitration

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/arbitration/arbitrationdb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// A malformed id never reaches the database: getArbitration answers 404 and ForBounty "no arbitration" (both are
// called with a nil transaction here, so any query would panic).
func TestFR_AR_1_MalformedIDsNeedNoQuery(t *testing.T) {
	s := &Service{}
	_, err := s.Get(context.Background(), nil, "01J0000000000000000000000C", "not-a-ulid")
	require.ErrorIs(t, err, yterr.ErrNotFound)
	id, err := ForBounty(context.Background(), nil, "x")
	require.NoError(t, err)
	assert.Equal(t, "", id)
}

// Until module B builds its ticket writer (CI-A-022) the request opens no ticket and does not fail on it.
func TestFR_AR_1_NoTicketsByDefault(t *testing.T) {
	s := &Service{}
	assert.Equal(t, NoTickets{}, s.tickets())
	require.NoError(t, s.tickets().OpenArbitrationRequest(context.Background(), nil, TicketRequest{}))
	custom := &recordingTickets{}
	s.Tickets = custom
	assert.Same(t, custom, s.tickets())
}

type recordingTickets struct{ got []TicketRequest }

func (r *recordingTickets) OpenArbitrationRequest(_ context.Context, _ pgx.Tx, t TicketRequest) error {
	r.got = append(r.got, t)
	return nil
}

// A mediation round is shown from the reader's side: the poster's answer is "mine" for the poster and "other" for
// the taker; an arbitrator and a dissenter see neither answer. The deadline is in UTC.
func TestFR_AR_1_RoundViewByRole(t *testing.T) {
	accept, reject := "accept", "reject"
	loc := time.FixedZone("UTC+8", 8*3600)
	r := arbitrationdb.ArbitrationRound{N: 2, Ratio: 60, PosterResp: &accept, TakerResp: &reject,
		Deadline: time.Date(2026, 12, 27, 8, 0, 0, 0, loc)}
	resp := func(v oapi.ArbRound) [2]string {
		out := [2]string{"-", "-"}
		if v.MyResponse != nil {
			out[0] = string(*v.MyResponse)
		}
		if v.OtherResponse != nil {
			out[1] = string(*v.OtherResponse)
		}
		return out
	}
	assert.Equal(t, [2]string{"accept", "reject"}, resp(roundView(r, oapi.ArbitrationViewMyRolePoster)))
	assert.Equal(t, [2]string{"reject", "accept"}, resp(roundView(r, oapi.ArbitrationViewMyRoleTaker)))
	assert.Equal(t, [2]string{"-", "-"}, resp(roundView(r, oapi.ArbitrationViewMyRoleArbitrator)))
	assert.Equal(t, [2]string{"-", "-"}, resp(roundView(r, oapi.ArbitrationViewMyRoleDissenter)))
	v := roundView(r, oapi.ArbitrationViewMyRolePoster)
	assert.Equal(t, 2, v.N)
	assert.Equal(t, oapi.N60, v.Ratio)
	assert.Equal(t, time.UTC, v.Deadline.Location())
	assert.True(t, v.Deadline.Equal(r.Deadline))
}
