# docs/contract-issues.md — gaps, proposals and change requests for the contract files

How to use this file
- **Owner** (the human) is the only one who edits contract files: `AGENTS.md`, `docs/conventions.md`, `docs/state-machines.md`, `docs/features.json` (except `passes`/`evidence`), `db/migrations/0001*`, `0002*`, `api/*.yaml`, `events/**`, `tools/contract_check.py`.
- An agent that finds a gap, a contradiction or needs a change **appends a new entry at the bottom** (next `CI-nnn`, status `open`) and keeps working on the part that is not blocked; it does not edit the contract itself and does not guess silently.
- Entry format: `CI-nnn | status | raised by | affects (files/FR/E) | problem | proposal`. Owner sets `status` to `decided` (with the decision) or `rejected`, then edits the contract and bumps nothing else.
- Statuses: `open` · `draft-in-contract` (the contract already contains a **draft** value; agents may build on it, owner confirms or changes it) · `decided` · `decided-in-contract` (fixed by the architect, no owner decision needed) · `rejected`.
- Items below were found while drafting the Phase 0 contract from PRD v1.2 (decisions of 2026-12-17, two rounds, are recorded per item). Decisions of 2026-12-18: CI-024 and CI-025 confirmed as drafted; no item is `draft-in-contract` any more.

## Entries

### CI-001 | decided | architect | FR-RV-1..5, `review_votes`, `docs/state-machines.md` §3
**Problem.** The PRD says reviewers "vote, 2 of 3 agree" but never says what they vote on.
**Draft in contract.** `decision ∈ supported | refuted | insufficient`; two identical non-`insufficient` votes → `provisional` with that `claims.verdict`; otherwise → `no_verdict`. Reason 10–500 chars, signed and public.
**Owner decision needed:** confirm, or define another vote scale (e.g. accept/reject the existing credibility result).
**Decision (owner, 2026-12-17):** confirmed as drafted.

### CI-002 | decided | architect | FR-RV-3, `config_params review.min_evidence`
**Problem.** "Verdict condition: authoritative first-hand source plus ≥ 2 independent evidences, or consistent reviewer opinion" has no machine-checkable entry condition for opening a panel, and "authoritative first-hand source" is not an attribute in the data model.
**Draft.** A panel opens when a claim has ≥ 2 active evidences (`review.min_evidence`) and no open panel; "authoritative first-hand source" is a reviewer judgement, not a column.
**Decision (owner, 2026-12-17):** confirmed as drafted (minimum 2 evidences).

### CI-003 | decided | architect | FR-AR-5, `P-COMPENSATE`, `arbitrations.shortfall`
**Problem.** The PRD says the poster pays 20 % extra but not from which account, or what happens when the poster's available balance is too small (reward is frozen; the fee is gone).
**Draft.** Paid from `poster.available`; if short, take what is available (never negative), store the difference in `arbitrations.shortfall`, split proportionally is **not** attempted — the taker's 10 % is paid first, then arbitrators, then platform.
**Owner decision needed:** alternatively require the poster to freeze the extra 20 % at arbitration request time.
**Decision (owner, 2026-12-17, first round):** the 20 % is frozen when arbitration is requested.
**Decision (owner, 2026-12-17, second round, see CI-022):** the 20 % is frozen **when the bounty is published** (inside `P-PUBLISH`) and unfrozen when the bounty ends; there is no balance check at arbitration request any more, so `POSTER_BALANCE_INSUFFICIENT` and `P-HOLD` are retired and E62 is merged into E1. `arbitrations.shortfall` stays removed; `arbitrations.compensation_hold` is a snapshot of `bounties.compensation_hold`.

### CI-004 | decided | architect | PRD 12.2 `bounty_status_changed.reason`
**Problem.** The PRD lists 6 reasons; the state machine produces 19 distinct reasons (`docs/state-machines.md` §1).
**Root cause.** The PRD telemetry table was written from the user-visible actions (publish, take, accept, reject, arbitrate, cancel). The state machine was drawn later and added the system paths (timeouts, AI pre-check outcomes, reopen, forced end). Nobody wrote the longer list back into the PRD, and no check compared the two.
**Fix.** (1) PRD 12.2 now lists all 19 reasons and points to `docs/state-machines.md` §1. (2) `tools/contract_check.py` compares three places: the `reason=` codes in the §1 table, the list printed under the table, and the telemetry schema enum; any difference fails `make contract-check`. (3) The general rule is conventions §14 (one fact, one authoritative file) and the mirror list is `docs/doc-sync-map.md`.
**Decision (owner, 2026-12-17):** fix the PRD and the check as above.

### CI-005 | decided | architect | PRD 8, `api/openapi.yaml`
**Problem.** Endpoints needed by the pages but missing from the PRD §8 list.
**Draft.** Added and marked `x-added-by-contract: true`: `POST /auth/refresh`, `POST /auth/logout`, `GET /me`, `GET /users/{id}`, `GET /claims/{id}/evidences`, `GET /claims/{id}/comments`, `DELETE /claims/{id}/votes/like`, `POST /uploads/presign`, `GET /favourites`, `GET /topup/{id}`, `POST /topup/{id}/callback`, `GET /settings`; admin: `POST /auth/login`, `POST /auth/verify-2fa`, `GET /me`, `GET /tickets/{id}`, `GET /approvals`, `GET /config/params/{key}/versions`, `GET /ai/traces/{id}`.
**Owner:** confirm, then add them to PRD §8.
**Decision (owner, 2026-12-17):** all added endpoints are confirmed. They stay marked `x-added-by-contract` and PRD §8 is updated to list them, plus the new `POST /claims/{claim_id}/review-arbitration` (FR-RV-8).

### CI-006 | decided | architect | FR-AR-4, PRD E7, `docs/state-machines.md` A3
**Problem.** "没提交陈述的一方视为败诉" — the case still goes to mediation (E7), so what does "deemed lost" change?
**Draft.** The flag is stored and shown to mediators/arbitrators; no automatic closing; compensation follows E9 only (poster lost **at verdict**, nobody accepted mediation).
**Owner decision needed:** if "deemed lost" must have a money effect, say which (e.g. a poster who never stated pays compensation even if the verdict is split).
**Decision (owner, 2026-12-17):** “视为败诉” is executed automatically and the case closes at once (no mediation): the poster defaulting → outcome `taker` with compensation per the compensation rule; the taker defaulting → outcome `poster`. See A3d; the both-defaulted case is CI-018.

### CI-007 | decided | architect | `arbitration.deciding_hours`
**Problem.** No deadline for arbitrators' voting. Draft: 48 h like every other step; on expiry the scan reassigns non-voting arbitrators (admin alert), it never auto-decides.
**Decision (owner, 2026-12-17):** default confirmed (48 h; the scan reassigns, never decides).

### CI-008 | decided | architect | mediation settlement rounding
**Problem.** Mediation split `reward × ratio %` can have a fraction. Draft: taker gets `floor(F×ratio/100)`, poster gets the rest (`P-MEDIATE`), no platform share. (Fixtures in `docs/conventions.md` §3.)
**Decision (owner, 2026-12-17):** default confirmed.

### CI-009 | decided | architect | `approval.expire_hours` = 72
**Problem.** No expiry for pending two-person approvals.
**Decision (owner, 2026-12-17):** default confirmed (72 h).

### CI-010 | decided | architect | `tip.min_points`=1, `tip.max_points`=1000
**Problem.** No limits for tipping in PRD ch.13.
**Decision (owner, 2026-12-17):** default confirmed (1–1000).

### CI-011 | decided | architect | PRD 12.3 path
**Problem.** PRD 12.3 says `POST /api/events`, the table says `/api/v1/events`. **Decided in contract:** `/api/v1/events`. Fix PRD 12.3.

### CI-012 | decided | architect | architecture 8.4
**Problem.** The architecture topic list has no topic for telemetry. `events/topics.yaml` has `telemetry.events` (key `event_id`, consumer `telemetry-writer`).
**Root cause.** The architecture document was written before the telemetry chapter (PRD ch.12) existed. When telemetry was added, only the PRD and the contract files were extended; the architecture table 8.4 was not revisited, and nothing compared the document with `topics.yaml`.
**Fix.** (1) Architecture 8.4 now lists `telemetry.events`, the consumer `telemetry-writer`, and the two telemetry bridge groups. (2) `events/README.md` has a table of all 7 topics and `make contract-check` fails if a topic in `topics.yaml` is missing there. (3) Same general rule as CI-004 (conventions §14, `docs/doc-sync-map.md`).
**Decision (owner, 2026-12-17):** fix the document and the check as above.

### CI-013 | decided | architect | `AGENTS.md` §4 library list (◇ marks)
**Problem.** Library choices marked ◇ (kafka-go, aiokafka, react-router, TanStack Query, openapi-typescript/openapi-fetch, Ant Design 5, Prism) are proposals, not decisions from the architecture doc. ULID type `char(26)` and error body extras `details` are also owner choices (conventions §12).
**Owner:** confirm or replace before agents start.
**Decision (owner, 2026-12-17):** the ◇ library list, ULID `char(26)` and the error-body extras (`request_id`, `details`) are confirmed.

### CI-014 | decided | architect | PRD chapter 13 guest wording
**Problem.** Some places in the PRD and the prototype still said guests may only see the home page and the bounty hall.
**Decision (owner, 2026-12-17):** guests can **read** the hot list and home, the bounty hall, claim detail (with evidence and comment lists) and keyword search. **Every write operation needs login**: vote, comment, add evidence, tip, favourite, report, publish/take/submit a bounty, wallet and settings, reviews and arbitration. Guests who press a write control get the login prompt (E14, telemetry `login_prompted`). `anon_id` is never merged with an account.
**Contract status.** Already true in the contract (`getClaim`, `listEvidences`, `listComments`, `searchClaims`, `getHotClaims`, `listBounties` are guest-callable; `contract_check.py` fixes the list). Bounty **detail** (`getBounty`) stays login-only because the owner did not list it; tell the architect if it should be open. PRD chapter 13, FR-AC-8 and the side-panel prototype wording were searched for 访客 and aligned.

### CI-015 | decided | architect | values the PRD does not give
Defaults chosen so agents are not blocked, all in `0002_seed_config` with `[PROPOSED]` in the description or in OpenAPI schemas: statement length 10–2000, review reason ≥ 10, rate limits (`ratelimit.*`), AI step/time limits (`ai.verify.*`), `ai.daily_budget_points` = 2000, admin trusted-device days = 30, login lock 5 failures / 15 min (PRD E40), bind limit 20 per hour (E28).
**Decision (owner, 2026-12-17):** defaults confirmed.

### CI-016 | decided | architect | `ai.model.verify` is null on purpose
UTrust AI verification model is decided by an evaluation (~50 samples; candidates by cost: claude-haiku-5-5, qwen-plus, claude-sonnet-5-5). Until `ai.model.verify` is set, bounties with `mode=ai` must be rejected at publish with `AI_UNAVAILABLE` (E15 wording). Owner sets the value after the evaluation (milestone M3).
**Decision (owner, 2026-12-17):** leave the verification model empty for now; **all AI-agent parts are done last, in one batch** (the verification agent, its evaluation set and scripts, bounty `mode=ai`, FR-BT-11, FR-AD-8; features marked `"batch": "ai-agent"` in `docs/features.json`). Until then `mode=ai` bounties are rejected at publish with `AI_UNAVAILABLE`; the evidence pre-check (a single model call) is not part of the batch.
### CI-017 | decided | architect | FR-RV-8, `arbitration.dissent_window_hours`
**Problem.** The time limit for the lone reviewer to apply for the review arbitration was not given.
**Decision (owner, 2026-12-17):** 24 h after the panel closes, once per panel, shorter than the 48 h observation (seed row `arbitration.dissent_window_hours`).

### CI-018 | decided | architect | A3d
**Problem.** If **both** parties miss the statement deadline, “the defaulting side loses” has no single loser.
**Decision (owner, 2026-12-17):** outcome `poster` (the applicant, i.e. the taker, loses; rejection stands; refund; no compensation). For a review arbitration the dissenter missing the deadline = outcome `dismissed`.

### CI-019 | decided | architect | A3d, `P-COMPENSATE`
**Problem.** When the poster defaults and the case closes at the statement stage, the compensation rule still gives each of the 3 arbitrators 3 %, although they never voted.
**Decision (owner, 2026-12-17):** pay as the rule says (the arbitrators receive their shares even though they did not vote).

### CI-020 | decided | architect | FR-RV-8
**Problem.** Only the case 2 `supported` : 1 `refuted` gave the dissenter a path to arbitration; in the mirror case (2 `refuted` : 1 `supported`) the lone `supported` reviewer had nothing.
**Decision (owner, 2026-12-17):** add the mirror entry, same rules (24 h window, once per panel, no mediation, no compensation, no points). Implementation: `review_panels.dissent_decision` stores the lone reviewer's vote; `upheld` sets `claims.verdict` to that vote (`refuted` in the original case, `supported` in the mirror case) and restarts the 48 h observation; `dismissed` keeps the verdict and restarts the observation. A third vote of `insufficient` never creates a dissenter (there is no contest). Event `review.panel_closed` carries `dissent_decision`; `review.arbitration_closed` carries the resulting `verdict`.

### CI-021 | decided | architect | C5, FR-RV-8
**Problem.** New evidence added while a review arbitration is open would normally send the claim back to `in_review` (C5), which would leave the arbitration with nothing to decide.
**Decision (owner, 2026-12-17):** C5 is suppressed while an arbitration is open; the evidence is stored and shown. After the arbitration closes the observation restarts for 48 h (C8/C9) and later evidence follows C5 as usual.

### CI-022 | decided | architect | B1, B13, `P-PUBLISH`, `P-RELEASE`
**Problem.** Because the taker could not request arbitration unless the poster's *available* points covered 20 % of the reward, a poster could reject a result while keeping a low balance and so block arbitration: after 48 h the rejection was auto-accepted and the reward refunded (B12).
**Decision (owner, 2026-12-17):** freeze the extra 20 % **when the bounty is published** (option b, but only for `mode=human`), and unfreeze it when the bounty ends. Implementation: B1 needs `available ≥ reward + 1 + floor(reward×20/100)`; `bounties.compensation_hold` / `hold_state` (`held` → `released` | `consumed`); every transition into a terminal state posts `P-RELEASE` (or `P-COMPENSATE` in B14); DB constraint `ck_bounties_hold_terminal` makes a terminal row with a still-held hold impossible; `Σ user.frozen = Σ non-terminal (reward + hold)` is a reconcile invariant. B13 no longer checks any balance. `POSTER_BALANCE_INSUFFICIENT` is removed, E62 is merged into E1 (the number stays reserved).
**Side effects the owner should know.** (1) Publishing now costs 20 % more up front (reward 100 needs 121 available). (2) Posters who cancel or whose bounty expires get the 20 % back at once; the 1-point fee is never returned. (3) UTrust AI bounties have no hold (CI-024).

### CI-023 | decided-in-contract | architect | `arbitration_statements`
**Problem.** The data model had no place to store arbitration statements although the API returns them (found while adding the review arbitration).
**Fix.** New table `arbitration_statements` (one per user per arbitration, 10–2000 chars). Table count is now 44.

### CI-024 | decided | architect | B1, B13, `bounties.mode`
**Problem.** The owner's rule freezes 20 % for arbitration, but a bounty whose executor is UTrust AI (`mode=ai`) never has a human taker, so nobody can request arbitration.
**Draft.** `mode=ai` bounties freeze no hold (`compensation_hold = 0`, `hold_state = 'none'`, enforced by `ck_bounties_hold_mode`); B13 requires `mode=human`.
**Decision (owner, 2026-12-18):** confirmed as drafted.

### CI-025 | decided | architect | AGENTS.md §10, conventions §13, `docs/phase0-agent-brief.md`
**Problem.** The owner asked how agents use the middleware and the computer safely. Giving an agent the Docker socket is the same as giving it root on the Docker machine, so agents get **no Docker access**; they need another way to run integration tests.
**Draft.** (1) One shared set of middleware, started by the owner on the host (`make infra-up`). (2) Per-agent namespaces `YT_NS` (database + role, Redis prefix + ACL user, Kafka/ES/MinIO prefixes), created by the owner (`make ns-create NS=a1`). (3) Integration tests read `YT_TEST_*` variables and fall back to Testcontainers when they are unset (CI). (4) Agents run inside the dev container in `.devcontainer/` with a network allow-list, the Claude Code permission rules and hook in `.claude/`, and a repository-scoped GitHub token. **Owner:** confirm; the Phase 0 agent builds (2) and (3).
**Decision (owner, 2026-12-18):** confirmed as drafted.

### CI-026 | decided-in-contract | architect | AGENTS.md §9
**Rule.** Everything an agent writes for the owner to read (PR description, final report, review report, questions, new `contract-issues.md` entries) is **bilingual: Chinese first, English second**, same structure and same facts. Code, identifiers, commands and error codes stay as they are. Decided by the owner on 2026-12-17.

(append new entries below this line)
