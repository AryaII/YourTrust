# yourtrust-phase0 — contract pack for 有据 YourTrust

This folder is the **Phase 0 contract package**: everything the coding agents need to read before they write code. It contains no application code. Drop it into the root of the new Git repository (keep the paths), then give `docs/phase0-agent-brief.md` to the first agent.

Source documents (Chinese, in your Claude project): PRD v1.4 (frozen; v1.2 plus the owner decisions of 2026-12-17, two rounds), architecture doc, agent plan, milestone plan. This pack is their English, machine-checkable form for agents. Where they disagree, the order in `AGENTS.md` §0 decides.

| Path | What | Who may edit |
|---|---|---|
| `AGENTS.md` | Rules for every agent: source-of-truth order, start-of-session routine, 11 collaboration rules, directory ownership, fixed technology choices, commands, definition of done, journal triggers, hard rules | owner |
| `docs/conventions.md` | IDs, time, money and compensation formula, error body and codes, paging, idempotency, auth, logging, naming, URL normalisation, config, testing, dev namespaces (§13), one fact one file (§14) | owner |
| `docs/state-machines.md` | Every state machine with English codes, transitions, guards, ledger postings, events; reputation rules | owner |
| `docs/features.json` | 61 functional requirements + 10 non-functional items with priority, milestone, owner agent, test-name pattern, `passes` flag | owner; agents flip `passes` + `evidence` only |
| `docs/contract-issues.md` | Gaps found in the PRD and the draft values chosen; agents append change requests here | owner decides; agents append |
| `docs/phase0-agent-brief.md` | Task brief for the skeleton agent (M0) | owner |
| `docs/journal/` | Journal template; agents add `entries/*.md` | agents |
| `db/migrations/` | `0001_init` (44 tables, triggers, constraints) and `0002_seed_config` (85 parameters, platform ledger accounts, shop items), each with `.down.sql` | owner (new migrations are added by agents via an issue) |
| `db/schema-overview.md`, `db/tests/schema_invariants.sql` | Map of the schema; database-level assertions | owner |
| `api/openapi.yaml` | 100 operations, 133 schemas, 38 error codes; guest endpoints marked | owner |
| `api/ai-service.openapi.yaml` | Internal HTTP surface of the Python service | owner |
| `events/` | 7 Kafka topics, envelope, 35 domain events, 27 telemetry events, examples | owner |
| `tools/contract_check.py` | Consistency checker (`make contract-check`) | owner |
| `docs/doc-sync-map.md` | Which file is authoritative for each fact and where it is repeated (CI-004, CI-012) | owner |
| `.github/pull_request_template.md` | Bilingual seven-point report + Definition of Done; fills the PR description on GitHub | owner |
| `.github/CODEOWNERS` | Paths only the owner may change (replace `OWNER_GITHUB_USERNAME`) | owner |
| `.devcontainer/` | Agent sandbox: container, outbound firewall, root-owned policy. **Untested here (no Docker)** | owner |
| `.claude/settings.json`, `.claude/hooks/guard.py`, `.claude/hooks/test_guard.py` | Permission rules and the PreToolUse guard; `python3 .claude/hooks/test_guard.py` runs 93 checks | owner |
| `.gitignore` | Keeps secrets, build output and local data out of git | owner |

## What has been verified

- `.claude/hooks/guard.py` passes 93 allow/block cases (`python3 .claude/hooks/test_guard.py`).
- `0001`/`0002` run on PostgreSQL 16, roll back cleanly and run again; `db/tests/schema_invariants.sql` passes (balanced ledger, append-only tables, one vote per user, taker ≠ poster, one arbitration per bounty, one pending approval per target, and more).
- Every event example validates against its JSON Schema; negative cases (extra fields, wrong enum, server event sent by a client) are rejected; `topics.yaml` and the schemas agree.
- OpenAPI: all references resolve, every schema is valid JSON Schema 2020-12, operation ids are unique, every PRD chapter-8 operation exists, guest-callable operations equal the FR-AC-8 list, enums agree between SQL, OpenAPI and telemetry.

## What has not been verified

- OpenAPI has not been run through a real linter (none available offline); CI should run `redocly lint`.
- `.devcontainer/` (Dockerfile, firewall script, devcontainer.json) was written without Docker and has never been built or started; `.claude/settings.json` rule syntax and the managed-settings keys were written from the documentation, not run. The guard script itself is tested (`.claude/hooks/test_guard.py`).
- No application code exists, so nothing here proves the design performs; that is milestone M8.
- Values marked `[PROPOSED]` or `draft-in-contract` in `docs/contract-issues.md` are the drafter's choices where the PRD is silent.
