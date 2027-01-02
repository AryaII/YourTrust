# docs/state-machines.md — state machines, ledger postings, reputation rules

Contract file (owner-only). Source: PRD v1.4 (v1.3 plus the owner's second round of decisions on 2026-12-17) chapters 5, 6, 13 and architecture 9. English codes below are the
**only** values stored in the database, sent in the API and used in events (telemetry fields `from_status/to_status/reason/outcome` use the same codes).
Chinese labels are for matching against the spec. Rows marked **[GAP]** (none at the moment) would be decisions that are still open; the draft wording is
the architect's proposal and is also listed in `docs/contract-issues.md`. Items the owner has decided say so and quote the date.

## 0. Rules for every machine

1. Only transitions listed here are legal. Anything else → HTTP 409 `ILLEGAL_STATE_TRANSITION`, nothing written.
2. Each transition is **one DB transaction** that (a) updates the row with `WHERE id=? AND status=<from> AND version=<read version>` and `version = version + 1`, (b) inserts the event row (`*_events` / `ticket_logs`: who, when, from, to, reason), (c) posts ledger entries if the table says so, (d) inserts outbox rows for domain events. 0 rows updated → 409 (`VERSION_CONFLICT`, or `BOUNTY_ALREADY_TAKEN` for take).
3. Human actions and timeout scans call the **same transition function**. Scans select `WHERE status=… AND due_at <= now() FOR UPDATE SKIP LOCKED`; if a human action wins the race, the scan's update touches 0 rows and is dropped (spec E55).
4. Ledger postings use deterministic idempotency keys `{biz_type}:{biz_id}:{action}`; reposting is a no-op returning the first result.
5. Terminal states never transition again.
6. **Compensation hold.** A `human` bounty freezes `T = floor(reward × 20 / 100)` extra points at publish (B1). Every transition into a terminal state posts `P-RELEASE` (or `P-COMPENSATE` in B14) in the same transaction and sets `hold_state` to `released` / `consumed`; the database constraint `ck_bounties_hold_terminal` rejects a terminal row that still holds points (decided 2026-12-17, CI-022).

## 1. Bounty (悬赏) — table `bounties`, events `bounty_events`

| code | 中文 | terminal |
|---|---|---|
| `open` | 待接单 | |
| `in_progress` | 进行中 | |
| `ai_precheck` | AI 初审 | |
| `pending_acceptance` | 待验收 | |
| `rejected` | 验收不通过 | |
| `arbitrating` | 仲裁中 | |
| `completed` | 已完成 | ✔ |
| `refunded` | 已退款 | ✔ |
| `cancelled` | 已取消 | ✔ |

Executor `mode`: `human` (真人) or `ai` (UTrust AI). Amounts: `reward` (赏金/订单费, 10–10000), `fee` = 1, `compensation_hold` T (`mode=human`: `floor(reward×20/100)`, frozen at publish and returned or paid out when the bounty ends; `mode=ai`: 0, because an AI taker cannot request arbitration, CI-024). `hold_state`: `none` | `held` | `released` | `consumed`.

| id | from | trigger (actor) | guards | to | ledger (see §5) | sets / reason code |
|---|---|---|---|---|---|---|
| B1 | — | publish (poster) | `idempotency-key`; reward integer 10–10000; `mode=human`: available ≥ reward + 1 + T, `mode=ai`: available ≥ reward + 1, otherwise 409 `INSUFFICIENT_BALANCE` (E1, the body carries the caller's own `required` and `available`); deadline in [24 h, 30 d]; claim not folded; poster daily count < 20 (counted in PostgreSQL under a per-poster `pg_advisory_xact_lock`; business day = Asia/Shanghai; `Retry-After` = seconds to the next Beijing midnight; E47, CI-041); optional `min_reputation` 0–100 else tier by reward (<100→0, 100–999→20, ≥1000→40) | `open` | `P-PUBLISH` (reward and T frozen, fee charged) | `deadline`, `compensation_hold=T`, `hold_state='held'` (`'none'` for `mode=ai`), `reason=published` |
| B2 | `open` | take (taker) | `now < deadline`, else 409 `BOUNTY_DEADLINE_PASSED` (CI-A-001); taker ≠ poster (E59); `mode=ai` ⇔ taker.kind=`ai` (E60: a human taking an AI-only bounty gets 403 `AI_ONLY_BOUNTY`, the AI taking a human bounty gets 403 `FORBIDDEN`); taker not in `excluded_taker_ids`, else 403 `TAKER_EXCLUDED`; domain reputation ≥ threshold (E50, not checked when taker.kind=`ai`); the taker's unfinished bounties (`in_progress`, `ai_precheck`, `pending_acceptance`, `rejected`, `arbitrating`) < 3 (E51, counted under one `pg_advisory_xact_lock` per taker; not applied to a `kind=ai` taker, CI-A-028 (2)); conditional UPDATE → loser gets 409 `BOUNTY_ALREADY_TAKEN` (E49). Check order: status → deadline → E59 → E60 → excluded → E50 → E51 | `in_progress` | — | `taker_id`, `reason=taken` |
| B3 | `open` | deadline passed, no taker (system) | `deadline <= now()` | `refunded` | `P-REFUND` + `P-RELEASE` (fee kept) | `reason=no_taker` |
| B3b | `open` / `in_progress` (`mode=ai` only) | the AI verifier could not deliver: `ai.verify_completed` with `status=failed`, or `ai.task_failed` for the verify task after its retries (system) | `mode=ai`; the event's `task_id` is the bounty's `ai_verify_task_id`, else ignored (CI-A-028); a `status=ok` result with no evidence item, one that breaks the submission rules, or a `process` that does not fit the event schema counts as a failure (CI-A-030 (3)) | `refunded` | `P-REFUND` (fee kept; no hold on an AI bounty) | `reason=ai_failed` |
| B4 | `open` | cancel (poster) | only while `open`; still allowed after the deadline until the B3 scan has moved it (CI-045) | `cancelled` | `P-REFUND` + `P-RELEASE` (fee kept) | `reason=cancelled` |
| B5 | `in_progress` | submit evidence (taker) | now ≤ deadline (server time, E53); 1–10 evidence items each with `source_url` or `material_ref` (E52); `submission_count < 3` (counted per taker: B8 resets it) | `ai_precheck` | — | inserts `bounty_submissions` (`seq` = this taker's n-th submission), `submission_count+1`, enqueues `ai.precheck_requested`, `reason=submitted` |
| B6 | `in_progress` | deadline passed without submission (system) | `deadline <= now()` | `refunded` | `P-REFUND` + `P-RELEASE` | `reason=deadline_missed` |
| B7 | `ai_precheck` | precheck failed, attempt 1 or 2 (system, from `ai.precheck_completed`) | `pre_check_count < 2` before increment | `in_progress` | — | `pre_check_count+1`, `reason=precheck_failed` (taker sees reason and "n submissions left") |
| B8 | `ai_precheck` | precheck failed, attempt 3 (system) | third failure | `open` (reopened) | — | clear `taker_id`, append old taker to `excluded_taker_ids`, **deadline unchanged**, keep all 3 submissions, reset `submission_count` and `pre_check_count` to 0 (the next taker has 3 submissions of its own, CI-A-013 (2)), `reason=reopened` (E61) |
| B8b | `ai_precheck` (`mode=ai` only) | precheck failed, attempt 3 (system) | third failure; replaces B8, which would reopen a bounty nobody else may take | `refunded` | `P-REFUND` (fee kept) | `reason=ai_failed` |
| B9 | `ai_precheck` | precheck passed (system) | — | `pending_acceptance` | — | `due_at = now()+48 h`, `reason=precheck_passed` |
| B9b | `ai_precheck` | an AI error that counts was retried 3 times (system, E54), or no result within `bounty.precheck_timeout_minutes` (system scan, CI-A-013 (3); this is also what ends the wait during a model outage, when ai-service keeps retrying and sends nothing, CI-D-006 (1)) | retries exhausted (`ai.task_failed`), or `ai_precheck` entered more than the timeout ago | `pending_acceptance` | — | `ai_precheck_skipped=true` (UI: "AI 初审未完成"), `due_at = now()+48 h`, `reason=precheck_skipped` |
| B10 | `pending_acceptance` | accept (poster) **or** 48 h timeout (system) | poster is not taker; loser of race gets 409 (E55) | `completed` | `P-SETTLE` + `P-RELEASE` | `reason=accepted` / `auto_accepted`; sets `result_public_at` = now + `bounty.result_public_days` (30 d); until then a reader who is not a party sees nothing of the result, from then on the accepted submission in full (`stance`, `source_url`, `body`, `note`, materials) (FR-BT-9, CI-A-031 (1), which withdraws the "public at once" half of CI-C-012 (3)) |
| B11 | `pending_acceptance` | reject (poster) | `reject_reason` 10–500 chars | `rejected` | — | `due_at = now()+48 h`, `reason=rejected` |
| B12 | `rejected` | accept result (taker) **or** 48 h no reply (system) | — | `refunded` | `P-REFUND` + `P-RELEASE` | `reason=result_accepted` / `auto_result_accepted` |
| B13 | `rejected` | request arbitration (taker) | once per bounty (`arbitrations.bounty_id` unique); the bounty is `mode=human`; `now < due_at` of the rejection (at or after it: 409 `ILLEGAL_STATE_TRANSITION`, nothing written, `request_arbitration` leaves `allowed_actions`; decided 2026-12-27, CI-A-022 (3)); **no balance check any more**: the 20 % compensation hold was frozen at publish (B1), so the poster cannot block an arbitration by keeping a low balance (decided 2026-12-17, CI-022) | `arbitrating` | — (reward and hold both stay frozen) | creates `arbitrations` row (`kind=bounty`, `compensation_hold` = `bounties.compensation_hold`, state `accepted`) + ticket kind `arbitration_request`, `reason=arbitration_requested` |
| B14 | `arbitrating` | arbitration closed: outcome `taker` (poster lost by vote A7 or by default A3d; never after an accepted mediation) | from machine §2 | `completed` | `P-SETTLE` + `P-COMPENSATE` (consumes the whole hold, `hold_state=consumed`); the same transaction records the split in `arbitrations.compensation_taker` and `arbitration_members.compensation`, from which the reconciliation rebuilds the balances (CI-A-024) | `reason=arbitrated`; sets `result_public_at` as B10 does (CI-A-031 (2)) |
| B15 | `arbitrating` | arbitration closed: outcome `poster` (taker lost by vote or by default) | from §2 | `refunded` | `P-REFUND` + `P-RELEASE` (hold returns to `poster.available`, `hold_state=released`), **no compensation** | `reason=arbitrated` |
| B16 | `arbitrating` | arbitration closed: outcome `mediated` | from §2 | `completed` | `P-MEDIATE(ratio)` + `P-RELEASE` | `reason=mediated`; sets `result_public_at` as B10 does (CI-A-031 (2)) |
| B17 | any non-terminal except `arbitrating` | force end (superadmin applies, another superadmin approves) | `approval_requests` approved; target state revalidated at execution; `completed` only from a state with a taker (`in_progress`, `ai_precheck`, `pending_acceptance`, `rejected`), from `open` only `refunded` (CI-045) | `refunded` or `completed` (as chosen) | `P-REFUND` or `P-SETTLE`, plus `P-RELEASE`; fee kept | `reason=forced`; when the target is `completed`, sets `result_public_at` as B10 does (CI-A-031 (2)) |

Telemetry `bounty_status_changed.reason` values = the `reason` codes above:
`published, taken, no_taker, deadline_missed, cancelled, submitted, precheck_failed, reopened, precheck_passed, precheck_skipped, accepted, auto_accepted, rejected, result_accepted, auto_result_accepted, arbitration_requested, arbitrated, mediated, forced, ai_failed`.

**AI bounties (`mode=ai`, FR-BT-11; owner design 2026-12-28).** The rows above apply with these differences; the taker is UTrust AI, the user `0000000000000000000000YTA1` (`kind='ai'`, created by migration 0017). E51 (fewer than 3 unfinished bounties) does not apply to it; its capacity is bounded by `ai.daily_budget_points` (CI-A-028 (2)).
- *Start.* B1 is as for a human bounty (no hold). The dispatcher (`ai-task-dispatcher`) turns `bounty.published` into `ai.verify_requested` (`attempt=1`) and, in the same transaction, records the task on the bounty (`bounties.ai_verify_task_id`, each attempt overwrites it). Only the result or the failure of that task is applied; any other `task_id` is ignored and nothing is written. When the result or the failure is applied, the same transaction sets the column to NULL, so a redelivery of the same result finds no bounty and is ignored; NULL therefore does not mean "never dispatched" (CI-A-030 (1)). The bounty stays `open` while the verifier works; no human can take it (E60).
- *Result.* On `ai.verify_completed` with `status=ok` the server does B2 and B5 in one transaction as the AI user: it takes the bounty and submits the evidence items of the event (1–10, each with a `source_url`), and stores the event's `process` in `bounty_submissions.ai_process`. Then `ai_precheck` as for anyone: the pre-check is a different agent with its own prompt and judges the verifier's submission like a human's (owner decision 2026-12-28).
- *Pre-check failed* (B7, attempt 1 or 2): the bounty goes back to `in_progress` and `ai-result-handler`, on the transaction that applies B7, writes the next `ai.verify_requested` with `attempt` + 1 and `feedback` = the pre-check's reasons and records its task on the bounty, so the verifier tries again knowing why it was returned and the retry cannot be lost between two steps (CI-D-016 (1); not the dispatcher, which never sees B7).
- *Failure.* Rows B3b and B8b: the bounty is refunded with `reason=ai_failed`. `ai.verify_completed` with `status=failed` = the run ended with no grounded item (it carries `process`, which is not stored: there is no submission); `ai.task_failed` = the engine could not run it (model unavailable, invalid output twice, input unreadable, no budget). Both refund (CI-D-015 (3)). A verifier that sends nothing at all is ended by B3 or B6 at the deadline.
- B9, B9b, B10 and B11 are unchanged; after B11 an AI taker neither accepts the result nor requests arbitration (CI-024). Every delivery is idempotent on `task_id`: a redelivered result changes nothing.
(PRD 12.2 lists the same set; `make contract-check` compares this list, the table above and the telemetry schema, so they cannot drift again — CI-004.)

## 2. Arbitration (仲裁) — table `arbitrations`, statements `arbitration_statements`, members `arbitration_members`, rounds `arbitration_rounds`

`arbitrations.kind` = `bounty` (悬赏仲裁, this section A1–A8) or `review` (评审异议仲裁, FR-RV-8, §2.1). Both share the states, the arbitrator assignment (A2), recusal (A8) and the signed-vote rule (A7).

| code | 中文 |
|---|---|
| `accepted` | 已受理 |
| `awaiting_statements` | 待陈述 |
| `mediating` | 调解中（`round` 1–3） |
| `deciding` | 裁决中 |
| `closed` | 已结案（`outcome`: kind `bounty` = `taker` \| `poster` \| `mediated`; kind `review` = `upheld` \| `dismissed`; `closed_by` = `mediation` \| `vote` \| `default`） |

| id | from | trigger | rule | to | effect |
|---|---|---|---|---|---|
| A1 | — | created by B13 (kind `bounty`) or R2 (kind `review`), same transaction | — | `accepted` | — |
| A2 | `accepted` | assign 3 arbitrators (system) | weighted-random: lower open workload → higher weight; must have the arbitrator switch on, eligibility (reviewer, domain reputation ≥ 80, ≥ 5 reviews: votes cast on review panels that have closed, CI-A-023 (6)), not a party, no related account, no conflict of interest (kind `bounty`: the two parties and every earlier member of the case, recused ones included; the claim's creator is not excluded; CI-A-023 (1)); if fewer than 3 eligible → stay `accepted`, alert, admin may assign (FR-AD-4) | `awaiting_statements` | `due_at = now()+48 h`; notify parties and arbitrators (`arbitration.status_changed` carries `arbitrator_ids`) |
| A3 | `awaiting_statements` | both parties submitted a statement (`arbitration_statements`, one per party) | — | `mediating` (round 1) | creates `arbitration_rounds(n=1, ratio=70)`, `due_at = now()+48 h` |
| A3d | `awaiting_statements` | 48 h passed and at least one party has not submitted (system, E7/E64); at or after `due_at` a statement is 409 `ILLEGAL_STATE_TRANSITION` and nothing is written, also before the scan has run (CI-A-025 (3)) | “没提交陈述的一方视为败诉”, **decided 2026-12-17: executed automatically and the case closes at once, no mediation**. Applicant = taker, respondent = poster. Flags `applicant_defaulted` / `respondent_defaulted` are set | `closed` (`closed_by=default`) | only the poster defaulted → `outcome=taker` (B14: settle + compensation from the hold). Only the taker defaulted → `outcome=poster` (B15: refund + release). **Both defaulted** → `outcome=poster` (the applicant lost; decided 2026-12-17, CI-018). The 3 assigned arbitrators receive their compensation share when the outcome is `taker` even though they did not vote (decided 2026-12-17, CI-019) |
| A4 | `mediating` (round n) | a party **accepts** the proposed ratio, or a party does not respond within 48 h (deemed acceptance); at or after the round's deadline a rejection is 409 `ILLEGAL_STATE_TRANSITION` and nothing is written, an acceptance is still taken (CI-A-025 (2)) | "any one side accepting ends it" (FR-AR-3/4) | `closed` (`outcome=mediated`, `closed_by=mediation`) | taker gets ratio of reward: round 1 = 70 %, 2 = 60 %, 3 = 50 % → B16 |
| A5 | `mediating` (round n < 3) | **both** parties explicitly reject | — | `mediating` (round n+1) | new round row with next ratio |
| A6 | `mediating` (round 3) | both parties explicitly reject | — | `deciding` | `due_at = now()+48 h` (deadline not in spec; default confirmed 2026-12-17, CI-007) |
| A7 | `deciding` | 2 of 3 arbitrators cast the same vote (kind `bounty`: `taker` or `poster`; kind `review`: `uphold` or `dismiss`), each with a signed reason | arbitrators never see each other's votes before their own; a recused member is replaced first; on `deciding_hours` expiry the scan reassigns non-voting arbitrators and alerts, it never decides by itself (CI-007): each active seat without a vote becomes `recused` and as many replacements are drawn as in A2, `due_at` restarts, cast votes stay; with too few eligible users nothing is written and the next run tries again with a WARN alert; no event (CI-A-025 (4)) | `closed` (`closed_by=vote`; kind `bounty`: `outcome=taker`/`poster`; kind `review`: `upheld`/`dismissed`) | kind `bounty` → B14 / B15; kind `review` → R4 / R5; after closing, the readers of the case see each vote and reason signed with the arbitrator's nickname (`ArbMember.vote`, `reason`; null before; CI-A-023 (2)). Until FR-AR-5 (B14) is merged every `taker` vote is 409 `ILLEGAL_STATE_TRANSITION` and writes nothing (CI-A-023 (5)) |
| A8 | `awaiting_statements` / `mediating` / `deciding` | arbitrator recuses (arbitrator, with reason) | member status `recused` is permanent for that case | same state | system assigns a replacement (excluded: parties, recused members, conflicts) in the same transaction, all or nothing: a seat that has voted cannot recuse (409, `details.reason=already_voted`); with nobody eligible the recusal is 409 `details.reason=no_replacement` and nothing is written; in `deciding` `due_at` restarts at now + `deciding_hours`, in the other states it stays; `recuse` is offered by state, role and "has not voted" only; no event (CI-A-026) |

Compensation (decided 2026-12-17, second round: the 20 % is **frozen when the bounty is published**, B1, and unfrozen when the bounty ends) is paid only when the outcome is `taker` (A7 vote or A3d default), from the hold, so no shortfall can occur and the poster's balance can never block an arbitration (CI-022 closed); on outcomes `poster` and `mediated` the hold is released. Kind `review` has no compensation, no hold, no mediation and no point movement of any kind.

Reading a case (`getArbitration`; decided 2026-12-27, CI-A-022 (4)): only the parties and the **active** arbitrators; a recused arbitrator gets 403. A reader always sees their own statement; the other party's statement, and both statements for an arbitrator, only once the case has left `accepted` and `awaiting_statements`. `BountyDetail.arbitration_id` is returned to every logged-in viewer (an id only).

### 2.1 Review-dissent arbitration (评审异议仲裁, FR-RV-8) — kind `review`

Trigger: a review panel closes with exactly two identical votes `v` ∈ {`supported`, `refuted`} and one vote of the opposite pole (C2): **2 × `supported` : 1 × `refuted`, or the mirror 2 × `refuted` : 1 × `supported`** (both directions, decided 2026-12-17, CI-020). The lone reviewer (the *dissenter*; his vote is stored in `review_panels.dissent_decision`) may take the decision to arbitration once, within `arbitration.dissent_window_hours` (default 24 h, confirmed 2026-12-17, CI-017; shorter than the 48 h observation so the claim is still `provisional`). A third vote of `insufficient` never makes a dissenter. Rules are those of the bounty arbitration **minus mediation, compensation and points**.

| id | from | trigger | rule | to | effect |
|---|---|---|---|---|---|
| R1 | (panel) | C2 closes the panel 2:1 as above (system) | two identical votes of one pole, one vote of the other pole (`insufficient` does not count) | panel stays `closed` | `review_panels.dissent_reviewer_id`, `dissent_decision`, `dissent_until = now() + dissent_window_hours`; event `review.panel_closed` carries both (null when there is no dissent) |
| R2 | — | request review arbitration (the dissenter) | caller = `dissent_reviewer_id`; now ≤ `dissent_until` (else 409 `DISSENT_WINDOW_CLOSED`, E63); claim `verdict_state=provisional` and this panel is the claim's latest closed panel; no arbitration for the panel yet (`arbitrations.panel_id` unique → 409 `ARBITRATION_ALREADY_REQUESTED`). Codes (CI-A-027 (4)): not the dissenter, a panel without a dissenter, a claim with no closed panel, or a newer panel closed since → 403 `FORBIDDEN`; after `dissent_until` (at it exactly the request is still accepted) or a claim no longer provisional → 409 `DISSENT_WINDOW_CLOSED`. `review.arbitration_status_changed` carries `arbitrator_ids` when `to_status=awaiting_statements` | `accepted` | creates `arbitrations(kind=review, claim_id, panel_id, requested_by)`, ticket `arbitration_request` (target `arbitration`), sets `claims.due_at = NULL` (observation paused, C7) |
| R3 | `accepted` | arbitrators assigned (A2) | the 3 panel reviewers, the claim creator and parties with conflicts are excluded; eligibility as A2 | `awaiting_statements` | `due_at = now()+48 h` |
| R3a | `awaiting_statements` | the dissenter submits a statement | 10–2000 chars | `deciding` | `due_at = now()+48 h` |
| R3d | `awaiting_statements` | 48 h without a statement (system, E64) | the dissenter is “deemed to lose” | `closed` (`outcome=dismissed`, `closed_by=default`) | `applicant_defaulted=true` → R4 |
| R3v | `deciding` | A7 with `uphold`/`dismiss` | 2 of 3 | `closed` (`upheld` or `dismissed`, `closed_by=vote`) | R5 or R4 |
| R4 | `closed` | outcome `dismissed` | — | — | claim stays `provisional`, `verdict` unchanged, `claims.due_at = now()+48 h` (observation restarts, C8) |
| R5 | `closed` | outcome `upheld` | — | — | `claims.verdict := review_panels.dissent_decision` (the dissenter's own vote: `refuted` in the original case, `supported` in the mirror case), claim stays `provisional`, `claims.due_at = now()+48 h` (C9). The normal reputation settlement at C4 then runs on the flipped verdict |

A8 (recusal) applies. Mediation transitions (A3, A4, A5, A6) never occur for kind `review` (`ck_arbitrations_review_no_mediation`). Every arbitration event for this kind carries `claim_id`, not `bounty_id`.

## 3. Claim verdict state (说法定论) — table `claims` (`verdict_state`, `verdict`, `status`), panels `review_panels`, votes `review_votes`

`claims.status`: `normal` | `folded` (已折叠; independent of verdict state; folded claims accept no votes/comments/evidence, E34).

| code | 中文 |
|---|---|
| `no_verdict` | 尚无定论 |
| `in_review` | 评审中 |
| `provisional` | 暂定 |
| `final` | 定论 |

`claims.verdict` ∈ `supported` (属实/有证据支持) | `refuted` (不实/被反驳). The spec never defined what a reviewer votes on; **decided 2026-12-17 (CI-001)**: each reviewer's `decision` ∈ `supported | refuted | insufficient`; "2 of 3 agree" = two identical non-`insufficient` decisions.

| id | from | trigger | rule | to | effect |
|---|---|---|---|---|---|
| C1 | `no_verdict` | evidence meets entry condition (system) | entry condition **decided 2026-12-17 (CI-002)**: ≥ `review.min_evidence` (2) evidences and no open panel | `in_review` | creates `review_panels` (one open panel per claim, partial unique index), assigns 3 reviewers (weighted random; switch on; domain reputation ≥ 60; no conflict) |
| C2 | `in_review` | 3 votes in; 2 identical non-`insufficient` | independent voting, reasons signed and public | `provisional` | set `verdict`; `due_at = now()+48 h`; if exactly two votes are identical and the third is the opposite pole (`supported` vs `refuted`) → R1 (record the dissenter and his vote) |
| C3 | `in_review` | 3 votes in; no 2 identical non-`insufficient` | — | `no_verdict` | panel closed |
| C4 | `provisional` | 48 h elapsed, no new evidence (system) | scan uses `due_at <= now()`; `due_at` is NULL while a review arbitration is open, so the claim is skipped | `final` | enqueue **reputation settlement** (§8), keyed `(claim_id, verdict_seq)` |
| C5 | `provisional` | new evidence during observation | **suppressed while a review arbitration is open on the claim** (the evidence is stored and shown; decided 2026-12-17, CI-021) | `in_review` | observation aborted, new panel round; `verdict` and `due_at` are cleared, `verdict_seq` stays; the conditions of C1 apply (not folded, independent evidence, 3 eligible reviewers), otherwise nothing is written and `review-reopen-scan` tries again; no time limit: evidence created during the observation reopens whenever it is found (CI-B-021 (1)(5)(6)) |
| C6 | `final` | new evidence **or** superadmin-approved recompute (two-person approval) | — | `in_review` | `verdict_seq+1`; `verdict` and `due_at` are cleared; the conditions of C1 apply as in C5; round n is settled in its own transaction first; "the new verdict differs" is decided at round n+1's C4, and a round n+1 that ends in C3 is no overturn (CI-B-021 (1)(2)(5)) → reputation recompute (§8) |
| C7 | `provisional` | review arbitration opened (R2) | — | `provisional` | `due_at = NULL` (observation paused) |
| C8 | `provisional` | review arbitration closed `dismissed` (R4) | — | `provisional` | verdict unchanged, `due_at = now()+48 h` |
| C9 | `provisional` | review arbitration closed `upheld` (R5) | — | `provisional` | `verdict := dissent_decision`, `due_at = now()+48 h`; `verdict_seq` unchanged |

## 4. Back-office ticket (工单) — table `tickets`, log `ticket_logs`

`kind`: `report` (举报) · `appeal` (申诉) · `inquiry` (咨询) · `certification` (认证) · `arbitration_request` (仲裁申请).
`status`: `pending` (待领取) · `processing` (处理中) · `done` (已处理).
`stage` (user-visible progress, FR-MD-3): `submitted` → `ai_screening` → `human_review` → `resolved` → `closed`.
SLA (`ticket.sla_hours.*`): report 48, appeal 168, inquiry 72, certification 72, arbitration_request 48. Red flag when `due_at - now() <= 6 h`.

| id | from | trigger (actor) | rule | to | effect |
|---|---|---|---|---|---|
| T1 | `pending` | claim (moderator/superadmin) | `UPDATE … SET owner=?, status='processing', version=version+1 WHERE id=? AND version=? AND owner IS NULL AND (kind<>'appeal' OR original_handler IS DISTINCT FROM ?)`; batch claim returns per-item results, no whole-batch rollback; lost race → 409 | `processing` | `stage=human_review`, log |
| T2 | `processing` | transfer or escalate to superadmin (handler) | owner changes | `processing` | `version+1`, log |
| T3 | `processing` | release (handler) | — | `pending` | `owner=NULL`, log |
| T4 | `processing` | resolve (handler) | `basis` ≥ 10 chars, may not simply copy the AI suggestion; delete only for privacy leak/illegal content; appeal reviewer ≠ original handler | `done` | `stage=resolved`, apply action (penalty, restore, …), notify, emit `report_resolved`/`appeal_resolved` |
| T5 | `pending` or `processing` | SLA passed (system scan) | `due_at <= now()` | `pending` | `owner=NULL`, notify duty lead |
| T6 | `done` | 7 days passed or appeal filed | — | `done` + `stage=closed` | appeal filed → new ticket kind `appeal`, original action unchanged until resolved; successful appeal restores content and reputation within 24 h |

Duplicate reports on the same target merge into the existing open ticket (`reports.merged_into`). An `arbitration_request` ticket is created by B13 (target = the bounty's arbitration) and by R2 (target = the review arbitration); in both cases it exists so that an admin can assign arbitrators when fewer than 3 are eligible (A2). Until the admin console is built no ticket is written (`arbitration.NoTickets{}`; `docs/deferred.md` row 36, CI-A-022 (1)).

## 5. Approval request (二人审批) — table `approval_requests`

`type`: `recompute` (定论重算) · `force_end` (强制结束悬赏) · `adjust` (调账 > 500 points).
`status`: `pending` → `approved` | `rejected` | `expired`.
Rules: `approver ≠ applicant`; at most one `pending` per `(type, target)` (partial unique index); `approved` executes the action **in the same transaction** after re-validating the target state (if invalid → request is marked `rejected` with `decision_note='target_state_changed'`, nothing executes, and `reason` stays the applicant's own reason; a `recompute` on a claim with an open review arbitration is invalid); `expired` after `approval.expire_hours` (**[PROPOSED]** 72). Who may apply/approve: `recompute` & `force_end`: superadmin / another superadmin; `adjust`: filed only through `adminAdjust` (`adminCreateApproval` answers 400 to `type=adjust`), for an amount above `approval.adjust_threshold_points`; approved by another finance or a superadmin, never the applicant and never the owner of the account; it references an order id (a ticket id once tickets are restored). A second request while one is pending for the same type and target is 409 `ILLEGAL_STATE_TRANSITION` with `details.approval_id` (CI-A-037 (4), (5)).

## 6. Other small machines

| Table | status codes | transitions |
|---|---|---|
| `topup_orders` | `pending`, `paid`, `closed` | `pending→paid` on gateway callback (idempotent on order id → `P-TOPUP`); `pending→closed` after 30 min without callback (no posting) |
| `shop_orders` | `completed` | created in one transaction with `P-SHOP`; `idem_key` unique |
| `ledger_freezes` | `active`, `lifted` | created `active` by the reconcile job for a difference traced to one user (at most one `active` per user); `active→lifted` by finance or a superadmin with a reason of at least 10 characters, after the user is reconciled again; a lift while the difference remains is forced, and only a superadmin may do it (CI-A-037 (7)) |
| `certifications` | `pending`, `approved`, `rejected` | created `pending` by `createCertification`; driven by a `certification` ticket once the admin console exists. Until then no ticket is written and `ticket_id` stays NULL, as for arbitration (CI-B-030 (3)) |
| `users.status` | `normal`, `banned` (P0); `restricted`, `muted` (P1) | admin penalty |
| `evidences.status` | `active`, `folded` | moderator action |
| `comments.status` | `visible`, `folded` | moderator action |
| `outbox_events.status` | `pending`, `sent` | relay marks after Kafka ack |

## 7. Ledger postings (积分账本)

Accounts (`ledger_accounts.kind`): `available` (用户可用), `frozen` (用户冻结), `platform_income` (平台收入), `platform_payable` (平台应付), `source` (充值来源). All accounts credit-normal (conventions §3). "A → B (x)" = debit A, credit B, amount x; both legs share one `txn_id`, same transaction as the state change; one idempotency key per posting.

| id | business | key | entries |
|---|---|---|---|
| `P-TOPUP` | top-up | `topup:{order}:credit` | `source → poster.available (points)` |
| `P-PUBLISH` | publish bounty | `bounty:{id}:publish` | `poster.available → poster.frozen (reward)`; `poster.available → platform_income (1)`; `mode=human` only: `poster.available → poster.frozen (T)`, `T = floor(reward×20/100)` = the compensation hold |
| `P-SETTLE` | settle to taker | `bounty:{id}:settle` | `poster.frozen → taker.available (reward)` |
| `P-REFUND` | refund | `bounty:{id}:refund` | `poster.frozen → poster.available (reward)` (fee never returned) |
| `P-MEDIATE` | mediated split | `bounty:{id}:mediate` | `poster.frozen → taker.available (floor(F×ratio/100))`; `poster.frozen → poster.available (F − that)` |
| `P-COMPENSATE` | compensation to the taker, arbitrators and platform (outcome `taker`) | `bounty:{id}:compensate` | `poster.frozen → taker.available (taker)`; `poster.frozen → arbitrator_i.available (each)` ×3; `poster.frozen → platform_income (platform)`; amounts per conventions §3; the three amounts sum to `T`, the hold is consumed exactly |
| `P-RELEASE` | unfreeze the hold when the bounty ends in any way except outcome `taker` (B3, B4, B6, B10, B12, B15, B16, B17) | `bounty:{id}:hold_release` | `poster.frozen → poster.available (T)`; skipped when `hold_state='none'` |
| `P-TIP` | tip evidence | `tip:{idem}:pay` | `tipper.available → author.available (amount)`; tipper ≠ author; no reputation effect. `{idem}` = `<tipper_id>.<Idempotency-Key>` (keys are per user, the posting key is global; CI-A-016 (1)). Refused: folded evidence or evidence of a folded claim (409 `CLAIM_FOLDED`); an author who is banned or an AI account (403 `FORBIDDEN`, `details.reason` = `author_not_tippable`) (CI-A-016 (4)) |
| `P-SHOP` | shop order | `shop:{order}:pay` | `user.available → platform_income (price)` |
| `P-ADJUST` | manual adjustment (a user's available account only) | `adjust:{adjustment_id}:post` | credit: `platform_payable → user.available`; debit: the reverse; one `ledger_adjustments` row per posting; an amount above `approval.adjust_threshold_points` (500) needs an approved approval first (CI-A-037) |

Invariants (tested; run daily by reconcile job and exposed in `GET /admin/api/v1/ledger/reconcile`): every `txn_id` debits = credits; Σ over all accounts = 0; user `available` and `frozen` ≥ 0; Σ(user available + frozen) = Σ top-ups + adjustments − Σ consumption, where **consumption** is every amount that leaves the user accounts for `platform_income`: the publish fee of `P-PUBLISH`, `P-SHOP`, and the platform part of `P-COMPENSATE`. An amount that moves between user accounts or inside one user is not consumption: the reward to the taker (`P-SETTLE`), `P-MEDIATE`, `P-TIP`, the taker and arbitrator parts of `P-COMPENSATE`, freezing, `P-REFUND`, `P-RELEASE`. Rule for a new posting: it is consumption exactly when a leg credits `platform_income` from a user account (CI-A-008 (3)); Σ user `frozen` = Σ over non-terminal bounties of (`reward` + `compensation_hold`). A violation raises an alert (one ERROR line with `alert=true` and one line per difference, ids and amounts only). With FR-AD-6, a difference that is traced to one user also freezes that user's spending (a `ledger_freezes` row): `createBounty`, `tipEvidence` and `createShopOrder` answer 403 `ACCOUNT_FROZEN`; incoming points and adjustments are never refused; a global or platform-only difference only alerts; finance or a superadmin lifts a freeze (CI-A-037 (7)). Until FR-AD-6 is built nothing is frozen: a freeze needs an admin path to lift it (CI-A-019 (1)). The tip check covers the receiver as well: the author of the evidence is read through the interface of module B (CI-A-019 (2)); with FR-AD-6, adjustments are read from `ledger_adjustments`: every `P-ADJUST` transaction has exactly one row, and every row above the threshold has an approved approval (CI-A-037 (1)).

**Review panels: rules decided with CI-B-017 (2026-12-26).**
- *Who may not review a claim (C1, replacements too)*: its creator, the author of any of its evidence items (folded ones too), and anyone who recused on an earlier panel of the claim. Candidates are `kind=human`, `status=normal`, reviewer switch on, reputation ≥ `review.min_reputation` in the claim's domain. Related accounts are added when there is data for them.
- *Independent evidence (C1, CI-B-018)*: the entry condition counts only independent active items: the number of distinct authors **and** the number of distinct sources among the claim's `status=active` evidence must both be ≥ `review.min_evidence`. A source is the normalised `source_url`; an item with materials and no link is a source of its own. Two items by one author, or two items citing one link, count once. A verdict comes only from a panel (C2): "an authoritative first-hand source plus 2 independent items" (PRD FR-RV-3) is the condition to open a review and what reviewers judge, never a verdict by itself.
- *When C1 runs*: right after the evidence transaction commits, in its own transaction that locks the claim row first; a worker scan every minute catches a missed attempt and claims that had fewer than 3 eligible reviewers. `claim.events` gets no consumer group for it.
- *Voting deadline*: `review_panels.due_at` = opened + `review.vote_hours` (72). A scan marks a reviewer who has not voted by then `recused` and draws **one** replacement by the same weighted draw, with a new deadline of `review.vote_hours` for the panel; with fewer eligible candidates than late reviewers **nothing** is written (all or nothing), the panel stays open and the scan tries again. A vote does not check `due_at`: a late reviewer may vote until the scan replaces them (decided 2026-12-27, CI-B-019). A replacement emits no event of its own until notifications are built (`review.panel_opened` is not reused).
- *Observation and settlement (C4, C7, C8, C9; CI-B-020)*: C7 and C8 change only `due_at` and write no event (`version+1`); C9 changes the verdict and writes `claim.status_changed` (`provisional`→`provisional`, `verdict_seq` unchanged). A `final` claim keeps `due_at` as the cut-off of the evidence the settlement judges; "new evidence during the observation" is an active item with `created_at > due_at − review.provisional_observation_hours`. A verdict rule of §8 carries `verdict_seq` (≥ 0) and no other rule may. The settler answers superseded for an older round: C6 (FR-RV-5) settles round n in its own transaction before `verdict_seq+1`. Module A passes the time the arbitration was accepted to `ResumeObservation` and `FlipVerdict`: active evidence created after the deciding panel closed and before that time sends the claim to C5, not to a new 48 h (built with FR-RV-5 and FR-RV-8).
- *Public reasons (FR-RV-2)*: `listClaimReviews` returns closed panels only; the votes of an open panel are never returned to anyone but their own reviewer.
- *Folding*: folding a claim does not stop its review; the panel goes on and closes by C2 or C3.
- *Arbitration of a review*: `ReviewTask.arbitration_id` and the full R2 condition come from module A's interface (built with FR-RV-8).

## 8. Reputation (信誉) rules — FR-RV-6, FR-RV-7 (events in `reputation_events`, score per `(user, domain)`, floor 0, fixed steps in `config_params` `reputation.delta.*`)

| reason code | who | delta |
|---|---|---|
| `evidence_supported_verdict` | author of evidence recognised as supporting the verdict, on C4: once per author, claim and round (`ref_type=claim`), for `status=active` items whose stance matches the verdict (`support`↔`supported`, `refute`↔`refuted`) and whose `created_at ≤ due_at`; several items by one author earn it once (CI-B-020 (1)) | +3 |
| `review_agreed` | reviewer whose vote matches the final result; only the panel that made the verdict counts, a recused reviewer gets nothing; after C9 the verdict is the dissenter's vote (CI-B-020 (2)) | +2 |
| `review_disagreed` | reviewer of that panel whose vote differs (`insufficient` included) | −1 |
| `bounty_accepted` | taker when the bounty changes into `completed` with `reason` `accepted`, `auto_accepted` (B10) or `arbitrated` (B14); not `mediated` (B16) and not `forced` (B17). The AI account gets it as well when it is the taker, so that a poster can compare it with human takers (CI-B-016 (3)(4)) | +5 |
| `verdict_overturned_author` | author of previously valid evidence when a verdict is overturned: the authors who hold the `evidence_supported_verdict` credit on the claim (credited and not yet debited), once each | −3 |
| `verdict_overturned_reviewer` | reviewers who voted for the overturned result: those round n credited with `review_agreed` | −2 |
| `overturn_evidence_author` | author of the evidence that overturned it: once per author of an active item with the new verdict's stance created after round n's deciding panel closed | +3 |
| `penalty_fake_evidence` / `penalty_privacy_leak` | moderator penalty (FR-MD-4, 虚假证据 / 泄露隐私) | −10 each |
| `penalty_vote_manipulation` | 刷分刷票 | −5 |
| `penalty_malicious_report` | 恶意举报 | −3 |
| `penalty_other` | 暴力煽动、广告灰产、其他违规 (penalty kinds `violence_incitement`, `ad_spam`, `other`) | −2 |

Floor 0 and the sum: an event stores the change that **was applied**, not the nominal step (−3 at score 1 is stored as −1, at score 0 as 0, and the row is still written so the rule counts once), so a score always equals the sum of its events (CI-B-016 (5)). Development only: `make seed-reviewers` writes events with the reason `dev_seed`, which `ApplyReputation` refuses and which no production path writes (CI-B-016 (6)).

Recompute (§3 C6) writes **new** events keyed by `(claim_id, verdict_seq)`; old events are never edited (idempotent, resumable, batched per user). Decided 2026-12-28 (CI-B-021): the overturn rules carry the new round's `verdict_seq`; an author who holds the `evidence_supported_verdict` credit on a claim is not paid it again by a later round that confirms the verdict (no farming by reopening); the reviewers of a new panel are paid +2/−1 for their votes as usual. Each panel records its round (`review_panels.verdict_seq`) and its close time (`closed_at`, migration 0014): the previous round's deciding panel, its verdict and its cut-off are read from the panels, not from the reputation ledger. The members of the previous round's deciding panel are not drawn for the next round.
Reputation cannot be bought, transferred, or exchanged; certification never changes it. Review/arbitration eligibility thresholds are in the AGENTS/spec role table (reviewer ≥ 60 in one domain; arbitrator ≥ 80 and ≥ 5 reviews; bounty take threshold per bounty).
