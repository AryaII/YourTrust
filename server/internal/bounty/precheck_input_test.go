package bounty

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/require"
)

var (
	internalOnce sync.Once
	internalDoc  *openapi3.T
	internalErr  error
)

// internalSchema returns components.schemas[name] of api/internal.openapi.yaml. No code is generated from that file,
// so the tests below are what keep the hand-written structs and the contract together.
func internalSchema(t *testing.T, name string) *openapi3.Schema {
	t.Helper()
	internalOnce.Do(func() {
		internalDoc, internalErr = openapi3.NewLoader().LoadFromFile(filepath.Join("..", "..", "..", "api", "internal.openapi.yaml"))
	})
	require.NoError(t, internalErr)
	s := internalDoc.Components.Schemas[name]
	require.NotNil(t, s, name)
	return s.Value
}

// requirePrecheckInputBody validates body against PrecheckInput: the schema itself (types, enums, bounds,
// additionalProperties false), and, field by field, that every required property is present and no other key is.
func requirePrecheckInputBody(t *testing.T, body []byte) {
	t.Helper()
	s := internalSchema(t, "PrecheckInput")
	var v any
	require.NoError(t, json.Unmarshal(body, &v))
	require.NoError(t, s.VisitJSON(v), "%s", body)
	obj := v.(map[string]any)
	requireKeys(t, s, obj)
	for _, it := range obj["items"].([]any) {
		requireKeys(t, s.Properties["items"].Value.Items.Value, it.(map[string]any))
	}
}

func requireKeys(t *testing.T, s *openapi3.Schema, obj map[string]any) {
	t.Helper()
	for _, r := range s.Required {
		require.Contains(t, obj, r, "required %q", r)
	}
	for k := range obj {
		require.Contains(t, s.Properties, k, "%q is not in the contract", k)
	}
}

// jsonFields lists the JSON names of struct type typ.
func jsonFields(typ reflect.Type) []string {
	var out []string
	for i := 0; i < typ.NumField(); i++ {
		out = append(out, strings.Split(typ.Field(i).Tag.Get("json"), ",")[0])
	}
	sort.Strings(out)
	return out
}

func schemaFields(s *openapi3.Schema) []string {
	var out []string
	for k := range s.Properties {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestFR_BT_5_PrecheckInputMatchesContract: the response structs have exactly the properties of PrecheckInput and
// of its items, a full and a minimal answer both pass the schema with every required field and no other, and the
// optional fields are sent as null rather than left out (nothing for the client to guess).
func TestFR_BT_5_PrecheckInputMatchesContract(t *testing.T) {
	s := internalSchema(t, "PrecheckInput")
	require.False(t, s.AdditionalProperties.Has == nil || *s.AdditionalProperties.Has, "PrecheckInput is closed")
	require.Equal(t, schemaFields(s), jsonFields(reflect.TypeOf(PrecheckInput{})))
	require.Equal(t, schemaFields(s.Properties["items"].Value.Items.Value), jsonFields(reflect.TypeOf(PrecheckItem{})))

	note, src := "两条证据互相印证", "https://example.com/a"
	full := PrecheckInput{
		BountyID: "01J0000000000000000000000A", SubmissionID: "01J0000000000000000000000B", Seq: 3,
		Requirements: "请提供原始报道的链接和发布时间", Note: &note,
		Items: []PrecheckItem{
			{Stance: "refute", Body: "原始报道写的是 2019 年", SourceURL: &src, MaterialCount: 0},
			{Stance: "support", Body: "官方公告截图", MaterialCount: 5},
		},
	}
	minimal := PrecheckInput{
		BountyID: full.BountyID, SubmissionID: full.SubmissionID, Seq: 1, Requirements: full.Requirements,
		Items: []PrecheckItem{{Stance: "support", Body: "x", MaterialCount: 1}},
	}
	for _, in := range []PrecheckInput{full, minimal} {
		body, err := json.Marshal(in)
		require.NoError(t, err)
		requirePrecheckInputBody(t, body)
	}
	body, err := json.Marshal(minimal)
	require.NoError(t, err)
	require.Contains(t, string(body), `"note":null`)
	require.Contains(t, string(body), `"source_url":null`)

	// the schema check is not vacuous: an extra key, a missing key and a bad stance are refused
	for _, bad := range []string{
		`{"bounty_id":"01J0000000000000000000000A","submission_id":"01J0000000000000000000000B","seq":1,"requirements":"请提供原始报道的链接","items":[{"stance":"support","body":"x","material_count":0}],"extra":1}`,
		`{"bounty_id":"01J0000000000000000000000A","submission_id":"01J0000000000000000000000B","seq":1,"requirements":"请提供原始报道的链接","items":[{"stance":"support","body":"x"}]}`,
		`{"bounty_id":"01J0000000000000000000000A","submission_id":"01J0000000000000000000000B","seq":1,"requirements":"请提供原始报道的链接","items":[{"stance":"maybe","body":"x","material_count":0}]}`,
	} {
		var v any
		require.NoError(t, json.Unmarshal([]byte(bad), &v))
		require.Error(t, s.VisitJSON(v), bad)
	}
}
