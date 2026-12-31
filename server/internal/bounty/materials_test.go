package bounty

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// fakeMaterials is the test object store: every key is a PNG of 100 + len(key) bytes unless err is set; download
// links are derived from the key, so two reads of one submission are equal.
type fakeMaterials struct {
	mu    sync.Mutex
	err   error
	calls []string // userID of each Verify call
	// hang, when set, makes Verify wait until it is closed or the caller's context ends (a store that does not
	// answer); entered, when set, receives one value per waiting call.
	hang    chan struct{}
	entered chan struct{}
}

func (f *fakeMaterials) Verify(ctx context.Context, userID string, keys []string) ([]Material, error) {
	f.mu.Lock()
	hang, entered := f.hang, f.entered
	f.mu.Unlock()
	if hang != nil {
		if entered != nil {
			entered <- struct{}{}
		}
		select {
		case <-hang:
		case <-ctx.Done():
			return nil, ErrMaterialsUnavailable
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, userID)
	if f.err != nil {
		return nil, f.err
	}
	out := make([]Material, 0, len(keys))
	for _, k := range keys {
		out = append(out, Material{Key: k, Mime: "image/png", Size: int64(100 + len(k))})
	}
	return out, nil
}

func (f *fakeMaterials) DownloadURL(_ context.Context, key string) (string, error) {
	return fakeURL(key), nil
}

func fakeURL(key string) string {
	return "https://minio.test/yt-materials/" + key + "?X-Amz-Expires=900"
}

func strs(v ...string) *[]string { return &v }

// verifyMaterials asks the store once per item that has keys, as the caller, and keeps one metadata entry per key.
func TestFR_BT_4_VerifyMaterialsStoresMeta(t *testing.T) {
	f := &fakeMaterials{}
	s := &Service{Materials: f}
	src := "https://example.com/a"
	in := []oapi.SubmissionEvidence{
		{Stance: "refute", Body: "a", SourceUrl: &src},
		{Stance: "support", Body: "b", MaterialKeys: strs("k/1", "k/22")},
	}
	out, err := s.verifyMaterials(context.Background(), "U1", in)
	require.NoError(t, err)
	require.Len(t, out, 2)
	assert.Equal(t, []string{"U1"}, f.calls)
	assert.Nil(t, out[0].MaterialMeta)
	require.Len(t, out[1].MaterialMeta, 2)
	assert.Equal(t, "image/png", out[1].MaterialMeta[0].Mime)
	assert.EqualValues(t, 103, out[1].MaterialMeta[0].Size)
	assert.EqualValues(t, 104, out[1].MaterialMeta[1].Size)
	assert.True(t, ids.ValidULID(out[1].MaterialMeta[0].ID))
	assert.NotEqual(t, out[1].MaterialMeta[0].ID, out[1].MaterialMeta[1].ID)
}

// A refused key answers 400 VALIDATION_FAILED on that item's material_keys, for an invalid object and for a store
// that cannot answer (no store configured included); any other store error stays an internal error.
func TestFR_BT_4_VerifyMaterialsRefused(t *testing.T) {
	in := []oapi.SubmissionEvidence{{Stance: "refute", Body: "a"}, {Stance: "support", Body: "b", MaterialKeys: strs("k/1")}}
	for _, tc := range []struct {
		store Materials
		rule  string
	}{
		{&fakeMaterials{err: fmt.Errorf("material 0: %w", ErrMaterialInvalid)}, "material_key"},
		{&fakeMaterials{err: fmt.Errorf("store down: %w", ErrMaterialsUnavailable)}, "unavailable"},
		{NoMaterials{}, "unavailable"},
	} {
		_, err := (&Service{Materials: tc.store}).verifyMaterials(context.Background(), "U1", in)
		var ye *yterr.Error
		require.ErrorAs(t, err, &ye)
		assert.Equal(t, http.StatusBadRequest, ye.Status)
		fields := ye.Details.(map[string]any)["fields"].([]yterr.FieldError)
		require.Len(t, fields, 1)
		assert.Equal(t, "evidence[1].material_keys", fields[0].Field)
		assert.Equal(t, tc.rule, fields[0].Rule)
	}
	_, err := (&Service{Materials: &fakeMaterials{err: errors.New("boom")}}).verifyMaterials(context.Background(), "U1", in)
	var ye *yterr.Error
	require.Error(t, err)
	assert.False(t, errors.As(err, &ye), "an unknown store error is a 500, not a validation error")
}

// submissionOf gives each item with stored metadata one MaterialRef per key, in order, with a signed link; an item
// stored before the metadata existed keeps its keys and gets no materials.
func TestFR_BT_6_SubmissionMaterials(t *testing.T) {
	refs := `[{"stance":"support","body":"b","material_keys":["k/1","k/22"],
		"material_meta":[{"id":"01HZZZZZZZZZZZZZZZZZZZZZZ1","mime":"image/png","size_bytes":103},
		                 {"id":"01HZZZZZZZZZZZZZZZZZZZZZZ2","mime":"application/pdf","size_bytes":9}]},
		{"stance":"refute","body":"old","material_keys":["k/old"]}]`
	row := bountydb.BountySubmission{ID: "S", EvidenceRefs: []byte(refs)}
	sub, err := (&Service{Materials: &fakeMaterials{}}).submissionOf(context.Background(), row)
	require.NoError(t, err)
	require.Len(t, sub.Evidence, 2)
	require.NotNil(t, sub.Evidence[0].Materials)
	assert.Equal(t, []oapi.MaterialRef{
		{Id: "01HZZZZZZZZZZZZZZZZZZZZZZ1", Mime: "image/png", SizeBytes: 103, DownloadUrl: fakeURL("k/1")},
		{Id: "01HZZZZZZZZZZZZZZZZZZZZZZ2", Mime: "application/pdf", SizeBytes: 9, DownloadUrl: fakeURL("k/22")},
	}, *sub.Evidence[0].Materials)
	assert.Nil(t, sub.Evidence[1].Materials)
	assert.Equal(t, []string{"k/old"}, *sub.Evidence[1].MaterialKeys)

	// degrade: a link that cannot be signed drops that item's materials only; the rest of the submission loads
	sub, err = (&Service{Materials: NoMaterials{}}).submissionOf(context.Background(), row)
	require.NoError(t, err)
	require.Len(t, sub.Evidence, 2)
	assert.Nil(t, sub.Evidence[0].Materials)
	assert.Equal(t, []string{"k/1", "k/22"}, *sub.Evidence[0].MaterialKeys)
	assert.Equal(t, "b", sub.Evidence[0].Body)
}

// Wallet.bounty_fees (module ledger) reads the same config_params keys that publishing (B1) charges by.
func TestFR_AC_3_WalletBountyFeeParamsMatchPublish(t *testing.T) {
	assert.Equal(t, ParamPublishFee, ledger.ParamBountyPublishFee)
	assert.Equal(t, []string{ParamPctTaker, ParamPctArbitrators, ParamPctPlatform},
		[]string{ledger.ParamCompensationPctTaker, ledger.ParamCompensationPctArbiters, ledger.ParamCompensationPctPlatform})
}
