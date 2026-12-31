package idempotency

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A Pool that cannot run queries (only Begin) makes Lookup fail, never answer a silent "not seen".
func TestLookupNeedsQuerier(t *testing.T) {
	s := &Service{Pool: beginOnly{}}
	_, found, err := s.Lookup(context.Background(), Request{Key: "abcdefgh", Hash: "h"})
	assert.Error(t, err)
	assert.False(t, found)
}

type beginOnly struct{}

func (beginOnly) Begin(context.Context) (pgx.Tx, error) { return nil, errors.New("no") }

func TestValidKey(t *testing.T) {
	for _, k := range []string{"abcdefgh", "A-b_C-1234567", "01HZ8K3M5Q7R9T1V3X5Z7B9D2F"} {
		require.True(t, ValidKey(k), k)
	}
	for _, k := range []string{"", "short", "has space ok", "semi;colon12", string(make([]byte, 65))} {
		require.False(t, ValidKey(k), k)
	}
}

func TestRequestHashCanonical(t *testing.T) {
	a, err := RequestHash("POST", "/api/v1/topup", []byte(`{"amount_cny": 100, "x": {"b":1,"a":2}}`))
	require.NoError(t, err)
	b, err := RequestHash("POST", "/api/v1/topup", []byte(`{"x":{"a":2,"b":1},"amount_cny":100}`))
	require.NoError(t, err)
	require.Equal(t, a, b, "key order and white space do not matter")

	c, _ := RequestHash("POST", "/api/v1/topup", []byte(`{"amount_cny":101}`))
	require.NotEqual(t, a, c)
	d, _ := RequestHash("POST", "/api/v1/other", []byte(`{"amount_cny": 100, "x": {"b":1,"a":2}}`))
	require.NotEqual(t, a, d, "path is part of the hash")
	e, _ := RequestHash("POST", "/api/v1/topup", []byte(`{"amount_cny":100.0}`))
	f, _ := RequestHash("POST", "/api/v1/topup", []byte(`{"amount_cny":100}`))
	require.NotEqual(t, e, f, "numbers keep their literal text (no float rounding)")

	empty1, err := RequestHash("POST", "/p", nil)
	require.NoError(t, err)
	empty2, _ := RequestHash("POST", "/p", []byte("  "))
	require.Equal(t, empty1, empty2)

	_, err = RequestHash("POST", "/p", []byte("{bad"))
	require.Error(t, err)
}
