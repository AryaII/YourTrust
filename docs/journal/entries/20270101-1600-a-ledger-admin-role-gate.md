# Admin role gate: one table equal to x-roles, token and role check in one middleware; admin proposal CI-A-035..038
- agent: a-ledger
- feature: brief 2027-01-01 (2) items 1 and 2 (FR-AD-6, FR-AD-7 proposal; NFR-SEC role layer; no feature flip)
- type: trade-off
- context: FR-AD-6/7 are restored, but there are no admin accounts, roles, sign-in or audit writer; the brief asks for a proposal first and allows the role check now.
- problem / decision: `AdminOp(op)` runs the admin-token step and the role check in one handler (not two stackable middlewares), so a route cannot get a role check without the token check, or in the wrong order. Roles come from a `RoleSource` on every request (conventions §7), and `cmd/api` uses `NoAdminRoles` (deny all) until the roles table exists, not a nil source.
- how found: `TestNfrSec_AdminRoleTableMatchesContract` failed on my first table: I had given finance `adminListUsers` from PRD 4.1 (财务只读), while the contract's x-roles leave it out; the contract wins, and the mismatch is point (6) of CI-A-035.
- result: 33 admin operations pinned to x-roles in both directions; `TestNfrSec_AdminRoutesNeedARole` walks the real engine (0 admin routes mounted today, so it guards the future ones).
- proposal: admins are `users` rows plus `admin_roles`; TOTP second factor + device cookie; `ledger_adjustments` gives P-ADJUST a key for the direct (≤ 500) path and reconcile an independent record; `ledger_freezes` refuses only user-initiated spending (publish, tip, shop), never system transitions.
