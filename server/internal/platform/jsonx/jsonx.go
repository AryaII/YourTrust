// Package jsonx holds strict JSON helpers shared by the modules. Money and counts are integers (AGENTS.md §8), so a
// request field is accepted only as a bare JSON integer literal: 10.0, 1e2 and "10" are rejected, never truncated.
package jsonx

import (
	"encoding/json"
	"strings"
)

// IntLiteral parses raw (the JSON text of one value) as a bare integer: optional leading '-', digits only, at most
// 18 digits (always fits int64).
func IntLiteral(raw string) (int64, bool) {
	raw = strings.TrimSpace(raw)
	digits := strings.TrimPrefix(raw, "-")
	if digits == "" || len(digits) > 18 {
		return 0, false
	}
	var n int64
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int64(c-'0')
	}
	if raw[0] == '-' {
		n = -n
	}
	return n, true
}

// Object decodes body as a JSON object into its raw fields. ok is false for anything that is not an object.
func Object(body []byte) (map[string]json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil || m == nil {
		return nil, false
	}
	return m, true
}

// String decodes raw as a JSON string. ok is false when the field is absent, null or not a string.
func String(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var s *string
	if err := json.Unmarshal(raw, &s); err != nil || s == nil {
		return "", false
	}
	return *s, true
}
