# docs/doc-sync-map.md — one fact, one authoritative file (CI-004, CI-012)

**Why this file exists.** The same fact was written by hand in three places (PRD, architecture document, contract). When the contract moved on, the older prose was not updated, so the PRD listed 6 `bounty_status_changed.reason` values while the state machine had 19, and the architecture document had no `telemetry.events` topic. Rule: every fact has **one authoritative file**; every other place either points to it or is listed below and compared by `make contract-check`.

When you change a fact in the left column, change every place in the right columns **in the same pull request** (agents: the Chinese documents belong to the owner; list the place in the PR description and in `docs/contract-issues.md`).

| Fact | Authoritative file | Other places that repeat it | Checked by |
|---|---|---|---|
| Bounty status codes and transitions | `docs/state-machines.md` §1 | `db/migrations/0001_init.up.sql` (CHECK), `api/openapi.yaml` (enum), PRD ch.5 | `contract_check.py` (SQL = OpenAPI = state machine) |
| `bounty_status_changed.reason` values (19) | `docs/state-machines.md` §1 table | list under the table, `events/schemas/telemetry.v1.json`, PRD 12.2 | `contract_check.py` (table = list = telemetry enum); PRD by hand |
| Kafka topics, keys, consumer groups | `events/topics.yaml` | `events/README.md` (table of 7 topics), architecture document 8.4 | `contract_check.py` (topic names in README); architecture by hand |
| Domain event payloads | `events/schemas/domain-events.v1.json` | `events/examples/`, `docs/state-machines.md` events column | `contract_check.py` (examples validate) |
| Telemetry events (27) | `events/schemas/telemetry.v1.json` | PRD ch.12, `events/README.md` | `contract_check.py` |
| Error codes (38) | `api/openapi.yaml` `ErrorCode` | PRD 11.2, `docs/conventions.md` §5, `README.md` count | `contract_check.py` (E62 retired and absent) |
| Guest-callable operations | OpenAPI `security` including `{}` | `docs/conventions.md` §9 (guest sentence), PRD FR-AC-8 and ch.13, prototype | `contract_check.py` (fixed allow-list) |
| Compensation hold (20 % frozen at publish) | `docs/conventions.md` §3 and `docs/state-machines.md` rule 6 | `0001_init.up.sql` (`ck_bounties_hold_*`), PRD 5.1 / 5.2 / 6, OpenAPI `createBounty` | `db/tests/schema_invariants.sql`; `contract_check.py` (no `P-HOLD`, no `POSTER_BALANCE_INSUFFICIENT`) |
| Config parameters (85) | `db/migrations/0002_seed_config.up.sql` | PRD 13 table, `docs/conventions.md` §8 | `contract_check.py` (count) |
| Functional requirements | `docs/features.json` | PRD ch.3 | `contract_check.py` (ids, milestones) |
| Owner-only paths | `.github/CODEOWNERS` | `.claude/hooks/guard.py` `PROTECTED`, `.claude/settings.json` deny list, `README.md` table | `.claude/hooks/test_guard.py` (the protected files are really blocked) |

## What to do when you add a new fact

1. Pick the authoritative file. If the fact is a list or a code, make a machine check for it in `tools/contract_check.py` (the owner reviews that change).
2. Add a row here.
3. Never copy the list into prose "for convenience": link to the file.
