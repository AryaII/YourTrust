package jsonx

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIntLiteral(t *testing.T) {
	ok := map[string]int64{"10": 10, "10000": 10000, " 100 ": 100, "-3": -3, "0": 0, "999999999999999999": 999999999999999999}
	for in, want := range ok {
		n, good := IntLiteral(in)
		require.True(t, good, in)
		require.Equal(t, want, n, in)
	}
	for _, in := range []string{"", "-", "10.5", "10.0", "1e2", `"100"`, "null", "true", "1_000", "+5", "--5", "1000000000000000000"} {
		_, good := IntLiteral(in)
		require.False(t, good, in)
	}
}

func TestObjectAndString(t *testing.T) {
	m, ok := Object([]byte(`{"a":"x","b":1,"c":null}`))
	require.True(t, ok)
	s, ok := String(m["a"])
	require.True(t, ok)
	require.Equal(t, "x", s)
	for _, k := range []string{"b", "c", "missing"} {
		_, ok := String(m[k])
		require.False(t, ok, k)
	}
	for _, b := range []string{`[]`, `null`, `"s"`, `{bad`, ``} {
		_, ok := Object([]byte(b))
		require.False(t, ok, b)
	}
}
