package telemetry

import (
	"bytes"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// contractPath is the contract file, from this package's directory.
var contractPath = filepath.Join("..", "..", "..", "events", "schemas", "telemetry.v1.json")

// The server carries the contract byte for byte (schema_gen.go); after an owner change, `go generate` fixes this.
func TestNfrEvt_SchemaIsTheContract(t *testing.T) {
	raw, err := os.ReadFile(contractPath)
	require.NoError(t, err)
	require.True(t, bytes.Equal(raw, schemaJSON),
		"schema_gen.go differs from events/schemas/telemetry.v1.json: run `go generate ./internal/telemetry`")
}

// Every oneOf branch of the contract is compiled and known by its event_name, with its x-clients.
func TestNfrEvt_SchemaListsEveryEvent(t *testing.T) {
	var doc struct {
		OneOf []struct {
			Title   string   `json:"title"`
			Clients []string `json:"x-clients"`
		} `json:"oneOf"`
	}
	require.NoError(t, json.Unmarshal(schemaJSON, &doc))
	var want []string
	for _, b := range doc.OneOf {
		want = append(want, b.Title)
		require.Equal(t, b.Clients, Contract().Clients(b.Title), b.Title)
	}
	sort.Strings(want)
	require.Equal(t, want, Contract().Names())
	require.Len(t, want, 27) // PRD 12.2 lists 27 events
	require.False(t, Contract().Known("page_scrolled"))
}

// A number literal longer than 64 characters or with an exponent beyond ±400 is refused before it is parsed (no
// huge allocation from 1e999999999); ordinary values, a negative exponent and 7.0 written for an integer pass.
func TestNfrEvt_NumberLiteralsAreBounded(t *testing.T) {
	ev := validEvent(t, "search_submitted")
	for lit, ok := range map[string]bool{
		"7": true, "7.0": true, "7e0": true, "70E-1": true, "1e2": true, "1e+2": true,
		"1e999999999": false, "1e401": false, "1e-401": false, strings.Repeat("1", 65): false,
	} {
		m := clone(ev).(map[string]any)
		m["props"].(map[string]any)["keyword_length"] = json.Number(lit)
		err := Contract().Validate(m)
		if ok {
			require.NoError(t, err, lit)
		} else {
			require.Error(t, err, lit)
		}
	}
}

// A keyword the validator does not implement is refused when compiling, never ignored.
func TestNfrEvt_SchemaRefusesUnknownKeywords(t *testing.T) {
	for _, s := range []string{
		`{"type":"object","minProperties":1}`,
		`{"properties":{"a":{"type":"string","minLength":2}}}`,
		`{"additionalProperties":true}`,
		`{"properties":{"a":{"format":"email"}}}`,
		`{"properties":{"a":{"$ref":"#/definitions/x"}}}`,
	} {
		_, err := Compile([]byte(s))
		require.Error(t, err, s)
	}
}

// samplePatterns are values for the patterns the contract uses; a new pattern fails the test until it gets one.
var samplePatterns = map[string]string{
	"^[0-9A-HJKMNP-TV-Z]{26}$": "01JFZ8Q4W3T2V9X7Y6Z5A4B3C2",
	"^[0-9a-f]{16}$":           "0123456789abcdef",
	"^[a-z_]{1,32}$":           "some_code",
	"^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$": "3f2b8c1e-4d5a-4b6c-8d7e-9f0a1b2c3d4e",
}

// sample returns a value that n accepts (the const, the first branch, the first enum value, the minimum, ...).
func sample(t *testing.T, n *node) any {
	t.Helper()
	if n.refNode != nil {
		return sample(t, n.refNode)
	}
	if n.hasConst {
		return n.constV
	}
	if len(n.oneOf) > 0 {
		return sample(t, n.oneOf[0])
	}
	if len(n.enum) > 0 {
		return n.enum[0]
	}
	if n.pattern != nil {
		v, ok := samplePatterns[n.pattern.String()]
		require.True(t, ok, "no sample for pattern %s", n.pattern)
		return v
	}
	switch n.format {
	case "uuid":
		return "7d1c2f9e-0b3a-4c5d-9e8f-102132435465"
	case "date-time":
		return "2026-12-27T08:00:00Z"
	}
	types := n.types
	if len(types) == 0 {
		types = []string{"object"}
	}
	switch types[0] {
	case "string":
		return "x"
	case "integer", "number":
		if n.minimum != nil {
			return json.Number(n.minimum.RatString())
		}
		return json.Number("0")
	case "boolean":
		return true
	case "null":
		return nil
	case "object":
		m := map[string]any{}
		for _, k := range n.required {
			m[k] = sample(t, n.props[k])
		}
		return m
	}
	t.Fatalf("no sample for type %v", types)
	return nil
}

// validEvent is a valid event of branch name: the required common fields plus the branch's required props.
func validEvent(t *testing.T, name string) map[string]any {
	t.Helper()
	b := Contract().byName[name]
	require.NotNil(t, b, name)
	return map[string]any{
		"event_id":   "7d1c2f9e-0b3a-4c5d-9e8f-102132435465",
		"event_name": name,
		"event_time": "2026-12-27T08:00:00.123Z",
		"client":     sample(t, b.props["client"]),
		"props":      sample(t, b.props["props"]),
	}
}

func clone(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = decode(b, &out)
	return out
}

// corpusCase is one event and whether the contract accepts it.
type corpusCase struct {
	Name  string `json:"name"`
	Value any    `json:"value"`
	Valid bool   `json:"valid"`
}

// corpus builds, for every event of the contract, its generated sample (valid with and without the optional common
// fields, and at each boundary of each prop) and one mutation per rule of each property (missing, wrong type,
// outside its enum, pattern, range or length, an extra key), each refused.
func corpus(t *testing.T) []corpusCase {
	t.Helper()
	s := Contract()
	var out []corpusCase
	for _, name := range s.Names() {
		ev := validEvent(t, name)
		add := func(what string, valid bool, f func(m map[string]any)) {
			m := clone(ev).(map[string]any)
			f(m)
			out = append(out, corpusCase{Name: name + ": " + what, Value: m, Valid: valid})
		}
		add("sample", true, func(map[string]any) {})
		add("all common fields", true, func(m map[string]any) {
			m["user_id"] = "01JFZ8Q4W3T2V9X7Y6Z5A4B3C2"
			m["anon_id"] = "3f2b8c1e-4d5a-4b6c-8d7e-9f0a1b2c3d4e"
			m["session_id"] = strings.Repeat("会", 64) // maxLength counts characters, not bytes
			m["app_version"] = strings.Repeat("9", 32)
			m["request_id"] = "req-1"
			m["received_at"] = "2026-12-27T08:00:01+08:00"
		})
		add("null common fields", true, func(m map[string]any) {
			for _, k := range []string{"user_id", "anon_id", "session_id", "app_version", "request_id"} {
				m[k] = nil
			}
		})
		for _, k := range []string{"event_id", "event_name", "event_time", "client", "props"} {
			add("missing "+k, false, func(m map[string]any) { delete(m, k) })
		}
		add("extra top-level key", false, func(m map[string]any) { m["page_url"] = "https://example.com/a" })
		add("event_id not a uuid", false, func(m map[string]any) { m["event_id"] = "not-a-uuid" })
		add("event_time not RFC 3339", false, func(m map[string]any) { m["event_time"] = "2026-12-27 08:00:00" })
		add("client outside the branch", false, func(m map[string]any) { m["client"] = "admin" })
		add("anon_id not a v4 uuid", false, func(m map[string]any) { m["anon_id"] = "anon" })
		add("user_id not a ULID", false, func(m map[string]any) { m["user_id"] = "u1" })
		add("session_id too long", false, func(m map[string]any) { m["session_id"] = strings.Repeat("s", 65) })
		add("app_version too long", false, func(m map[string]any) { m["app_version"] = strings.Repeat("9", 33) })
		add("props not an object", false, func(m map[string]any) { m["props"] = "x" })
		add("extra prop", false, func(m map[string]any) { m["props"].(map[string]any)["page_url"] = "https://example.com/a" })

		pn := s.byName[name].props["props"]
		for _, k := range pn.required {
			add("missing prop "+k, false, func(m map[string]any) { delete(m["props"].(map[string]any), k) })
		}
		for k, c := range pn.props {
			setProp := func(what string, valid bool, v any) {
				add("prop "+k+" "+what, valid, func(m map[string]any) { m["props"].(map[string]any)[k] = v })
			}
			c0 := c
			if c0.refNode != nil {
				c0 = c0.refNode
			}
			switch {
			case len(c0.types) > 0 && c0.types[0] == "string":
				setProp("wrong type", false, json.Number("1"))
			case len(c0.types) > 0 && (c0.types[0] == "integer" || c0.types[0] == "number"):
				setProp("wrong type", false, "1")
			case len(c0.types) > 0 && c0.types[0] == "boolean":
				setProp("wrong type", false, "true")
			}
			if len(c0.oneOf) > 0 {
				setProp("no oneOf branch (object)", false, map[string]any{})
				setProp("no oneOf branch (array)", false, []any{})
			}
			if len(c0.enum) > 0 {
				setProp("outside enum", false, "zzz_not_listed")
				setProp("last enum value", true, c0.enum[len(c0.enum)-1])
			}
			if c0.pattern != nil {
				setProp("pattern", false, "!")
			}
			if c0.maxLength >= 0 {
				setProp("at maxLength", true, strings.Repeat("y", c0.maxLength))
				setProp("too long", false, strings.Repeat("y", c0.maxLength+1))
			}
			if c0.minimum != nil {
				setProp("at minimum", true, json.Number(c0.minimum.RatString()))
				setProp("below minimum", false, json.Number(new(big.Rat).Sub(c0.minimum, big.NewRat(1, 1)).RatString()))
			}
			if c0.maximum != nil {
				setProp("at maximum", true, json.Number(c0.maximum.RatString()))
				setProp("above maximum", false, json.Number(new(big.Rat).Add(c0.maximum, big.NewRat(1, 1)).RatString()))
			}
			if len(c0.types) > 0 && c0.types[0] == "integer" {
				setProp("fraction", false, json.Number("1.5"))
				setProp("integer written as 2.0", true, json.Number(new(big.Rat).Add(sampleRat(c0), big.NewRat(0, 1)).FloatString(1)))
			}
		}
	}
	return out
}

// sampleRat is the integer sample of an integer node (its minimum, or 0).
func sampleRat(n *node) *big.Rat {
	if n.minimum != nil {
		return n.minimum
	}
	return big.NewRat(0, 1)
}

// Every case of the corpus gets the expected answer. The same corpus was cross-checked once against the Python
// reference implementation jsonschema 4.23 (Draft 2020-12, format assertions on): see README.md.
func TestNfrEvt_ValidatorAcceptsEachEventAndRefusesEachMutation(t *testing.T) {
	s := Contract()
	cases := corpus(t)
	require.Greater(t, len(cases), 27*15)
	for _, c := range cases {
		err := s.Validate(clone(c.Value))
		if c.Valid {
			require.NoError(t, err, c.Name)
		} else {
			require.Error(t, err, c.Name)
			require.True(t, errors.Is(err, ErrInvalid), c.Name)
		}
	}
	if out := os.Getenv("YT_TELEMETRY_CORPUS_OUT"); out != "" { // one-off cross-check, README.md
		b, err := json.Marshal(cases)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(out, b, 0o600))
	}
}
