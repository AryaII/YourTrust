package bounty

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"
)

// requireVerifyInputBody validates body against VerifyInput: the schema itself (types, enums, bounds,
// additionalProperties false), and that every required property is present and no other key is.
func requireVerifyInputBody(t *testing.T, body []byte) {
	t.Helper()
	s := internalSchema(t, "VerifyInput")
	var v any
	require.NoError(t, json.Unmarshal(body, &v))
	require.NoError(t, s.VisitJSON(v), "%s", body)
	obj := v.(map[string]any)
	requireKeys(t, s, obj)
	for _, it := range obj["previous_items"].([]any) {
		requireKeys(t, s.Properties["previous_items"].Value.Items.Value, it.(map[string]any))
	}
}

// TestFR_BT_11_VerifyInputMatchesContract: the response structs have exactly the properties of VerifyInput and of
// its items; a full and a first-attempt answer pass the schema, nullable fields are sent as null and an empty
// previous_items as [] (never null, never left out).
func TestFR_BT_11_VerifyInputMatchesContract(t *testing.T) {
	s := internalSchema(t, "VerifyInput")
	require.False(t, s.AdditionalProperties.Has == nil || *s.AdditionalProperties.Has, "VerifyInput is closed")
	require.Equal(t, schemaFields(s), jsonFields(reflect.TypeOf(VerifyInput{})))
	require.Equal(t, schemaFields(s.Properties["previous_items"].Value.Items.Value), jsonFields(reflect.TypeOf(VerifyItem{})))

	text, src := "网传地铁票价下月上涨一倍", "https://example.com/a"
	full := VerifyInput{
		BountyID: "01J0000000000000000000000A", ClaimID: "01J0000000000000000000000B", ClaimTitle: "地铁票价要涨一倍？",
		ClaimText: &text, Requirements: "请提供官方公告的链接", EvidenceHash: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		PreviousItems: []VerifyItem{{Stance: "refute", Body: "交通委公告", SourceURL: &src}, {Stance: "support", Body: "截图"}},
	}
	first := full
	first.ClaimText, first.PreviousItems = nil, []VerifyItem{}
	for _, in := range []VerifyInput{full, first} {
		body, err := json.Marshal(in)
		require.NoError(t, err)
		requireVerifyInputBody(t, body)
	}
	body, err := json.Marshal(first)
	require.NoError(t, err)
	require.Contains(t, string(body), `"claim_text":null`)
	require.Contains(t, string(body), `"previous_items":[]`)
	body, err = json.Marshal(full)
	require.NoError(t, err)
	require.Contains(t, string(body), `"source_url":null`)

	// the schema check is not vacuous: an extra key, a missing key and a bad stance are refused
	for _, bad := range []string{
		`{"bounty_id":"01J0000000000000000000000A","claim_id":"01J0000000000000000000000B","claim_title":"t","claim_text":null,"requirements":"请提供官方公告的链接","evidence_hash":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855","previous_items":[],"extra":1}`,
		`{"bounty_id":"01J0000000000000000000000A","claim_id":"01J0000000000000000000000B","claim_title":"t","claim_text":null,"requirements":"请提供官方公告的链接","evidence_hash":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"}`,
		`{"bounty_id":"01J0000000000000000000000A","claim_id":"01J0000000000000000000000B","claim_title":"t","claim_text":null,"requirements":"请提供官方公告的链接","evidence_hash":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855","previous_items":[{"stance":"maybe","body":"x","source_url":null}]}`,
	} {
		var v any
		require.NoError(t, json.Unmarshal([]byte(bad), &v))
		require.Error(t, s.VisitJSON(v), bad)
	}
}
