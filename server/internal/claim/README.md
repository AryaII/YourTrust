# internal/claim — claims, keyword search (agent B)

Contracts: PRD 3.2 / 13.2 (FR-CL-2, E30, E36), `docs/conventions.md` §5 (paging), §6 (idempotency), §7 (guests),
`api/openapi.yaml` tag `claims`, `events/schemas/domain-events.v1.json` (`claim.created`, `claim.source_bound`).
Tables owned here: `claims`, `claim_sources`. Queries: `queries/claim.sql` → `claimdb` (sqlc).

## Endpoints

| Operation | Route | Notes |
|---|---|---|
| `searchClaims` | `GET /api/v1/claims` | guests allowed. `q` trimmed, ≤ 100 characters; empty → newest. `domain`, `page`, `page_size` (≤ 50), depth `page × page_size` ≤ 10 000. Folded claims never appear |
| `createClaim` | `POST /api/v1/claims` | `gates.Active()` (banned → 403 `ACCOUNT_BANNED`), `Idempotency-Key`. Title trimmed, 5–120 characters, no control characters; `domain` from the 9 codes; `source_url` optional (normalised with `lookup.NormalizeURL`); `via` optional, default `web` (CI-B-001). 201 `ClaimDetail` |

## How it works

- **Search** (`search.go`): `Searcher` interface. `PGSearcher` (the M2 path) matches a title that **contains** the
  keyword (`ILIKE`, with `%`, `_` and `\` escaped) **or** is trigram-similar to it (`title % q`, index
  `idx_claims_title_trgm`). Order: containing titles first, then `similarity`, then `hot_score`, then newest. The
  threshold is `config_params lookup.similarity_threshold`, set with `set_config(..., true)` inside one read-only
  transaction, so it never leaks to another request on the same pooled connection. Why both tests: Chinese has no word
  boundaries, so a two-character keyword shares no trigram with a title that contains it.
- **E36**: `FallbackSearcher{Primary, Fallback}`. `Primary` is Elasticsearch from P1 (nil in M2); when it is absent or
  fails, `PGSearcher` answers and a warning is logged.
- **E30**: not refused on the server. The client searches the draft title before submitting; similar claims rank first.
- **Create** (`service.go`): validation runs inside the idempotency run (a replay returns the stored 201). In one
  transaction: `claims` row, `claim.created` outbox row, then (with `source_url`) `claim_sources` row
  (`ON CONFLICT DO NOTHING`, `bound_by` = creator) and `claim.source_bound` outbox row, then the creator's nickname
  through `UserDirectory` on the same transaction. `config_params` are read before the transaction (AGENTS.md §8).
- **Cross-module**: `api.go` declares `UserDirectory`; `cmd/api` passes `account.Directory{}`. This module never reads
  `users`.

## Tests

`make test-fr FR=FR-CL-2`: `TestFR_CL_2_*` (unit: parsing, paging, fallback, LIKE escaping; integration: create, create
with source, invalid input, idempotent replay and 12-way race, pool of 2 with 12 creates, E30, keyword search, newest
first, E36 fallback on PostgreSQL). Search tests use random markers and rare two-character keys because the
integration database is shared and keeps rows between runs.
