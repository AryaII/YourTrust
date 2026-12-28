package telemetry

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/telemetry/telemetrydb"
)

const (
	// DefaultAheadDays: partitions exist for today and the next 3 UTC days, so a worker that is down for a weekend
	// still finds tomorrow's partition in place.
	DefaultAheadDays = 3
	// PartitionEvery is how often the worker job runs Ensure.
	PartitionEvery = time.Hour

	partitionPrefix = "telemetry_events_p"
	dayLayout       = "20060102"
)

// partitionLock is the advisory lock key that serialises partition changes between worker instances.
const partitionLock int64 = 0x7e1e_6e7a // "telemetry" partitions; any constant unique in this database

// The partition DDL. Identifiers and range bounds cannot be $n parameters, and Go never builds SQL text at run time
// (TestNfrSec_SQLIsParameterised): the day travels as a $1 value into a transaction-local setting, and the DO block
// derives the partition name and the UTC bounds from it inside PostgreSQL, quoting them with format's %I and %L.
// A value that is not a date fails the ::date cast; the name can only be telemetry_events_pYYYYMMDD.
const (
	sqlAdvisoryLock = "SELECT pg_advisory_xact_lock($1)"
	// sqlLockTimeout bounds each lock wait of the partition DDL (the default partition; the parent for DROP): a long
	// read on telemetry_events makes Ensure fail and retry next hour instead of queueing the writer behind it.
	sqlLockTimeout = "SET LOCAL lock_timeout = '5s'"
	sqlSetDay      = "SELECT set_config('yt.telemetry_day', $1, true)"

	// sqlCreateDay: re-check under the lock, then create, move the day's rows out of the default partition, attach.
	sqlCreateDay = `DO $do$
DECLARE
  d     date        := current_setting('yt.telemetry_day')::date;
  part  text        := 'telemetry_events_p' || to_char(d, 'YYYYMMDD');
  lo    timestamptz := d::timestamp AT TIME ZONE 'UTC';
  hi    timestamptz := (d + 1)::timestamp AT TIME ZONE 'UTC';
  moved bigint      := 0;
BEGIN
  PERFORM set_config('yt.telemetry_created', 'false', true);
  PERFORM set_config('yt.telemetry_moved', '0', true);
  IF to_regclass(part) IS NOT NULL THEN
    RETURN;
  END IF;
  LOCK TABLE telemetry_events_default IN ACCESS EXCLUSIVE MODE;
  EXECUTE format('CREATE TABLE %I (LIKE telemetry_events INCLUDING DEFAULTS INCLUDING CONSTRAINTS)', part);
  EXECUTE format('INSERT INTO %I SELECT * FROM telemetry_events_default WHERE event_time >= $1 AND event_time < $2', part)
    USING lo, hi;
  GET DIAGNOSTICS moved = ROW_COUNT;
  DELETE FROM telemetry_events_default WHERE event_time >= lo AND event_time < hi;
  EXECUTE format('ALTER TABLE telemetry_events ATTACH PARTITION %I FOR VALUES FROM (%L) TO (%L)', part, lo, hi);
  PERFORM set_config('yt.telemetry_created', 'true', true);
  PERFORM set_config('yt.telemetry_moved', moved::text, true);
END
$do$`
	sqlCreateResult = "SELECT current_setting('yt.telemetry_created') = 'true', current_setting('yt.telemetry_moved')::bigint"

	// sqlDropDay: drop the day's partition if it exists and really is a partition of telemetry_events.
	sqlDropDay = `DO $do$
DECLARE
  part text := 'telemetry_events_p' || to_char(current_setting('yt.telemetry_day')::date, 'YYYYMMDD');
BEGIN
  PERFORM set_config('yt.telemetry_dropped', 'false', true);
  IF NOT EXISTS (SELECT 1 FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
                 WHERE i.inhparent = 'telemetry_events'::regclass AND c.relname = part) THEN
    RETURN;
  END IF;
  EXECUTE format('DROP TABLE %I', part);
  PERFORM set_config('yt.telemetry_dropped', 'true', true);
END
$do$`
	sqlDropResult = "SELECT current_setting('yt.telemetry_dropped') = 'true'"
)

// Partitions keeps the daily partitions of telemetry_events (migration 0001: PARTITION BY RANGE (event_time) with a
// DEFAULT partition). Days are UTC days (all stored times are UTC, docs/conventions.md §2).
//
// Ensure creates the partition of each day from today to today+Ahead, and of every day within the retention that
// still has rows in the default partition (an event that arrived before its partition existed, or a client clock
// that was off). Creating a partition moves that day's rows out of the default partition in the same transaction:
// PostgreSQL refuses a new partition while the default one holds rows of its range. It then drops the partitions
// of days before today−retain and deletes default-partition rows older than that. Every change runs under one
// advisory lock and re-checks the catalogue inside it, so two workers running Ensure at once do the work once.
//
// The retention is read from config_params telemetry.retain_days on every run (CI-D-013 (2)), before any
// connection is taken for the DDL. If it cannot be read, Ensure changes nothing and fails (retried next hour): it
// never drops partitions with a guessed number.
type Partitions struct {
	Pool   *pgxpool.Pool
	Clock  clock.Clock
	Log    *slog.Logger
	Params ParamReader // telemetry.retain_days
	Ahead  int         // 0 = DefaultAheadDays
}

// EnsureResult is what one Ensure changed.
type EnsureResult struct {
	Created []string // partitions created
	Moved   int64    // rows moved out of the default partition
	Dropped []string // partitions dropped (retention)
	Purged  int64    // rows deleted from the default partition (retention)
}

// PartitionName is the partition of UTC day d.
func PartitionName(d time.Time) string { return partitionPrefix + d.UTC().Format(dayLayout) }

func utcDay(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// Ensure brings the partitions in line with the clock (see Partitions).
func (p *Partitions) Ensure(ctx context.Context) (EnsureResult, error) {
	var res EnsureResult
	ahead := p.Ahead
	if ahead <= 0 {
		ahead = DefaultAheadDays
	}
	retain, err := retainDays(ctx, p.Params)
	if err != nil {
		return res, fmt.Errorf("telemetry retention: %w", err)
	}
	now := p.Clock.Now()
	today := utcDay(now)
	cut := retentionCut(now, retain)
	last := today.AddDate(0, 0, ahead)

	q := telemetrydb.New(p.Pool)
	names, err := q.ListDayPartitions(ctx)
	if err != nil {
		return res, err
	}
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	want := map[time.Time]bool{}
	for d := today; !d.After(last); d = d.AddDate(0, 0, 1) {
		want[d] = true
	}
	stray, err := q.DefaultPartitionDays(ctx)
	if err != nil {
		return res, err
	}
	for _, sd := range stray {
		if !sd.Valid {
			continue
		}
		d := utcDay(sd.Time)
		if !d.Before(cut) && !d.After(last) { // far-future rows wait in the default partition until their day is near
			want[d] = true
		}
	}
	for d := cut; !d.After(last); d = d.AddDate(0, 0, 1) { // in day order
		if !want[d] || have[PartitionName(d)] {
			continue
		}
		created, moved, err := p.createDay(ctx, d)
		if err != nil {
			return res, fmt.Errorf("create partition %s: %w", PartitionName(d), err)
		}
		if created {
			res.Created = append(res.Created, PartitionName(d))
			res.Moved += moved
		}
	}
	for _, n := range names {
		d, err := time.ParseInLocation(dayLayout, strings.TrimPrefix(n, partitionPrefix), time.UTC)
		if err != nil || !d.Before(cut) {
			continue
		}
		dropped, err := p.dropDay(ctx, d)
		if err != nil {
			return res, fmt.Errorf("drop partition %s: %w", n, err)
		}
		if dropped {
			res.Dropped = append(res.Dropped, n)
		}
	}
	purged, err := q.DeleteDefaultBefore(ctx, cut)
	if err != nil {
		return res, err
	}
	res.Purged = purged
	if len(res.Created)+len(res.Dropped) > 0 || res.Moved+res.Purged > 0 {
		p.Log.InfoContext(ctx, "telemetry partitions changed", "created", res.Created, "moved", res.Moved,
			"dropped", res.Dropped, "purged", res.Purged)
	}
	return res, nil
}

// createDay creates the partition of day d in one transaction (sqlCreateDay). A concurrent insert of that day waits
// on the default partition's lock and then lands in the new partition.
func (p *Partitions) createDay(ctx context.Context, d time.Time) (created bool, moved int64, err error) {
	err = pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		if err := lockDay(ctx, tx, d); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, sqlCreateDay); err != nil {
			return err
		}
		return tx.QueryRow(ctx, sqlCreateResult).Scan(&created, &moved)
	})
	if err != nil {
		return false, 0, err
	}
	return created, moved, nil
}

// dropDay drops the partition of day d (its rows are older than the retention).
func (p *Partitions) dropDay(ctx context.Context, d time.Time) (dropped bool, err error) {
	err = pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		if err := lockDay(ctx, tx, d); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, sqlDropDay); err != nil {
			return err
		}
		return tx.QueryRow(ctx, sqlDropResult).Scan(&dropped)
	})
	return dropped, err
}

// lockDay takes the advisory lock and sets the day for the DO block that follows on tx.
func lockDay(ctx context.Context, tx pgx.Tx, d time.Time) error {
	if _, err := tx.Exec(ctx, sqlLockTimeout); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, sqlAdvisoryLock, partitionLock); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, sqlSetDay, d.UTC().Format(time.DateOnly))
	return err
}
