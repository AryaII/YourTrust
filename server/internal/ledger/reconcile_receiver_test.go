package ledger

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/ledger/ledgerdb"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// fakeAuthors is Evidences for the receiver check: a fixed map, and the batches it was asked for.
type fakeAuthors struct {
	authors map[string]string
	calls   [][]string
	err     error
}

func (f *fakeAuthors) ForTip(context.Context, pgx.Tx, string) (EvidenceFacts, error) {
	return EvidenceFacts{}, errors.New("not used")
}

func (f *fakeAuthors) Authors(_ context.Context, _ pgx.Tx, evidenceIDs []string) (map[string]string, error) {
	f.calls = append(f.calls, append([]string(nil), evidenceIDs...))
	if f.err != nil {
		return nil, f.err
	}
	out := map[string]string{}
	for _, id := range evidenceIDs {
		if a, ok := f.authors[id]; ok {
			out[id] = a
		}
	}
	return out, nil
}

// TestNfrCons_TipReceiver (CI-A-019 (2)): a P-TIP must credit exactly one account, the available account of the
// evidence author. A tip paid to the author passes; paid to another user, credited twice, credited to no user account
// (receiver ""), or for an evidence the reader does not know, it is one tip_receiver diff with the tip as ref.
func TestNfrCons_TipReceiver(t *testing.T) {
	ev1, ev2, unknown := ids.NewULID(), ids.NewULID(), ids.NewULID()
	ok1, ok2, wrong, twice, noUser, lost := ids.NewULID(), ids.NewULID(), ids.NewULID(), ids.NewULID(), ids.NewULID(), ids.NewULID()
	f := &fakeAuthors{authors: map[string]string{ev1: rcAuthor, ev2: rcTaker}}
	rows := []ledgerdb.ReconcileTipReceiversRow{
		{ID: ok1, EvidenceID: ev1, Receiver: rcAuthor, Credits: 1},
		{ID: ok2, EvidenceID: ev2, Receiver: rcTaker, Credits: 1},
		{ID: wrong, EvidenceID: ev1, Receiver: rcTipper, Credits: 1},
		{ID: twice, EvidenceID: ev1, Receiver: rcAuthor, Credits: 2},
		{ID: noUser, EvidenceID: ev2, Receiver: "", Credits: 1},
		{ID: lost, EvidenceID: unknown, Receiver: rcAuthor, Credits: 1},
	}
	got, err := tipReceiverDiffs(context.Background(), nil, f, rows)
	require.NoError(t, err)
	want := []Diff{}
	for _, id := range []string{wrong, twice, noUser, lost} {
		want = append(want, Diff{Kind: DiffTipReceiver, Ref: id, Expected: 1, Actual: 0})
	}
	assert.Equal(t, want, got)
	assert.Equal(t, [][]string{{ev1, ev2, unknown}}, f.calls, "each evidence asked once, in one batch")
}

// TestNfrCons_TipReceiverBatches: the evidence ids go to Evidences.Authors in batches of at most authorsChunk (one
// query each), every tip is still judged, and an error of the reader fails the run instead of passing silently.
func TestNfrCons_TipReceiverBatches(t *testing.T) {
	f := &fakeAuthors{authors: map[string]string{}}
	rows := make([]ledgerdb.ReconcileTipReceiversRow, authorsChunk+5)
	for i := range rows {
		ev := ids.NewULID()
		f.authors[ev] = rcAuthor
		rows[i] = ledgerdb.ReconcileTipReceiversRow{ID: ids.NewULID(), EvidenceID: ev, Receiver: rcAuthor, Credits: 1}
	}
	rows[len(rows)-1].Receiver = rcTipper
	got, err := tipReceiverDiffs(context.Background(), nil, f, rows)
	require.NoError(t, err)
	assert.Equal(t, []Diff{{DiffTipReceiver, rows[len(rows)-1].ID, 1, 0}}, got)
	require.Len(t, f.calls, 2)
	assert.Len(t, f.calls[0], authorsChunk)
	assert.Len(t, f.calls[1], 5)

	f.err = errors.New("connection refused")
	_, err = tipReceiverDiffs(context.Background(), nil, f, rows)
	require.ErrorIs(t, err, f.err)
}

// TestNfrCons_ReconcileNeedsEvidences: without an Evidences the run refuses to start rather than skip the check.
func TestNfrCons_ReconcileNeedsEvidences(t *testing.T) {
	_, err := Reconcile(context.Background(), nil, nil, nil, nil, time.Time{})
	require.ErrorIs(t, err, errNoEvidences)
}
