package vote

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
)

// TestFR_CL_4_ParseRequest: VoteRequest — like takes like or dislike (CI-O-002), credibility only credible,
// partly_credible (CI-O-003) or not_credible.
func TestFR_CL_4_ParseRequest(t *testing.T) {
	ok := map[string]Request{
		`{"kind":"like","value":"like"}`:                   {Kind: "like", Value: "like"},
		`{"kind":"like","value":"dislike"}`:                {Kind: "like", Value: "dislike"},
		`{"kind":"credibility","value":"credible"}`:        {Kind: "credibility", Value: "credible"},
		`{"kind":"credibility","value":"partly_credible"}`: {Kind: "credibility", Value: "partly_credible"},
		`{"value":"not_credible","kind":"credibility"}`:    {Kind: "credibility", Value: "not_credible"},
	}
	for body, want := range ok {
		got, err := ParseRequest([]byte(body))
		require.NoError(t, err, body)
		require.Equal(t, want, got, body)
	}
	bad := map[string]string{
		`{"kind":"like","value":"credible"}`:               "value",
		`{"kind":"credibility","value":"like"}`:            "value",
		`{"kind":"credibility","value":"dislike"}`:         "value",
		`{"kind":"like","value":"not_credible"}`:           "value",
		`{"kind":"like","value":"partly_credible"}`:        "value",
		`{"kind":"credibility","value":"partly"}`:          "value",
		`{"kind":"credibility","value":"Partly_Credible"}`: "value",
		`{"kind":"like","value":"Dislike"}`:                "value",
		`{"kind":"credibility"}`:                           "value",
		`{"kind":"credibility","value":1}`:                 "value",
		`{"kind":"dislike","value":"like"}`:                "kind",
		`{"value":"like"}`:                                 "kind",
		`{"kind":null,"value":"like"}`:                     "kind",
		`[]`:                                               "body",
		`not json`:                                         "body",
		`{"kind":"like","value":"like"} trailer`:           "body",
	}
	for body, field := range bad {
		_, err := ParseRequest([]byte(body))
		var e *yterr.Error
		require.True(t, errors.As(err, &e), body)
		require.Equal(t, 400, e.Status, body)
		require.Contains(t, toJSONFields(e), field, body)
	}
}

func toJSONFields(e *yterr.Error) []string {
	var out []string
	if d, ok := e.Details.(map[string]any); ok {
		fs, _ := d["fields"].([]yterr.FieldError)
		for _, f := range fs {
			out = append(out, f.Field)
		}
	}
	return out
}
