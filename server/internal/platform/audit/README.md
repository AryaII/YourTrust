# platform/audit — the audit trail writer (agent A)

`audit.Write(ctx, tx, audit.Entry{…})` writes one `audit_logs` row on the caller's transaction (CI-A-035 (4),
`docs/conventions.md` §7): the row exists exactly when the change commits. Every admin write calls it, and so do a
successful admin sign-in, a trusted-device enrolment and a role grant or revoke. A failed sign-in is logged, not audited.

```go
err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
    // … the change …
    return audit.Write(ctx, tx, audit.Entry{
        ActorID: p.UserID, Action: "adminResolveTicket", // the operationId
        TargetType: "ticket", TargetID: ticketID,           // a ULID (target_id is char(26))
        Detail: map[string]any{"before": "claimed", "after": "resolved"},
        IP: c.ClientIP(),
    })
})
```

- `Action` is required: the operationId, or a fixed lower_snake_case name for an act outside the API (`admin_create`).
- `TargetID` and `ActorID` must be ULIDs or empty (NULL); a key that is not a ULID (a config key) goes into `Detail`.
- `Detail` holds before and after values, never a password, token, code, secret, snippet, evidence body or certification
  material: the table is append-only (`trg_audit_logs_append_only`), so nothing written can be removed.
- An invalid entry is an error before anything is sent, and the caller's transaction rolls back: an admin write without
  its audit line never commits.
- Reading the trail (`adminAuditLogs`, FR-AD-9) is B's and postponed.
