package claim

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// TestFR_CL_7_ParseFavourite: target_type is claim or bounty, target_id a ULID; anything else is 400 with the field.
func TestFR_CL_7_ParseFavourite(t *testing.T) {
	id := ids.NewULID()
	in, err := ParseFavourite([]byte(`{"target_type":"claim","target_id":"` + id + `"}`))
	require.NoError(t, err)
	require.Equal(t, FavouriteInput{TargetType: FavouriteClaim, TargetID: id}, in)
	in, err = ParseFavourite([]byte(`{"target_type":"bounty","target_id":"` + id + `"}`))
	require.NoError(t, err)
	require.Equal(t, FavouriteBounty, in.TargetType)

	for name, tc := range map[string]struct {
		body  string
		field string
	}{
		"not an object":  {`[]`, "body"},
		"not json":       {`{`, "body"},
		"type missing":   {`{"target_id":"` + id + `"}`, "target_type"},
		"type unknown":   {`{"target_type":"user","target_id":"` + id + `"}`, "target_type"},
		"type not text":  {`{"target_type":1,"target_id":"` + id + `"}`, "target_type"},
		"id missing":     {`{"target_type":"claim"}`, "target_id"},
		"id not a ulid":  {`{"target_type":"claim","target_id":"abc"}`, "target_id"},
		"id not text":    {`{"target_type":"claim","target_id":5}`, "target_id"},
		"id lower ulid?": {`{"target_type":"claim","target_id":"` + id[:25] + `!"}`, "target_id"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseFavourite([]byte(tc.body))
			var ye *yterr.Error
			require.True(t, errors.As(err, &ye), "%v", err)
			require.Equal(t, http.StatusBadRequest, ye.Status)
			require.Equal(t, oapi.VALIDATIONFAILED, ye.Code)
			fields := ye.Details.(map[string]any)["fields"].([]yterr.FieldError)
			found := false
			for _, f := range fields {
				found = found || f.Field == tc.field
			}
			require.True(t, found, "field %s in %v", tc.field, fields)
		})
	}
}
