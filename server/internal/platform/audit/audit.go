// Package audit writes the audit trail of the admin API (audit_logs, FR-AD-9, CI-A-035 (4)). Owner: agent A
// (platform), so every module that has an admin write records it the same way.
//
// One row per audited act, written with Write on the transaction of the change itself: the row exists exactly when
// the change committed. Audited: every admin write, a successful admin sign-in, a trusted-device enrolment, a role
// grant or revoke (docs/conventions.md §7). A failed sign-in is not audited (it is counted and logged). Reading the
// trail, adminAuditLogs, is B's (FR-AD-9, postponed).
//
// detail holds the values before and after and whatever the reader needs to understand the act. Never a password, a
// token, a TOTP code or secret, a page snippet, an evidence body or certification material (docs/conventions.md §8):
// the table is append-only, so a secret written here cannot be removed.
package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// Entry is one audit_logs row.
type Entry struct {
	// ActorID is the admin who acted; "" for the system (api admin-create run on the host) → NULL.
	ActorID string
	// Action is the operationId of the admin operation (adminAdjust, adminVerify2fa, …), or for an act outside the
	// API a fixed lower_snake_case name (admin_create). Required.
	Action string
	// TargetType names the kind of object acted on (user, admin_device, approval, config_param, …); "" → NULL.
	TargetType string
	// TargetID is the ULID of the object (audit_logs.target_id is char(26)); "" → NULL. A target without a ULID
	// (a config key) goes into Detail instead.
	TargetID string
	// Detail is marshalled to the jsonb column; nil → {}. It must be a JSON object.
	Detail map[string]any
	// IP is the client address behind the gateway (gin's ClientIP); "" or unparsable → NULL.
	IP string
	// At is created_at; zero → the database's now().
	At time.Time
}

// ErrInvalid reports an entry that cannot be written (no action, a target id that is not a ULID, an actor id that
// is not a ULID). It is a programming error: the caller's transaction must roll back.
var ErrInvalid = errors.New("audit: invalid entry")

// Write inserts e on tx. It returns an error (and the caller rolls back) rather than losing the row: an admin write
// without its audit line must not commit.
func Write(ctx context.Context, tx pgx.Tx, e Entry) error {
	if e.Action == "" {
		return fmt.Errorf("%w: action is required", ErrInvalid)
	}
	if e.TargetID != "" && !ids.ValidULID(e.TargetID) {
		return fmt.Errorf("%w: target_id must be a ULID", ErrInvalid)
	}
	if e.ActorID != "" && !ids.ValidULID(e.ActorID) {
		return fmt.Errorf("%w: actor_id must be a ULID", ErrInvalid)
	}
	detail := e.Detail
	if detail == nil {
		detail = map[string]any{}
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		return fmt.Errorf("audit: detail: %w", err)
	}
	var ip *string
	if a, err := netip.ParseAddr(e.IP); err == nil {
		s := a.Unmap().String()
		ip = &s
	}
	var at *time.Time
	if !e.At.IsZero() {
		t := e.At.UTC()
		at = &t
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_logs (id, actor_id, action, target_type, target_id, detail, ip, created_at)
VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7::inet, COALESCE($8::timestamptz, now()))`,
		ids.NewULID(), nullable(e.ActorID), e.Action, nullable(e.TargetType), nullable(e.TargetID), raw, ip, at)
	if err != nil {
		return fmt.Errorf("audit: insert %s: %w", e.Action, err)
	}
	return nil
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
