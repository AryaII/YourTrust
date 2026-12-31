//go:build integration

package idempotency

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

func newKey() string { return ids.NewULID() }

// CI-B-032 (a): Lookup answers from one pooled read, without a transaction: not seen, a replay of a finished key,
// 422 for a key bound to another body, 400 for a malformed key; a failed run stores nothing, so the key stays unseen;
// the key of another user is not seen.
func TestLookup_Integration(t *testing.T) {
	pool := testenv.PG(t)
	s := &Service{Pool: pool, Clock: clock.NewFake(time.Now())}
	ctx := context.Background()
	user, other := testenv.NewUser(t, pool, "human"), testenv.NewUser(t, pool, "human")
	h1, err := RequestHash(http.MethodPost, "/api/v1/x", []byte(`{"a":1}`)) // 64 hex chars, as the column stores
	require.NoError(t, err)
	h2, err := RequestHash(http.MethodPost, "/api/v1/x", []byte(`{"a":2}`))
	require.NoError(t, err)
	r := Request{UserID: user, Key: newKey(), Hash: h1}

	_, found, err := s.Lookup(ctx, r)
	require.NoError(t, err)
	assert.False(t, found, "a new key is not seen")

	_, err = s.Run(ctx, r, func(context.Context, pgx.Tx) (int, any, error) { return 0, nil, errors.New("refused") })
	require.Error(t, err)
	_, found, err = s.Lookup(ctx, r)
	require.NoError(t, err)
	assert.False(t, found, "a failed run stores no key")

	var runs atomic.Int32
	fn := func(context.Context, pgx.Tx) (int, any, error) {
		runs.Add(1)
		return http.StatusCreated, map[string]any{"ok": true}, nil
	}
	first, err := s.Run(ctx, r, fn)
	require.NoError(t, err)

	var got Response
	n := testenv.Statements(t, func(ctx context.Context) {
		got, found, err = s.Lookup(ctx, r)
	})
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, http.StatusCreated, got.Status)
	assert.True(t, got.Replayed)
	assert.JSONEq(t, string(first.Body), string(got.Body)) // jsonb re-formats the body, as Run's replay does
	assert.EqualValues(t, 1, n, "one statement, no BEGIN/COMMIT")

	_, found, err = s.Lookup(ctx, Request{UserID: user, Key: r.Key, Hash: h2})
	assert.ErrorIs(t, err, ErrKeyReused)
	assert.False(t, found)

	_, found, err = s.Lookup(ctx, Request{UserID: other, Key: r.Key, Hash: h1})
	require.NoError(t, err)
	assert.False(t, found, "keys are per user")

	_, _, err = s.Lookup(ctx, Request{UserID: user, Key: "short", Hash: h1})
	assert.ErrorIs(t, err, ErrKeyRequired)

	// Run after a "not seen" that raced with a finished first request still replays, and fn runs once in all.
	again, err := s.Run(ctx, r, fn)
	require.NoError(t, err)
	assert.True(t, again.Replayed)
	assert.EqualValues(t, 1, runs.Load())
}
