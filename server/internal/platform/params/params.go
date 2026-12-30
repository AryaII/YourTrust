// Package params reads the business numbers in config_params (docs/conventions.md §10) with a 30 s cache.
// Values are JSON; money and counts are read as int64 only (AGENTS.md §8: no floats in money code).
package params

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
	"github.com/AryaII/yourtrust/server/internal/platform/params/paramsdb"
)

// TTL is how long a value is served from memory before it is read again.
const TTL = 30 * time.Second

// CacheName is the cache label of cache_requests_total for this cache (platform/metrics, CI-O-010): one hit or miss
// per value read, whatever the key.
const CacheName = "config_params"

// Reader returns config_params values. Safe for concurrent use.
type Reader struct {
	q     *paramsdb.Queries
	clk   clock.Clock
	mu    sync.Mutex
	cache map[string]entry
}

type entry struct {
	raw []byte
	at  time.Time
}

// New returns a Reader over db (a pool or a transaction).
func New(db paramsdb.DBTX, clk clock.Clock) *Reader {
	return &Reader{q: paramsdb.New(db), clk: clk, cache: map[string]entry{}}
}

// Int returns the integer value of key. A missing key or a non-integer value is an error (a contract bug, not user input).
func (r *Reader) Int(ctx context.Context, key string) (int64, error) {
	raw, err := r.raw(ctx, key)
	if err != nil {
		return 0, err
	}
	return parseInt(raw)
}

// JSON decodes the value of key into v (for structured parameters such as bounty.min_reputation_tiers).
func (r *Reader) JSON(ctx context.Context, key string, v any) error {
	raw, err := r.raw(ctx, key)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("config_params %q: %w", key, err)
	}
	return nil
}

func parseInt(raw []byte) (int64, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return 0, fmt.Errorf("not a number: %s", raw)
	}
	n, ok := v.(json.Number) // a quoted "10" decodes to string and is rejected
	if !ok {
		return 0, fmt.Errorf("not a number: %s", raw)
	}
	i, err := n.Int64()
	if err != nil {
		return 0, fmt.Errorf("not an integer: %s", raw)
	}
	return i, nil
}

func (r *Reader) raw(ctx context.Context, key string) ([]byte, error) {
	now := r.clk.Now()
	r.mu.Lock()
	e, ok := r.cache[key]
	r.mu.Unlock()
	hit := ok && now.Sub(e.at) < TTL && !now.Before(e.at)
	metrics.CacheResult(CacheName, hit)
	if hit {
		return e.raw, nil
	}
	raw, err := r.q.GetParam(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("config_params %q: %w", key, err)
	}
	r.mu.Lock()
	r.cache[key] = entry{raw: raw, at: now}
	r.mu.Unlock()
	return raw, nil
}
