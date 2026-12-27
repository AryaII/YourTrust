package telemetry

//go:generate go run ./schemagen ../../../events/schemas/telemetry.v1.json schema_gen.go

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Schema is the compiled telemetry schema (events/schemas/telemetry.v1.json). It implements exactly the JSON Schema
// keywords the contract uses; Compile refuses a schema with any other keyword, so a contract change that needs more
// fails the build's tests instead of being ignored silently.
type Schema struct {
	root   *node
	byName map[string]*node // oneOf branch by its event_name const
}

// node is one compiled schema object.
type node struct {
	types            []string
	props            map[string]*node
	required         []string
	additionalFalse  bool
	unevaluatedFalse bool
	oneOf            []*node
	constV           any
	hasConst         bool
	enum             []any
	pattern          *regexp.Regexp
	format           string
	maxLength        int
	minimum, maximum *big.Rat
	ref              string
	refNode          *node
	clients          []string // x-clients of a oneOf branch
}

// annotations carry no validation (2020-12 annotations and the contract's own x- keys).
var annotations = map[string]bool{"$schema": true, "$id": true, "title": true, "description": true, "x-clients": true, "x-priority": true, "$defs": true}

// contractSchema is the contract, compiled at package init; a broken schema_gen.go stops the program at start.
var contractSchema = mustCompile(schemaJSON)

func mustCompile(raw []byte) *Schema {
	s, err := Compile(raw)
	if err != nil {
		panic("telemetry schema: " + err.Error())
	}
	return s
}

// Contract returns the compiled contract schema.
func Contract() *Schema { return contractSchema }

// Compile compiles a schema document.
func Compile(raw []byte) (*Schema, error) {
	var doc map[string]any
	if err := decode(raw, &doc); err != nil {
		return nil, err
	}
	defs := map[string]*node{}
	if d, ok := doc["$defs"].(map[string]any); ok {
		for k, v := range d {
			m, ok := v.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("$defs/%s: not an object", k)
			}
			n, err := compileNode(m, "#/$defs/"+k)
			if err != nil {
				return nil, err
			}
			defs[k] = n
		}
	}
	root, err := compileNode(doc, "#")
	if err != nil {
		return nil, err
	}
	if err := resolve(root, defs); err != nil {
		return nil, err
	}
	s := &Schema{root: root, byName: map[string]*node{}}
	for i, b := range root.oneOf {
		en := b.props["event_name"]
		if en == nil || !en.hasConst {
			return nil, fmt.Errorf("oneOf/%d: no event_name const", i)
		}
		name, ok := en.constV.(string)
		if !ok {
			return nil, fmt.Errorf("oneOf/%d: event_name const is not a string", i)
		}
		s.byName[name] = b
	}
	return s, nil
}

func resolve(n *node, defs map[string]*node) error {
	if n == nil {
		return nil
	}
	if n.ref != "" {
		name, ok := strings.CutPrefix(n.ref, "#/$defs/")
		if !ok || defs[name] == nil {
			return fmt.Errorf("unsupported $ref %q", n.ref)
		}
		n.refNode = defs[name]
	}
	for _, c := range n.props {
		if err := resolve(c, defs); err != nil {
			return err
		}
	}
	for _, c := range n.oneOf {
		if err := resolve(c, defs); err != nil {
			return err
		}
	}
	return nil
}

func compileNode(m map[string]any, at string) (*node, error) {
	n := &node{maxLength: -1}
	for k, v := range m {
		switch k {
		case "type":
			switch t := v.(type) {
			case string:
				n.types = []string{t}
			case []any:
				for _, x := range t {
					s, ok := x.(string)
					if !ok {
						return nil, fmt.Errorf("%s/type: not a string", at)
					}
					n.types = append(n.types, s)
				}
			default:
				return nil, fmt.Errorf("%s/type: bad value", at)
			}
		case "properties":
			pm, ok := v.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%s/properties: not an object", at)
			}
			n.props = map[string]*node{}
			for pk, pv := range pm {
				sub, ok := pv.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("%s/properties/%s: not an object", at, pk)
				}
				c, err := compileNode(sub, at+"/properties/"+pk)
				if err != nil {
					return nil, err
				}
				n.props[pk] = c
			}
		case "required":
			arr, ok := v.([]any)
			if !ok {
				return nil, fmt.Errorf("%s/required: not an array", at)
			}
			for _, x := range arr {
				s, ok := x.(string)
				if !ok {
					return nil, fmt.Errorf("%s/required: not a string", at)
				}
				n.required = append(n.required, s)
			}
		case "additionalProperties", "unevaluatedProperties":
			if b, ok := v.(bool); !ok || b {
				return nil, fmt.Errorf("%s/%s: only false is supported", at, k)
			}
			if k == "additionalProperties" {
				n.additionalFalse = true
			} else {
				n.unevaluatedFalse = true
			}
		case "oneOf":
			arr, ok := v.([]any)
			if !ok {
				return nil, fmt.Errorf("%s/oneOf: not an array", at)
			}
			for i, x := range arr {
				sub, ok := x.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("%s/oneOf/%d: not an object", at, i)
				}
				c, err := compileNode(sub, fmt.Sprintf("%s/oneOf/%d", at, i))
				if err != nil {
					return nil, err
				}
				n.oneOf = append(n.oneOf, c)
			}
		case "const":
			n.constV, n.hasConst = v, true
		case "enum":
			arr, ok := v.([]any)
			if !ok {
				return nil, fmt.Errorf("%s/enum: not an array", at)
			}
			n.enum = arr
		case "pattern":
			s, _ := v.(string)
			re, err := regexp.Compile(s)
			if err != nil {
				return nil, fmt.Errorf("%s/pattern: %w", at, err)
			}
			n.pattern = re
		case "format":
			s, _ := v.(string)
			if s != "uuid" && s != "date-time" {
				return nil, fmt.Errorf("%s/format: %q is not supported", at, s)
			}
			n.format = s
		case "maxLength":
			r, ok := number(v)
			if !ok || !r.IsInt() || r.Sign() < 0 {
				return nil, fmt.Errorf("%s/maxLength: bad value", at)
			}
			n.maxLength = int(r.Num().Int64())
		case "minimum", "maximum":
			r, ok := number(v)
			if !ok {
				return nil, fmt.Errorf("%s/%s: bad value", at, k)
			}
			if k == "minimum" {
				n.minimum = r
			} else {
				n.maximum = r
			}
		case "$ref":
			s, _ := v.(string)
			n.ref = s
		case "x-clients":
			arr, _ := v.([]any)
			for _, x := range arr {
				if s, ok := x.(string); ok {
					n.clients = append(n.clients, s)
				}
			}
		default:
			if !annotations[k] {
				return nil, fmt.Errorf("%s: keyword %q is not supported by the telemetry validator", at, k)
			}
		}
	}
	return n, nil
}

// Names returns the event names of the schema, sorted.
func (s *Schema) Names() []string {
	out := make([]string, 0, len(s.byName))
	for k := range s.byName {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Known reports whether name is an event of the schema.
func (s *Schema) Known(name string) bool { return s.byName[name] != nil }

// Clients returns the x-clients of event name (nil for an unknown name).
func (s *Schema) Clients(name string) []string {
	if b := s.byName[name]; b != nil {
		return slices.Clone(b.clients)
	}
	return nil
}

// Validate checks one decoded event (decode with UseNumber: numbers are json.Number). The error names the path and
// the rule, never the value (props may hold things that must not reach a log).
func (s *Schema) Validate(v any) error { return s.root.validate(v, "") }

// ErrInvalid is wrapped by every validation error.
var ErrInvalid = errors.New("telemetry event does not match the schema")

func fail(path, rule string) error {
	if path == "" {
		path = "/"
	}
	return fmt.Errorf("%w: %s: %s", ErrInvalid, path, rule)
}

func (n *node) validate(v any, path string) error {
	if n.refNode != nil {
		if err := n.refNode.validate(v, path); err != nil {
			return err
		}
	}
	if len(n.types) > 0 && !slices.ContainsFunc(n.types, func(t string) bool { return isType(v, t) }) {
		return fail(path, "type")
	}
	if n.hasConst && !equal(v, n.constV) {
		return fail(path, "const")
	}
	if n.enum != nil && !slices.ContainsFunc(n.enum, func(e any) bool { return equal(v, e) }) {
		return fail(path, "enum")
	}
	if s, ok := v.(string); ok {
		if n.maxLength >= 0 && utf8.RuneCountInString(s) > n.maxLength {
			return fail(path, "maxLength")
		}
		if n.pattern != nil && !n.pattern.MatchString(s) {
			return fail(path, "pattern")
		}
		if n.format != "" && !validFormat(n.format, s) {
			return fail(path, "format")
		}
	}
	if r, ok := number(v); ok {
		if n.minimum != nil && r.Cmp(n.minimum) < 0 {
			return fail(path, "minimum")
		}
		if n.maximum != nil && r.Cmp(n.maximum) > 0 {
			return fail(path, "maximum")
		}
	}
	obj, isObj := v.(map[string]any)
	evaluated := map[string]bool{}
	if isObj {
		for _, k := range n.required {
			if _, ok := obj[k]; !ok {
				return fail(path+"/"+k, "required")
			}
		}
		for k, c := range n.props {
			evaluated[k] = true
			if x, ok := obj[k]; ok {
				if err := c.validate(x, path+"/"+k); err != nil {
					return err
				}
			}
		}
		if n.additionalFalse {
			for k := range obj {
				if n.props[k] == nil {
					return fail(path, "additionalProperties") // not the key: a client-chosen key may hold data
				}
			}
		}
	}
	if len(n.oneOf) > 0 {
		var match *node
		for _, b := range n.oneOf {
			if b.validate(v, path) == nil {
				if match != nil {
					return fail(path, "oneOf: more than one branch")
				}
				match = b
			}
		}
		if match == nil {
			return fail(path, "oneOf: no branch")
		}
		for k := range match.props {
			evaluated[k] = true
		}
	}
	if isObj && n.unevaluatedFalse {
		for k := range obj {
			if !evaluated[k] {
				return fail(path, "unevaluatedProperties") // not the key, as above
			}
		}
	}
	return nil
}

func isType(v any, t string) bool {
	switch t {
	case "string":
		_, ok := v.(string)
		return ok
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "null":
		return v == nil
	case "number":
		_, ok := number(v)
		return ok
	case "integer":
		r, ok := number(v)
		return ok && r.IsInt()
	}
	return false
}

// Bounds on a number literal from a client, checked before big.Rat parses it: a literal like 1e999999999 would
// otherwise make SetString build a number of millions of digits. No telemetry field needs more than these.
const (
	maxNumberLen = 64
	maxExponent  = 400
)

// number returns v as an exact rational; false for a non-number and for a literal outside the bounds above (such a
// value then fails its type check, so the event is dropped).
func number(v any) (*big.Rat, bool) {
	var s string
	switch x := v.(type) {
	case json.Number:
		s = string(x)
	case float64:
		s = fmt.Sprint(x)
	default:
		return nil, false
	}
	if len(s) > maxNumberLen {
		return nil, false
	}
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		exp, err := strconv.Atoi(strings.TrimPrefix(s[i+1:], "+"))
		if err != nil || exp > maxExponent || exp < -maxExponent {
			return nil, false
		}
	}
	r, ok := new(big.Rat).SetString(s) //nolint:gosec // G113: length and exponent bounded above
	return r, ok
}

func equal(a, b any) bool {
	ra, okA := number(a)
	rb, okB := number(b)
	if okA || okB {
		return okA && okB && ra.Cmp(rb) == 0
	}
	switch a.(type) {
	case string, bool, nil:
		return a == b
	}
	return false
}

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func validFormat(f, s string) bool {
	switch f {
	case "uuid":
		return uuidRe.MatchString(s)
	case "date-time":
		_, err := time.Parse(time.RFC3339Nano, s)
		return err == nil
	}
	return false
}

// decode parses JSON keeping numbers exact (json.Number) and refusing trailing data.
func decode(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.More() {
		return errors.New("trailing data after the JSON value")
	}
	return nil
}
