//go:build integration

package audit_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/audit"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

type row struct {
	actor, targetType, targetID, ip *string
	action, detail                  string
	at                              time.Time
}

func read(t *testing.T, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, action, target string) (row, bool) {
	t.Helper()
	var r row
	err := q.QueryRow(context.Background(), `SELECT actor_id, action, target_type, target_id, detail::text, host(ip), created_at
FROM audit_logs WHERE action = $1 AND target_id = $2`, action, target).
		Scan(&r.actor, &r.action, &r.targetType, &r.targetID, &r.detail, &r.ip, &r.at)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, false
	}
	require.NoError(t, err)
	return r, true
}

// TestNfrSec_AuditWriteInTx: the audit row is written on the caller's transaction, so it exists exactly when the
// change commits (CI-A-035 (4)); every field lands in its column, and an empty actor, target type or an unparsable
// address is NULL.
func TestNfrSec_AuditWriteInTx(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	actor, target := ids.NewULID(), ids.NewULID()
	at := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)

	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		return audit.Write(ctx, tx, audit.Entry{ActorID: actor, Action: "adminTest", TargetType: "user", TargetID: target,
			Detail: map[string]any{"before": 1, "after": 2}, IP: "::ffff:10.1.2.3", At: at})
	}))
	r, ok := read(t, pool, "adminTest", target)
	require.True(t, ok)
	require.Equal(t, actor, *r.actor)
	require.Equal(t, "user", *r.targetType)
	require.JSONEq(t, `{"before":1,"after":2}`, r.detail)
	require.Equal(t, "10.1.2.3", *r.ip, "an IPv4-mapped address is stored as IPv4")
	require.True(t, at.Equal(r.at))

	target2 := ids.NewULID()
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		return audit.Write(ctx, tx, audit.Entry{Action: "admin_create", TargetID: target2, IP: "not an address"})
	}))
	r, ok = read(t, pool, "admin_create", target2)
	require.True(t, ok)
	require.Nil(t, r.actor)
	require.Nil(t, r.targetType)
	require.Nil(t, r.ip)
	require.JSONEq(t, `{}`, r.detail)
	require.WithinDuration(t, time.Now(), r.at, time.Minute, "zero At: the database's now()")

	// the change rolls back → no audit row
	target3 := ids.NewULID()
	boom := errors.New("the change failed")
	err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
		require.NoError(t, audit.Write(ctx, tx, audit.Entry{ActorID: actor, Action: "adminTest", TargetID: target3}))
		return boom
	})
	require.ErrorIs(t, err, boom)
	_, ok = read(t, pool, "adminTest", target3)
	require.False(t, ok, "a rolled-back change leaves no audit line")
}

// TestNfrSec_AuditRefusesInvalidEntry: an entry without an action or with an id that is not a ULID is refused before
// anything is sent, and the caller's transaction rolls back.
func TestNfrSec_AuditRefusesInvalidEntry(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	for name, e := range map[string]audit.Entry{
		"no action":    {TargetID: ids.NewULID()},
		"target id":    {Action: "adminTest", TargetID: "config.key"},
		"actor id":     {Action: "adminTest", ActorID: "nobody"},
		"detail value": {Action: "adminTest", Detail: map[string]any{"f": func() {}}},
	} {
		err := db.InTx(ctx, pool, func(tx pgx.Tx) error { return audit.Write(ctx, tx, e) })
		require.Error(t, err, name)
	}
	n := testenv.Statements(t, func(ctx context.Context) {
		_ = db.InTx(ctx, pool, func(tx pgx.Tx) error { return audit.Write(ctx, tx, audit.Entry{}) })
	})
	require.LessOrEqual(t, n, int64(2), "begin and rollback only: no INSERT for an invalid entry")
}

// TestNfrSec_AuditAppendOnly: audit_logs refuses UPDATE and DELETE (trg_audit_logs_append_only), so a written line
// cannot be changed afterwards.
func TestNfrSec_AuditAppendOnly(t *testing.T) {
	pool := testenv.PG(t)
	ctx := context.Background()
	target := ids.NewULID()
	require.NoError(t, db.InTx(ctx, pool, func(tx pgx.Tx) error {
		return audit.Write(ctx, tx, audit.Entry{Action: "adminTest", TargetID: target})
	}))
	_, err := pool.Exec(ctx, `UPDATE audit_logs SET action = 'x' WHERE target_id = $1`, target)
	require.Error(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM audit_logs WHERE target_id = $1`, target)
	require.Error(t, err)
}
