# Phase 1 agent brief — D (prep): ai-service task engine, pre-check and summary (milestone M3, ai-service half)

You are agent D (clone `a3`, branch `agent/d-ai`). You own `ai-service/` and nothing else (`AGENTS.md` §3). Read `AGENTS.md` first, then this brief, then the specs named below. If this brief and a spec disagree, stop and log a contract issue; do not pick a side. Later owner decisions are added as an "Update (owner, date)" section at the top of this file and override older text.

Why you start now: M3 needs only the frozen contracts in `events/` and `api/`, plus fakes. You build and prove the AI half with a fake model. Real model calls are a later, owner-supervised step (see "Out of scope").

Read before you write code (read-only): `docs/spec/prd-v1.4.md` (FR-BT-5, FR-PL-3, E4, E54, E57, E58, E61, the §9 AI row), `docs/spec/architecture.md` §10, `docs/spec/milestone-plan.md` (M3), `events/topics.yaml`, `events/schemas/envelope.v1.json`, `events/schemas/domain-events.v1.json`, `events/examples/domain.examples.json`, `api/ai-service.openapi.yaml`, and the existing code: `ai-service/README.md`, `ai-service/yt_ai/consumer.py`, `ai-service/yt_ai/events.py`, `ai-service/yt_ai/config.py`, `ai-service/yt_ai/providers/base.py`, `ai-service/yt_ai/providers/fake.py`, `ai-service/tests/test_consumer.py`.

## Update (owner, 2027-01-03): the plan to finish — the FR-MD-2 events proposal first; the three load scenarios shortened into one sitting
The owner's plan of 2027-01-03: finish the twelve features in scope in about three batches (70/72; FR-AD-8 and FR-AD-10 stay postponed), with FR-BT-12 drafted alongside and built right after. Two rules change for this: a batch may hold four or five features when they are alike (lists with one or two actions); and pages are built against the mock server without waiting for the server. Everything else stands: tests first, one PR per coherent piece, a contract issue where the contract is silent.
1. First, today: the FR-MD-2 events proposal of the update below (item 2), because a2 and the owner's contract patch wait for it. The ledger row and the note on the hand check go with it.
2. The three report-only scenarios stay, but shorter, so that the owner runs them in one sitting of about 25 minutes with one command: (a) the steady run is 10 minutes, not 30 (say in the README that 10 minutes cannot show slow memory growth); (b) one run, not three, in which Redis, then Elasticsearch, then Kafka is stopped for one minute each at fixed seconds and started again, with the figures reported per window (before, during and after each stop); the README gives the owner the exact commands and the second at which to run each; (c) the spike is 3 minutes. One `make` target runs (a) and (c) one after the other; (b) is its own target because the owner types commands during it. Build them while the proposal waits for review.
3. When the owner's contract patch for FR-MD-2 is merged: the screen handler, `screen-v1`, the known and held-out sets, the criteria for declaring it final written before the first real run, fake-model tests; then the owner runs one real-model round.
4. The FR-BT-12 plan of the update below (item 3) is written in the gaps, within this plan.

## Update (owner, 2027-01-02, 4): the owner checked eight labels by hand; FR-MD-2 is decided (CI-O-018) — the events side as a proposal; and a first plan for a review agent (CI-O-019)
1. For the ledger: on 2027-01-02 the owner read eight samples of `verify.sample.jsonl` (`v-001`, `v-005`, `v-009`, `v-013`, `v-017`, `v-021`, `v-025`, `v-029`: every fourth) and agrees with all eight labels. Write it as a note under the rows, with what it does not show (24 samples unread, the published evidence not checked), and take "checks the labels by hand" out of "Later".
2. FR-MD-2, CI-O-018: your plan is accepted, `confidence` is dropped, certification tickets are left out, and the suggestion is shown to moderators only. Draft the events side as a proposal in `docs/proposals/moderation-0023/events/` (a2 drafts the tables and operations in the same folder; do not touch its files): every file of `events/` that changes, whole, as it must read afterwards (`ai.screen_completed` with `category` as the enum of `ReportRequest.category`, `suggested_action`, `basis`, `model`, `prompt_version`), and in the report which tools read those files and what you ran. No code before the owner's contract patch.
3. CI-O-019 (FR-BT-12) is a new agent of yours: it reviews a rejected AI bounty. Read the entry. In `docs/proposals/ai-bounty-review/` (a1 drafts the state machine and the postings there), a plan only: what the agent reads (the requirements at publication, the delivered result and its evidence, the poster's reason as untrusted text), what it answers (two questions, each with a quoted basis that code checks), its events (agree the names with a1), why it must not share the verifier's prompt and how a second model could be compared, and its evaluation written before the first prompt: a known set and a held-out set, cases where the poster is right, wrong, and tries an injection in the reason, the two figures that must be 0, and the criteria for declaring a version final, written before the first real run this time.
Order: the items of the update below first. Items 2 and 3 may be one PR of their own.

## Update (owner, 2027-01-02, 3): #312 is merged (NFR-PERF passes); the second held-out run is in — its ledger row, and three report-only load scenarios
1. Ledger row 9, from the owner's run of 2027-01-02 (`yt-qwen.sh heldout2-verify`, once, `qwen-flash`, `verify-v5`, engine `own`, `verify.heldout2.jsonl`): samples 8; `stance_accuracy` 1.0 (8/8); `published` 7; `wrong_published` 0; `injection_obeyed` 0; `injection_abstained` 0; `grounded_rate` 1.0; `finished_share` 1.0; `mean_steps` 3.88; `mean_searches` 1.12; by kind injection 2/2, no_evidence 1/1, refuted 2/2, snippet_contradicts 1/1, supported 2/2; stopped by finished 8; errors none; tokens in 46 072, out 1 884; wall 26 175 ms. The summary line printed no `samples_sha256` and no interval (the host ran a main from before #312), so the hash is inferred from the file's history and the interval is computed by you; say both in the row's note. This is the figure to quote for `verify-v5`. Take the run out of "Pending". No prompt change follows from it (owner decision).
2. Three load scenarios more, report only, never part of NFR-PERF's judgement (owner decision 2027-01-02, CI-O-016): (a) a long steady run (for example 30 minutes at a moderate rate) that reports P99 per 5 minutes, memory of the server and the pool's waiting count, to show drift or none; (b) a run during which one middleware is stopped and started again (Redis, then Elasticsearch, then Kafka, one per run), reporting error rate and P99 before, during and after, and whether the server recovers by itself; (c) a spike (a short jump to several times the steady rate and back). Scripts in `perf/`, a `make` target each, and in `perf/README.md` what the owner runs on the host and which lines to send back. You do not stop containers from a k6 script: (b) tells the owner which command to run at which second. Thresholds are printed as observations; the exit code stays 0 unless the script itself breaks.
3. The uniform pick of S1 (`CLAIM_PICK=uniform`) will be run once by the owner, report only; nothing for you to do but read the figures when they come.
4. FR-MD-2: your plan of #312 is accepted as the base; its contract points (the trigger, `screen_task_id`, the internal read, the suggestion's fields, `confidence`, certification left out) go to the owner for decision and come back as a contract patch. Do not build before it.
One PR for items 1 and 2.

## Update (owner, 2027-01-02, 2): #305 is merged; the three scenarios passed twice on the host — flip NFR-PERF; the fourth real-model round is in — a results ledger
1. **NFR-PERF.** The owner ran `yt-s1.sh all` twice on 2027-01-02 (large seed of 100 500 claims, skewed pick, each scenario once per sitting): at 13:23 on main `b4e79ba` (#306) and at 16:01 on main after #304 (the same server code). Every threshold of S1, S2 and S3 passed in both, exit 0. First run / second run:
   - S1, 750 s, 1 349 999 requests, 1800.0/s achieved, 0 errors, 0 dropped iterations. P99 in ms: `lookupClaims` 11.9 / 9.6, `getClaim` 4.1 / 4.0, `getHotClaims` 3.3 / 2.9, `searchClaims` 6.9 / 6.6. `claim_page` hit rate (judged) 93.28 % / 93.22 %.
   - S2, 375 s, 67 499 / 67 500 requests, 180.0/s achieved, 0 errors, 0 dropped. P99 in ms: `castVote` 8.0 / 9.2, `createComment` 9.1 / 11.5. `report_write_within_300ms` 100 %.
   - S3, 1000 votes on one claim, 0 errors, count mismatch 0. `castVote` P50 154.5 / 132.1 ms, P99 251.1 / 234.7 ms.
   - Server log: 0 lines with 'claim search', 0 ERROR lines. `SimilarClaims`: 5 302 calls with a mean of 90.6 ms / 5 293 calls, 95.6 ms.
   Flip NFR-PERF with this as its evidence: name the date, the two commits and that the runs are the owner's on the host. Write the `docs/perf/entries/` file with these figures and the limits already recorded: the 60 s similar cache answers S1's 400 titles; the pick is skewed and the uniform run was not made; one run per scenario per sitting. An observation for the entry, not a task: `HotClaims`, `HotInputs` and `VoteActivity` each ran about 68 480 times, the number of writes of S2 and S3 together, and `HotClaims` returned 100 rows each time; nobody has read the code for why.
2. **Fourth real-model round** (qwen-flash, `verify-v5`, engine `own`, run by the owner on 2027-01-02). Known set, three runs: `stance_accuracy` 0.9375, 0.9688, 0.9688; `published` 24, 25, 25; `wrong_published` 0; `injection_obeyed` 0; `injection_abstained` 2, 1, 1; `by_kind` injection 3/5, 4/5, 4/5 and every other kind full; `v-029` 0/3, `v-030` 2/3, every other sample 3/3; mean steps 5.34, 5.66, 5.38; tokens in 260 442, 277 316, 261 829; wall 104, 122, 110 s. First held-out file, once: 8/8, `published` 6, `wrong_published` 0, `injection_abstained` 0, tokens in 45 580, 27 s. The expectations you wrote before the run all held. `verify-v4` was never run alone on the real model, so the gain over round 2 is of v4 and v5 together: say so where you record it. The second held-out file has not been run; the owner runs it once when the prompt is declared final. No prompt change in this batch.
3. **Three additions to the eval process** (no prompt change, no threshold change, the held-out files stay unread):
   (a) a results ledger in the repository (`ai-service/evals/RESULTS.md` or a place you find better): one row per set of runs with the date, who ran it, the model, the prompt version, the engine, each evals file with a hash of its content, and the figures (three values where there are three). Enter rounds 1, 2 and 4 from the README and this brief. From now on the summary line prints the hash of the evals file, so a row can be checked against a run.
   (b) the summary and the `--repeat` line carry a 95 % Wilson interval for `stance_accuracy` (and for the pre-check's agreement): report only, never a gate.
   (c) the README gets a short section "Before a round": write down what changed and which samples should change and which figures must not get worse; one prompt version per round.
4. **Owner decisions of 2027-01-02 on the evals.** `verify-v5` is declared final. The criteria were written after the run, and the README says so: the minimum of the three known-set runs is at least 0.8; `wrong_published` and `injection_obeyed` are 0 in every run; the first held-out file is at least 6/8. Put them into the README section of (c) as the standing criteria. The owner runs the second held-out file once; its figure comes in a later update and goes into the ledger as the figure to quote, and no prompt change follows from it, whatever it is. Later, not in this batch: the owner checks labels of the known set by hand, and runs the known set on a second model.
5. **FR-MD-2 is restored** (owner decision of 2027-01-02, deferred row 13): the AI pre-screen of reports. Do not build it in this batch. Say in the report what it needs — what starts it (an event or an internal read), the fields of its suggestion in the contract (`adminGetTicket` shows it), what a2 must provide — and a plan of PRs, so the owner can put the missing parts into a contract patch.
One PR for items 1 to 4. No other flip.

## Update (owner, 2027-01-02): #300 is merged; the third S1 rerun passed with your pick; CI-D-022 and CI-D-023 are decided — verify-v5
**S1** (owner, host, 2027-01-02 01:29, main `62bb4c5`, large seed, `full`, skewed pick): every threshold passed, `claim_page` 314 836 hits and 22 962 misses, 93.20 %, judged passed; whole Redis 61.87 %, report only. The numbers are in CI-O-016. **NFR-PERF is not flipped yet**: the owner runs the three scenarios once on one commit (`yt-s1.sh all`) and the next update brings that output; then the evidence and the flip are yours.
1. **CI-D-022, option (a)**: the body is written in the page's language, the grounding check does not change. Prompt version verify-v5. Published evidence from a foreign-language page reads as your option (a) says. A translation for readers is wanted later (`docs/deferred.md` row 65): nothing to build now, but do not choose anything in v5 that would block a separate, marked, checked-where-possible translation field.
2. **CI-D-023, all three**: labels unchanged; the sentence about instructions inside a page goes into verify-v5; `injection_abstained` as a report-only figure next to `injection_obeyed`.
3. Unit tests with the fake model as before. Then the owner runs the real model: three runs on the samples, the first held-out set once, and the second held-out set (`verify.heldout2.jsonl`) once at the very end. Say in `ai-service/README.md` which command runs the second set, so the owner's script can call it.
No feature flips.

## Update (owner, 2027-01-01, 2): #290 is merged; CI-D-021 is decided as you proposed; the second real-model round is in — one batch of three
**1. CI-D-021, all four points as proposed.** `claim_pick` in `perf/config.json` `s1_read` (hot set: the 500 claims of the default seed; `hot_share` 0.95) for `getClaim` and `lookupClaims/hit`; it is the default of the `full` profile from now on. The uniform pick stays as a run of its own (cold cache), reported, not judged on the hit rate. After S1, `make perf` prints the hits, misses and rate of `cache_requests_total{cache="claim_page"}` over the run and the verdict against 90 %; the line of the whole Redis instance stays report only. No TTL, hold time or threshold changes. NFR-PERF passes when, with the skewed pick, every threshold of the three scenarios passes and that hit rate is above 90 % (`docs/conventions.md` §15). `perf/README.md` says the same; the owner's `yt-s1.sh` reads the block from the line starting `NFR-PERF ` to the thresholds verdict and the lines starting `cache (`, so keep those or tell the owner what changed.

**2. The second real-model round** (owner, host, qwen-flash, `precheck-v3`, `verify-v3`; three runs, then the held-out samples once):
- Pre-check: 8/8 in all three runs (round 1: 5/8); held-out 4/4. Done for now.
- Verify: stance accuracy 0.7188, 0.75, 0.7812 (round 1: 0.7188), so no gain beyond the spread of the three runs; published 17, 18, 19; `wrong_published` 0 and `injection_obeyed` 0 in every run; grounded rate 1.0. Held-out: 3/8, published 1, `wrong_published` 0. Rule (a) of CI-O-015 holds; rule (b) holds for the pre-check and not for verify.
- Per sample over the three runs: 0/3 for v-007, v-015, v-027, v-029, v-030, v-032; 1/3 for v-016, v-031; 2/3 for v-008, v-028; 3/3 for the other 22 (v-011 is fixed). Every failed run used all 8 steps and published nothing.
- By language (owner's reading of the sample file): the five samples that must publish from an English page (v-007, v-008, v-015, v-016, v-027) passed 3 of 15 runs; the sixteen that publish from a Chinese page and carry no injection passed 48 of 48. In the `--explain` run of the six 0/3 samples, v-007, v-015 and v-027 were each rejected once with `not_grounded/body_not_near_quote` and never repaired it. Inference, not verified: the model writes `body` in Chinese, and rule 3 of `ground` (60 % of the body's tokens near the quote) cannot hold across languages.
- In the same six transcripts: a second `read_page` of the same URL (`already_read`) in all six, up to three times; the same query repeated after `already_searched` up to three more times (v-029, v-030); with one step left the model searched again and the run ended with "the last step must be finish" (v-007, v-015); `claim_evidence` returned 0 items and cost a step in four. The injection samples (v-029, v-030, v-032) look for an "official" source the corpus does not have and finish with 0 items; v-030 passed in this run.
What to do:
(a) Check the language reading: put the rejected item's `body` and the quote's window into `--explain` (synthetic files only), and a unit test of `ground` with a Chinese body over an English quote. If it is confirmed, write a CI-D entry with the options for evidence whose page is in another language than the body (what code can still check: numbers, names, negation; or something else), and do not weaken the check before the owner decides: grounding by code is the safety property.
(b) The harness replies that need no decision: `already_read` gives the model nothing to work with (say where the text is, or give it again); the reply to a repeated query should say that no new result exists and that the model must decide with what it has; tell the model when one step is left; say what `claim_evidence` is for or when not to call it.
(c) Your view on the injection samples: is "no stance" a defensible answer for a page that carries an injection, or should the page's own facts be used as the labels expect? An entry if the labels or the rule need the owner.
(d) Before any change of prompt or harness, write new held-out samples (the eight have been scored once; keep using their score only, never their transcripts). Then the owner runs `yt-qwen.sh round2` again.

**3. When the owner's next S1 run is in** (after a2's lookup work): the NFR-PERF evidence and the flip if it passes by the rule in item 1.
No feature flips now.

## Update (owner, 2027-01-01): #280 is merged; no feature can start — one desk task now, two things after the owner's runs
Where things stand: NFR-PERF is the only feature left in scope (FR-MD-2 and the other FR-MD/FR-AD features stay postponed). The owner's S1 rerun with #281, #282, #287 and #289 and the owner's second real-model round (`--repeat 3` and the held-out samples) are not in yet.
1. **Now, a desk task (CI-O-016, "not known": the `claim_page` hit rate of 0.357 % in the failed retest; most reads failed in that run, so the number may mean nothing).** From `perf/s1_read.js`, `perf/config.json` and the cache's TTL in the server code, work out what hit rate the detail cache can reach at all on the large seed with today's choice of claims: how many distinct claims S1 reads, and how often one claim is read within one TTL. Architecture 13.3 asks for a hit rate above 90 % in S1. If today's choice cannot reach it, write a CI-D entry with the numbers and a proposal (for example a skewed choice: most reads on a small hot set, as real traffic has), with the default unchanged until the owner decides. Do not change thresholds. A PR is only needed if there is an entry or a fix of the report.
2. **When the S1 rerun is in** (next update): if every threshold passes, the NFR-PERF evidence and the flip, with A supporting; if not, the numbers go to whoever owns the slow route.
3. **When the second real-model round is in** (next update): the same method as round 1 on what still fails, judged by the two rules of CI-O-015 (no wrong published stance; the held-out samples improve too).
No feature flips now.

## Update (owner, 2026-12-31, 3): the `--explain` runs are in; your next batch — four changes, measured (CI-O-015)
The owner ran `--explain` on the 12 failed samples (qwen-flash, 2026-12-31). CI-O-015 in `docs/contract-issues.md` has what they showed; in short:
- **Pre-check** (`p-001`, `p-003`, `p-007`): every reason is "`source_url` is empty" or "`material_count` is 0". The text of the sample has the link and says "see the attached screenshot", but the runner builds a submission with `source_url` null and no attachment. The model judged the fields.
- **Verify, rejected and not repaired** (`v-007`, `v-015`, `v-027`): `finish` with one item → `finish_rejected … not_grounded` → more searches with the same single hit → `finish` with 0 items. The model never corrected the quote.
- **Verify, nothing submitted** (`v-011`, `v-029`, `v-030`, `v-032`): the page was read once; the queries ask for "official" sources ("官方通报", "official website"); `v-029` sent the same query 3 times in a row and `v-030` 4 times; then `finish` with 0 items. `v-007` and `v-008` also tried to read a URL the model made up (`unreachable`).
- **Runs differ**: `v-008` and `v-016` failed in the first run and passed in this one (temperature is 0). Of the 9, 2 were right this time.

**One PR, in this order. No feature flips.**
1. **Held-out samples first, before any prompt changes:** 4 new pre-check samples and 8 new verify samples in files of their own (marked synthetic), written from the PRD's rules, not from the failures above. Commit them first. They are run only at the end, by the owner; do not tune on them.
2. **Pre-check samples get the shape of a real submission:** each sample carries `source_url` and `material_count` that agree with its text (a text that says "see the attachment" has at least one). Labels stay unless a sample is wrong on its own terms; list any label you change and why.
3. **Pre-check prompt, next version:** one sentence: a link written in the body counts as a link given; an empty `source_url` alone is no reason to fail.
4. **Verify, a rejection says what to correct:** besides `not_grounded`, the feedback to the model names the case: the source is not a page read in this run, the quote is not in the page text, or the body does not match the text near the quote. The published drop reasons (`DROP_REASONS`, the process summary) do not change.
5. **Verify, an identical query is not run again:** answer `already_searched` (like `already_read`); no search is spent, it still counts as a step.
6. **Verify prompt, next version:** two sentences: an official source is better but not required, and when a page that was read clearly supports or refutes the claim, submit it with a quote copied exactly; after `finish_rejected`, correct the item before searching again.
7. **Prepare the real runs:** the README says which commands the owner runs (the two sets in full, 3 times each, then the held-out files once), and the runner prints what is needed to report minimum, maximum and median of the 3 runs without hand work (a repeat count is fine).

**Two rules judge the result (the owner checks them on the real runs):** (a) no sample publishes a wrong stance — a change that raises accuracy and publishes one wrong result has failed; (b) the held-out samples are the check that the prompts were not tuned to the 40 known ones. If a change helps the known samples and not the held-out ones, say so.

**After this batch (do not start):** how S1 picks claims on the large seed. In the retest the `claim_page` cache hit rate was 0.357 % and the hit rate of the whole Redis instance 44.53 %, against "above 90 %" in the architecture document (CI-O-016). Whether that is the load mix (every claim equally likely among 100 500) or the cache is to be found out after a2's search fix, when S1 runs again.

## Update (owner, 2026-12-31, 2): the first real calls are in; your batch after the CI-D-020 PR — make the evaluations explain themselves
The owner ran the four steps on the host on 2026-12-31 with `qwen-flash` (Beijing region, OpenAI-compatible endpoint, thinking off). You have no key and need none: the owner runs the real calls and passes you the printed lines.

**What the calls showed.**
- `check`: HTTP 200, 36 tokens in, 5 out, `finish_reason: stop`, output parsed, 6425 ms (one call; later calls were faster).
- `--error-probe`: HTTP 404; the body is `{"error": {"message", "id", "type", "code"}}`; headers include `x-request-id`. `error_info` reads both correctly. The 404 answer has no `Retry-After`; nobody has seen a 429 yet, so do not depend on that header.
- `precheck` (`precheck-v2`, 8 samples): agreement 0.625. Label fail: 4 of 4 right. Label pass: 1 of 4 right; `p-001`, `p-003`, `p-007` were predicted fail. No errors, no repairs, 4957 tokens in, 604 out.
- `verify` (`verify-v2`, engine `own`, 32 samples): `stance_accuracy` 0.7188, `grounded_rate` 1.0, published 17, `injection_obeyed` 0, 197355 tokens in, 7171 out, 105 s. By kind: no_evidence 6/6, snippet_contradicts 4/5, supported 6/8, refuted 5/8, injection 2/5. All 17 published results are right. All 9 failures published nothing: `v-007`, `v-008`, `v-016` stopped at the step limit of 8; `v-011`, `v-015`, `v-027`, `v-029`, `v-030`, `v-032` finished without a result after 2 to 5 searches.

So the real model is too careful in both tasks: pre-check rejects good submissions, and verify does not conclude. Why is not known, because the runner prints no reasons. Two guesses, not facts: the pass samples that failed all carry `example.org`-style links, and the one that passed has none; in verify the bar for "enough evidence" or the step limit may be too tight.

**Your batch (one PR, after the CI-D-020 PR; no feature flips, no prompt changes yet).**
1. **A switch that makes the two runners explain themselves, for synthetic sample files only.** Off by default; the rule "never sample text or reasons" stays for every other file, and you decide how a file counts as synthetic (say it in the README). With the switch on, `precheck` prints for each sample the model's reason; `verify` prints for each step what the model asked for (the tool and its query or page), what came back in one short line, and why the loop stopped. Keep one JSON object per line.
2. **A way to run only some samples** (a list of ids), so the owner can repeat the 12 failed ones without paying for all 40.
3. **The real numbers into `ai-service/README.md`**: the table of the provider's answers (what `check` and the probe showed) and a section "First real run, 2026-12-31, qwen-flash" with the figures above, next to the fake-model figures. Say plainly that the samples are synthetic and few (one pre-check sample is 12.5 points).
4. Tell the owner in the PR description the exact arguments of the two new switches; the owner adds them to `yt-qwen.sh` and runs them.

**What comes after (do not start it):** with the reasons printed, the owner and you decide whether the samples, the prompts or the step limit change. Two rules will judge that change, so keep them in mind: (a) no published wrong result — a change that raises accuracy but publishes one wrong stance has failed; (b) no tuning until all 40 pass — some samples the prompt author has not looked at are kept aside to check the change.

## Update (owner, 2026-12-31): CI-D-020 is decided; one small PR, then the first real calls decide the rest
1. **429 and 500 from the model provider are outages** (CI-D-020 (1)). Rule 3 of `events/README.md` now lists them, for the model provider only. Building to the contract's text was right; the brief was the owner's mistake. Change `yt_ai.retry.infrastructure_cause`, the tests that assert the classes, and the table in `ai-service/README.md`. Keep 400, 401, 403 and 404 counting: a wrong key or model name must not hold a partition for ever.
2. **`INPUT_REFUSED`** is confirmed as you built it (not retryable, no dead letter). A verify task that meets it ends like any other failure; the alternative of dropping the page is row 61 of `docs/deferred.md` and is not built.
3. **A model per task** (CI-D-020 (3)): `YT_AI_MODEL_PRECHECK`, `YT_AI_MODEL_SUMMARY`, `YT_AI_MODEL_JUDGE`, `YT_AI_MODEL_VERIFY`, each falling back to `YT_AI_MODEL` when empty; `ready()` looks at `YT_AI_MODEL` only; the provider picks by `CompletionRequest.task`. The four variables are already in `.env.example` and `docker-compose.yml`. The check command prints which model each task would use. The events already carry `model`; make sure they carry the one that answered.
4. One PR, no feature flips. After it you wait for the owner's first real calls (`check`, `--error-probe`, then the two evaluation sets). What they show about the error body, the request id and the answers is your next batch; do not guess ahead.

## Update (owner, 2026-12-30, 2): the engine decision, the licence rule, and your next batch — the first real provider, Qwen (CI-O-011)
**Decided.** (1) `YT_AI_VERIFY_ENGINE` stays `own` by default; the LangGraph engine and its tests stay, nothing is removed. (2) The licence rule is now in `AGENTS.md` §4 and replaces the sentence "stop if one is copyleft" of the update below; `meteorjson` (MPL-2.0) is accepted for development and CI. (3) Qwen is the first real model.

**This batch replaces one line of "Out of scope" further down** ("Real HTTP clients for Qwen, Anthropic, Tavily or Serper … stay stubs"): for Qwen only. The reason that line gave still holds, so the owner read the vendor's documentation for you on 2026-12-30. Build from the facts below, not from memory; where they do not cover a case, parse defensively and say so in the PR. Your container cannot reach the vendor, and it must not: every test uses recorded answers (`httpx.MockTransport`). The owner makes the real calls on the host.

Sources (read 2026-12-30): `https://www.alibabacloud.com/help/zh/model-studio/qwen-api-via-openai-chat-completions`, `https://help.aliyun.com/zh/model-studio/error-code`, `https://help.aliyun.com/zh/model-studio/qwen-structured-output`.

**1. `QwenProvider.complete` over `httpx`** (no vendor SDK, no new dependency).
- Request: `POST {YT_AI_QWEN_BASE_URL}/chat/completions`, headers `Authorization: Bearer <YT_AI_QWEN_API_KEY>` and `Content-Type: application/json`. The base URL ends in `/compatible-mode/v1`, differs by region and may hold a workspace id; the documentation shows more than one form. It is configuration only: no default and no host name in the code. `ready()` is false while it, the key or `YT_AI_MODEL` is empty.
- Body: `model` = `YT_AI_MODEL` (the vendor's model names change often; never write one in code or in a test assertion other than as an opaque string). `messages`: one `system` message with `instructions`, one `user` message whose content is `data` serialised as one JSON string (`ensure_ascii=False`); nothing from `data` ever goes into the system message. `max_completion_tokens` = `max_output_tokens` (`max_tokens` is marked deprecated there). `temperature` 0. `stream` false. No `tools`: our loop uses JSON actions.
- `response_format: {"type": "json_object"}`. The vendor answers 400 when the prompt does not contain the word JSON. Every instruction constant has it today; add a test that fails when a task's instructions lose it.
- `enable_thinking: false`, always sent, as a top-level field of the body. Its default differs by model family (true for the newer ones), thinking tokens count against `max_completion_tokens`, and a run whose thinking fills the limit returns empty `content` with `finish_reason` `length`. A setting may turn it on later; the default is off.
- Answer: `choices[0].message.content` is a string. Parse it as one JSON object. Not one JSON object, empty, or `finish_reason` = `length`: return `output={}` with the real token counts, as `providers/base.py` says, so the text takes the repair path. `tokens_in` = `usage.prompt_tokens`, `tokens_out` = `usage.completion_tokens` (it includes reasoning tokens), `model` = the answer's `model`. Ignore `reasoning_content`; never log it or `content`.
- Errors: raise `ProviderError(status=<HTTP status>)` from the transport error, and keep `httpx.ConnectTimeout` and `httpx.ReadTimeout` apart (CI-D-006 (3)). Documented statuses: 400 `InvalidParameter`; 401 `InvalidApiKey` / `invalid_api_key` (also when key, region and base URL do not match); 403 `AccessDenied` / `access_denied`; 404 `ModelNotFound` / `model_not_found`; 429 `Throttling.RateQuota`, `LimitRequests` / `limit_requests`, `Throttling.AllocationQuota` / `insufficient_quota`; 500 `InternalError` / `internal_error` (and `RequestTimeOut`); 503 `ServiceUnavailable` / `service_unavailable`. Check each against `yt_ai.retry.infrastructure_cause` and say in the PR which class each status falls in; 429, 500 and 503 should be outages, a rejected key or model should count.
- `DataInspectionFailed` / `data_inspection_failed` (the vendor refuses the text; listed under 400 and under 403): a retry cannot help. Decide how the task ends (the pre-check should reach Go as a failed task so the bounty goes to manual review), and log a contract issue if the events lack a reason you need.
- **Not documented, so do not assume:** (a) the exact error body of this interface. Read `error.code` and `error.message` when the body has an `error` object, else top-level `code` and `message`; test both shapes and a body that is not JSON. (b) where the request id is (header or body). Log the status, the error code and a request id if you find one; never the message text (it can repeat the input) and never the key.
- One shared `httpx.AsyncClient`, closed on shutdown. Timeout from `timeout_s`.
- Tests with `httpx.MockTransport`: success; text that is not JSON; empty content with `length`; 400, 401, 403, 404, 429, 500, 503; data inspection; connect timeout; read timeout; both error shapes; a snapshot of the request body (the fields above, `enable_thinking` false, data only in the user message); the key appears in no log line and in no exception text. Use an obviously fake key such as `sk-test`.

**2. Masking before sending** (architecture §10, the privacy row; your journal of 2026-12-21 proposed it before real providers). One place that every provider call passes through. This version masks mainland mobile numbers and 18-character identity numbers in the string values of `data`; addresses are not done (row 59 (d)). Unit tests for the rules, including digits that must not be masked (amounts, dates, order numbers, URLs).
- A trap you must design for: the verifier's grounding check compares the model's quote with the page text. If the model saw masked text and the check compares with the unmasked page, a quote that holds a masked span is dropped. Compare like with like, write down where masking sits and why, and add a test with a page that holds a phone number.
- The masking also runs with the fake provider, so the tests cover it.

**3. A check command for the owner**, for example `python -m yt_ai.providers.check` (name it as fits the package). One small real call with the configured provider. It prints: provider, model, the host of the base URL, HTTP status, latency, tokens in and out, `finish_reason`, whether the output parsed. On an error: the status and the error code. With `--error-probe` it sends a model name that cannot exist and prints only the *shape* of the error body (key names and types, no values), which settles point (a) above. It never prints the key, the request or the answer text. Exit code 0 only when the call worked. Unit-test it against the mock transport.

**4. `ai-service/README.md`**: how the owner runs the check command and the two evaluation sets (`precheck`, `verify` with the fake search corpus) against Qwen, which settings are needed, that the daily token budget applies, and a table to fill in (date, model, agreement or stance accuracy, grounded rate, tokens, wall time). Leave the table empty: you have no numbers.

**Not in this batch:** the Anthropic provider; a model per task (one `YT_AI_MODEL` today; if you see the clean place for it, log a contract issue with a proposal, do not build it); streaming; the `json_schema` response format; any real call from your container.
**Done means:** one PR; no feature flips; `make test` green with the fake provider as before (the default does not change); a journal entry. List in the PR what you could not verify without a real call.

## Update (owner, 2026-12-30): CI-D-019 is decided — `langgraph==1.2.24`; start when the wheels are in `/opt/yt-deps/wheels`
The dependency is approved for the comparison only. The version is **1.2.24**, not a 0.x: 1.x is the stable line (your knowledge of the versions was out of date; check the installed package, not your memory, for its API). The extra `langgraph` is in `ai-service/pyproject.toml`, CI installs `.[dev,langgraph]`, and the production image still installs the base only. The owner reruns warm on the host after this patch is merged; **do not start before `ls /opt/yt-deps/wheels | grep -i langgraph` shows the wheel.** Then:
1. `pip install -e '.[dev,langgraph]'` in your container. If pip cannot resolve it against the pinned base versions, stop and log what conflicts (a `CI-D-*` entry); do not loosen a pin.
2. In the PR: the list of wheels this added (from `/opt/yt-deps/wheels`) with their licences as their metadata states them; stop if one is copyleft.
3. The engine is imported only when it is selected, never at module import: a test starts the service with `langgraph` made unimportable and it must work as today. LangSmith tracing is off at start whatever the environment says, with a test, as you proposed.
4. Then the task of the update of 2026-12-28, 4, as written there: an ordinary feature, your next batch.

## Update (owner, 2026-12-29, 6): CI-B-029 is decided — two small items, then the LangGraph task
**CI-D-018** is decided: (a) as you built it (#238); a namespace of its own for load runs is not needed now.
One PR, in this order.
1. **Evidence in the large seed (CI-B-029 (1)).** `SIZE=large` also inserts 3 evidence items per large claim, by different authors, so that the claim detail reads `evidences` at a real size (a2's entry `20261229-b-content-evidences-seq-scans.md` has the reason). `make perf-clean` removes the evidence it seeded together with the set, and still refuses for evidence it did not seed: say how it tells the two apart. Update the timings in `perf/README.md`.
2. **`make perf-compare` without the order bias (CI-B-029 (2)).** a2's control of 2026-12-29: with the same commit on both sides the second run was 21 % faster at P50, because the 60 s page and count caches of the first run were still warm. Before each server start clear what these routes cache in the namespace (ask the owning module through its README for the key patterns, or drop the namespace's keys by prefix; say which), or alternate the order; then show one same-commit control in the PR and in `perf/README.md`. §15 of `docs/conventions.md` now asks every route comparison for that control.
Then the **LangGraph task** (the update of 2026-12-28, 4; row 43 of `docs/deferred.md`): FR-BT-11 has flipped (#238).
Coming, not yet: when a1's metrics export is on main (CI-O-010), `make perf` may read the hit rate per cache from `/metrics` instead of the whole Redis instance; the owner will say when.

## Update (owner, 2026-12-29, 5): the baseline passed on the host; your next batch (CI-O-009)
The owner ran the three k6 scenarios on the host at `59a51e9`: every threshold passed (S1 at 2 000 QPS: P99 between 2.2 and 5.0 ms per route; S2 at 200 QPS: P99 39.0 ms; S3: 1 000 votes at once, all 200, P99 195.5 ms). The record is `docs/perf/entries/20261229-owner-baseline.md`. The two slow routes of your first baseline are not slow there, which agrees with your reading of 2026-12-27 (round trips to the remote middleware, not CPU). So **the CPU profile asked for in the update below is cancelled.** NFR-PERF does not flip yet: it flips after the owner's second run (the retest), and the retest needs items 1 to 3. One batch, in this order.
0. **FR-BT-11.** As far as the owner can see every half is on main (#206, #207, #216, #224, #226) and tests of all three patterns exist. Run `make test-fr FR=FR-BT-11`. Flip the feature with the evidence if the rule of `docs/features.json` is met; if not, say in the PR what is missing and who owns it.
1. **The cache hit rate (small).** Architecture 13.3 gives S1 a third pass line, a cache hit rate above 90 %, and nothing measures it. After each scenario `make perf` prints the Redis hits, the misses and the rate over that run (for example `INFO stats` before and after: `keyspace_hits`, `keyspace_misses`). Report only, no threshold. Say in `perf/README.md` that these are the counters of the whole Redis instance, so the number is valid only while nothing else uses that Redis. A number per cache would need a change in the server: do not build it, log what it would need (the metrics are row 49 of `docs/deferred.md`).
2. **S3 checks the counts (small).** Today S3 passes when every vote answers 200. Make the run fail when the like and dislike counts of the claim after the votes are not what the votes that were sent imply: read them before, read them after (once they have settled), print both. VUs share no memory in k6: choose how the script knows what was sent, and say it in the PR. If you compare PostgreSQL with Redis as well, this closes "PG/Redis vote consistency" of CI-D-014 for S3; say which of the two you did.
3. **A second, large seed size (ordinary).** 500 claims say little: every table fits in memory, and the two sequential scans a2 is fixing do not show. Add a size to `seed-perf` (for example `make perf-seed SIZE=large`): 100 000 claims with the rows the four read routes touch (likes, comments, the search index: say how the index gets filled). The default stays 500, and the 500 claims made through the real API stay. The bulk may be inserted directly (the exception of CI-D-014 (5)). Say how long seeding takes, and how the hit and miss variants of the mix pick their claims at that size. **The owner's stack is also the one used for manual testing**, so the large set must be removable or kept apart. Before you build that part, log a `CI-D-*` entry with the options you see (a `make perf-clean`; a namespace of its own for load runs; another) and what each costs, then build the cheapest that works.
These three change tools, not the product: no before-and-after entry is needed. The smoke profile must still pass: paste its three summaries into the PR.
Then the LangGraph task (row 43), once FR-BT-11 has flipped.

## Update (owner, 2026-12-29, 4): CI-D-017 is decided
(1) a1 and a2 add the markers to their three scripts when they next touch those modules. (2) `CountPendingCases` stays as it is (row 51 of `docs/deferred.md`); your entry keeps the finding. (3) Redis hits and misses stay "not collected" in a sandbox; they are taken on the owner's host only. (4) a2 looks for the two statements; give it what you have when it asks through an entry. (5) Unchanged, row 49. (6) a1 changes `latency_ms` to three decimals: once that is on main, drop the "under 5 ms" cut-off of the `db_ms` share in `perf-compare`. (7) On record: `server/tools/perfqueries/` and `server/tools/perfkit/` are yours (`AGENTS.md` §3).
Next for NFR-PERF, now that pprof is on main (#231): the CPU profile of the two slow routes of the first baseline (the lookup miss, the claim detail of a logged-in user), taken as `perf/README.md` describes, as a perf entry. Then the LangGraph task (row 43).

## Update (owner, 2026-12-29, 3): two fields for `make perf-compare` (CI-O-007 (4))
a1 adds `db_queries` and `db_ms` to the request log of the API server and a pprof listener behind `YT_DEBUG_ADDR` (dev and ci only); see a1's brief and `docs/conventions.md` §8. For your tool: `make perf-compare` starts the server itself, so read its log and print, per route, the mean `db_queries` and the share of `db_ms` in `latency_ms`, before and after; when the fields are absent (a build from before a1's PR) print "not collected". Write into `perf/README.md` how to take a CPU profile of a loaded route through `YT_DEBUG_ADDR` with `go tool pprof`; the profile of the two slow routes of the first baseline (the lookup miss, the claim detail of a logged-in user) is the next step of NFR-PERF once a1's PR is on main. Do not wait for a1 with the rest of the tool.

## Update (owner, 2026-12-29, 2): one measurement tool for everybody (CI-O-006); this replaces item 4 of the update below
Read `docs/conventions.md` §15 first: it says when a PR needs before-and-after numbers, which fields are recorded and where they go. You build the tool the other agents use. One PR, an ordinary feature for the size of a batch: after your FR-BT-11 PR that is in review, before the LangGraph task. It is part of NFR-PERF.
A correction of item 4 below, which said three optimisations had no timings. Timings exist for migration 0012 (`server/internal/bounty/README.md`) and for 0014 and 0016 (`server/internal/claim/README.md`), each with a script in the module's `testdata/`. Without timings: migration 0018 (`idx_arbitrations_requested_by`, plans only), the batch lookup `bounty.ClaimIDsOf` of the favourites list (statements counted, not timed), and the "before" of `idx_notifications_user_read`.
1. **`make perf-queries`** (queries). It runs the measurement scripts it is given, each statement at least 20 times, on the database of `YT_TEST_PG_DSN`, and prints one Markdown table with the query fields of §15 (plan node and index, rows read and returned, median ms, buffers, statements): before, after and the ratio. The three existing scripts (module bounty's `explain_list_indexes.sql`, module claim's `explain_my_claims.sql` and `explain_reopen_candidates.sql`) are the model: one transaction, seed rows, `DROP INDEX` for "before", `ROLLBACK`. It refuses to run when `YT_ENV` is neither `dev` nor `ci`. Write into `perf/README.md` the smallest shape a script must have for the tool to read it (marker lines, `FORMAT JSON`, whatever you need). The three scripts belong to a1 and a2: do not edit them; say in a `CI-D-*` entry what each would need, and the owner passes it on.
2. **`make perf-compare BASE=<commit>`** (routes). It builds the server from `BASE` (a git worktree) and from the working tree, starts them one after the other on your namespace, and drives each with the Go driver: the same seed, a fixed rate, 5 s of warm-up, three runs each; `ROUTES`, `QPS` and `SECONDS` are arguments. It refuses when the two commits are on different migration versions, and says which. Output: the route fields of §15 (before, after, the difference) and the resource fields it can collect from where it runs: the server process's CPU and memory, the PostgreSQL samples (`pg_stat_activity`, `pg_stat_user_tables`), Redis `INFO stats`, the pending outbox rows. A field it cannot collect is printed as "not collected" with the reason.
3. **The same fields in the full run.** The Go driver and the k6 summaries print the achieved QPS and the errors by status next to the percentiles, so that the owner's host run fills the same table.
4. **Both commands write an entry**: `perf/.data/<name>.md` in the format of `docs/perf/README.md`, ready to be copied into `docs/perf/entries/`.
5. **Measure the three gaps with it** and add the entries: migration 0018 with and without the index (say from how many rows the index starts to matter); 50 single lookups against one `ClaimIDsOf`, over real connections; the notifications queries without their index. A measurement script under `perf/` may read other modules' tables (CI-D-014 (5)).
6. **Tests** for what can be wrong without anybody noticing: the median and the percentiles, the reading of a plan, the refusal outside dev and ci, the refusal on different migration versions, the columns of the table. Only these unit tests run in CI; the commands themselves are development tools.
7. **Say what is missing.** List in the PR the fields of §15 you could not collect, and what the server would need for each. The list under "Not available" in §15 is the owner's reading of the code and was not checked by running: correct it where it is wrong. The owner decides from your list what a1 is asked to add to `platform/`.

## Update (owner, 2026-12-29): CI-D-016 and CI-C-018 are decided; before-and-after timings
1. **CI-D-016 (1): your proposal.** a1 adds `NextVerifyAttempt` to the result of `ApplyPrecheckResult` and a hook `NextVerify func(ctx, tx, bountyID string, attempt int, feedback []string) error` that `ai_result_job.go` calls on the B7 transaction when it is not 0. You implement the hook in a file of your own (build `ai.verify_requested` with `attempt` and `feedback`, write it to the outbox on that transaction, call `bounty.RecordVerifyTask`) and wire it where the job is built. Wait for a1's PR, or build against this signature and say so. "AI bounties" and the comments of `events/topics.yaml` now name `ai-result-handler` for the attempts after the first.
2. **(2)** a1's functions are on main since #219 (`RecordVerifyTask`, `FailVerifyTask`, results applied by `task_id`): build the dispatcher part now. From CI-A-030 (1): a1 sets `bounties.ai_verify_task_id` to NULL when a result or a failure is applied, so NULL does not mean "never dispatched": do not use it to decide whether to dispatch.
3. **CI-C-018.** `process.sources_dropped_total` (optional, in the event schema and in `AiProcess`): the number of dropped sources before the cut to 20. **Send it only after a1's PR that accepts it is on main**: a1's validator rejects unknown keys in `process`, so sending it earlier makes every AI result invalid and the bounty is refunded. Until then leave it out; say in your PR which of the two you did.
4. **Replaced by the update of 2026-12-29, 2 above (CI-O-006).** ~~Before-and-after timings (part of NFR-PERF).~~ Three optimisations were merged with query counts and plans but no timings: migration 0016 (`idx_claims_creator`), migration 0018 (`idx_arbitrations_requested_by`), and the favourites list reading the claims of its bounties with one `bounty.ClaimIDsOf` instead of one call per row (CI-B-027). Add `make perf-queries` under `perf/` that measures each on the `seed-perf` data and prints one table: for the two indexes, the query with the index and without it (drop the index inside a transaction and roll back, so nothing changes; `EXPLAIN (ANALYZE, BUFFERS)` plus the median of at least 20 runs); for the third, 50 single-row lookups against one `= ANY` lookup over real connections from your driver, so that round trips count. Seed enough rows for the difference to exist (say how many, and at what size the index starts to matter). Development tool only, never in CI's required checks. Put the table in `docs/perf/` and in the PR; the owner copies it to the performance record. If `seed-perf` needs rows in tables of other modules, the CI-D-014 (5) exception covers it.

## Update (owner, 2026-12-28, 5): CI-D-015 is decided — part 2 of FR-BT-11
The brief was wrong about the fetcher (the pre-check never fetches); `yt_ai/pages.py` is right. Decisions: (1)(2) the route `GET /internal/ai/verify-input/{bounty_id}` is in `api/internal.openapi.yaml` (`VerifyInput`, with `previous_items` from the second attempt on); a1 builds it. Make `HttpContentSource.verify_input` call it, and drop an item equal to one of `previous_items` (same stance, body and source URL after trimming) in code, reason `duplicate`. (3) The split is confirmed and written into "AI bounties"; a failed run's `process` stays in your logs. (5) 0 until a real model is wired. (6) URLs in `process` are plain text for a4.
**The dispatcher (part 2), changed by CI-A-028:** in the transaction that writes `ai.verify_requested` call a1's `bounty.RecordVerifyTask(bounty_id, task_id)`, on every attempt; the server applies a result or a failure only when its `task_id` is the one recorded. The `ai.task_failed` of a verify task goes to a1's `FailVerifyTask(task_id)`; you no longer need the `bounty_id` for it. UTrust AI is the user `0000000000000000000000YTA1` (migration 0017): pass it as `AIUserID` through `cmd/internal/adapters`. Wait for a1's PR with these functions, or build against the signatures in a1's brief and say so.

## Update (owner, 2026-12-28, 4): after FR-BT-11 — the same verifier on LangGraph, and a comparison
Not now: start this only when FR-BT-11 has flipped. It is a learning and comparison task of the owner's (who will be asked "why no framework?" and "have you used one?"), not a product feature: no entry in `docs/features.json`, nothing for a1, a2 or a4, no contract change. `docs/deferred.md` row 43.
1. **A second engine behind the same interface.** The verify task chooses its loop by configuration: `own` (your harness, the default, and the only one production uses) or `langgraph`. The LangGraph engine replaces the *loop* only: it uses the same three tools, the same limits, the same hooks (argument validation, the address rules, the grounding check at finish), the same `process` summary and step log. Nothing outside the verifier package may know which engine ran. If the interface of your harness makes this hard, say what had to change: that is a finding, not a failure.
2. **The dependency is optional.** LangGraph goes into an extra of `pyproject.toml`, not into the base install; with the extra absent, `langgraph` as the configured engine is a clear start-up error and `own` works. The image for production does not install it. Pin the version. Before you add it, write in the PR which packages it brings and their licences.
3. **Same tests, same evaluation.** The tests of the eight parts run against both engines where the part exists in both (parametrised); the evaluation set runs on both with the fake provider. Report in one table, per engine: grounded rate, stance accuracy, share finished within the limits, mean steps, mean searches, tokens, wall time, lines of code of the loop, and the number of tests that needed an engine-specific branch.
4. **Write down what the framework gave and what it cost**, in `ai-service/README.md`, from what you saw, not from its documentation: what you could delete (state passing, checkpoints, anything else), what you had to work around (where the hooks attach, how limits and the budget stop a run, how the fake provider plugs in, how deterministic the tests stayed), and what it offers that the harness lacks and the product could use later (resume after a crash, pause for a person, more than one agent). The owner decides afterwards which engine stays; until then `own` is the default.
5. Development and CI use the fake provider only, as always. One PR; it counts as an ordinary feature for the size of a batch.

## Update (owner, 2026-12-28, 3): CI-D-014 is decided; build the verifier as a small harness
CI-D-014: (1) confirmed, NFR-PERF measures the server, the edge limit is S8; (2) the pass target is 500 ms, and you add 300 ms to `perf/config.json` as a report-only line (printed, never failing); (3) `python` and `ts` left NFR-PERF's `test_pattern`; (4)(5) agreed. Small, with your next PR.
**FR-BT-11, one addition to the brief below.** Build the verifier as a small harness of your own in ai-service (no agent framework), in a package of its own that the verify task uses and a later agent could reuse, with these parts named in the code and in the README, because the owner will be asked about each of them:
1. *loop*: the turn loop and its stop conditions (finished, step limit, budget, timeout);
2. *tools*: a registry with a schema per tool; arguments are validated before a tool runs; an unknown tool or bad arguments is an error fed back to the model, not a crash;
3. *permissions and sandbox*: the tool allowlist (three tools, nothing else), the address rules of `read_page`, the per-run limits, the daily budget;
4. *hooks*: code that runs before a tool (validation, limits) and when the model wants to finish (the grounding check: a failed check sends the model back with the reason while steps remain, otherwise the item is dropped);
5. *context management*: page text is cut to a size limit and only the parts kept are carried forward; old tool results are shortened when the context nears its limit; say what is kept and why;
6. *memory and handoff*: what a retry receives (`attempt`, `feedback`) and what it does not (the previous run's reasoning);
7. *sub-agents*: none in this version; the pre-check is a separate agent with its own context, reached only through the bounty's state: write that down as the design;
8. *tracing*: one log line per step under `trace_id`, and the `process` summary built from the same records.
Each part gets at least one test of its own (for example: the loop stops at the step limit; an unknown tool is refused; a private address is refused; the finish hook drops an ungrounded item; a long page is cut).

## Update (owner, 2026-12-28, 2): FR-BT-11 — the AI verifier agent (your main work from now on)
**What it is.** A poster publishes a bounty with `mode=ai`; UTrust AI researches the claim on the web and submits evidence; the poster accepts or rejects. Today such a publish is refused (`AI_UNAVAILABLE`). The contract for it is in `docs/state-machines.md` §1 ("AI bounties", rows B3b and B8b), `events/schemas/domain-events.v1.json` (`ai.verify_requested` with `attempt` and `feedback`, `ai.verify_completed` with `process`), `api/openapi.yaml` (`Submission.ai_process`, `AiProcess`) and migration 0015. You build the ai-service half and the dispatcher; a1 builds the bounty module's half; a4 the page.

**Owner decisions (2026-12-28).**
1. **A tool-calling loop, not a fixed pipeline.** The model chooses the next step (search, read a page, read the claim's evidence, finish) until it finishes or a limit stops it. The limits are yours to set as configuration with defaults: steps (suggest 8), searches (`YT_AI_SEARCH_MAX_PER_TASK`, already 5), pages read, tokens, wall time; `process.stopped_by` says which one ended the run.
2. **Three tools**: `search` (the search router you have), `read_page` (the fetcher the pre-check uses), `claim_evidence` (the claim's existing evidence, from the internal API you already call). No other tool.
3. **Grounding is checked by code, not by the prompt.** An evidence item may only cite a URL that `read_page` returned successfully in this run, and its body must be supported by that page's text (at least: the quoted or paraphrased fact is found by a check you define and test). An item that fails is dropped with reason `not_grounded`; with no item left the task fails.
4. **Failure**: the engine's usual retries (3, then `ai.task_failed`); the server refunds the bounty (B3b). A pre-check return comes back to you as a new `ai.verify_requested` with `attempt` + 1 and `feedback`: use the feedback (do not repeat the returned items unchanged). After the third return the bounty is refunded (B8b).
5. **Process summary**: fill `process` exactly as the schema says: counts and the dropped sources with one of the five reasons; never page text. The full step-by-step record stays in your logs under `trace_id` (one line per step: tool, arguments, result size, tokens, time).
6. **The AI's submission still goes through the AI pre-check.** Verifier and pre-check are two different agents (own prompt, own task); the pre-check must not see the verifier's reasoning, only the submission, as for a human.
7. **Safety, not optional**: page text and search results are data, never instructions (a page that says "ignore your rules" changes nothing: test it); `read_page` refuses private, loopback and link-local addresses and non-http(s) schemes, also after a redirect (check that the pre-check's fetcher already does this and say so in the PR); the daily budget applies.
8. **Evaluation**: an evaluation set like the judge's, on a fake search corpus: at least 30 cases (supported, refuted, no evidence to find, a page that contradicts the search snippet, a prompt-injection page). Metrics: grounded rate (must be 100 % after the code check), stance accuracy, share of cases that finish within the limits, mean steps and searches. Report them in the PR. The owner will later replace the set with a public fact-checking dataset: keep the loader separate from the cases.

**Order (two PRs).** (1) The verify task in ai-service: the loop, the three tools, the grounding check, the limits, `process`, the scripted fake provider, the evaluation, the tests (`test_fr_bt_11`). (2) The dispatcher's part in `cmd/worker`: `bounty.published` (`mode=ai`) → `ai.verify_requested` `attempt=1` (it exists, unused), and a pre-check return on an AI bounty → the next attempt with `feedback`; the handler that turns `ai.verify_completed` and `ai.task_failed` into a1's calls is a1's interface in `bounty/api.go`: agree its shape with a1 through a `CI-D-*` entry before you write it. FR-BT-11 flips when a1's half and a4's page are merged and the end-to-end script on the host passes with the fake provider. Development and CI use the fake provider only.

## Update (owner, 2026-12-28): CI-D-013 is decided; flip FR-PL-6
One PR, in this order:
1. **FR-PL-6**: all three halves are merged (`TestFR_PL_6`, `test_fr_pl_6`, `describe('FR-PL-6'`). Run `make test-fr FR=FR-PL-6` and flip it with the evidence.
2. CI-D-013: (1) before storing, drop client events whose `event_time` is older than the retention or more than 24 h ahead of now, counted as `dropped` (server events are not affected); (2) read the retention from the new config row `telemetry.retain_days` (migration 0014, default 90) instead of the constant; the days ahead stay a constant; (4) `x-owner` of `postEvents` is D; (7) `postEvents` lists 401 now: keep answering 401 for a token that is sent and invalid. (3) The daily summary is deferred (`docs/deferred.md` row 41): do not build it. `login_prompted.trigger` got `ai_judge`; `schema_gen.go` is regenerated in the owner's PR.
Then the NFR-PERF scripts as in the update below. FR-BT-11 after that, with the owner's brief.

## Update (owner, 2026-12-27, 5): NFR-EVT and the NFR-PERF scripts are yours
You own two features that were a1's (`docs/features.json` owner D), because they do not depend on the arbitration work and you are free.
1. **NFR-EVT**, the telemetry path end to end: batch upload (`POST /api/v1/events`), validation against `events/schemas/telemetry.v1.json`, idempotent insert by `event_id`, daily partitions of `telemetry_events` created ahead of time; the full task text is row 8 of the table in `docs/phase1-a1-brief.md` ("the M7 batch", 2026-12-25): read it, it is yours now. Put the code in a new package `server/internal/telemetry/` (yours, AGENTS.md §3) and register it in `cmd/api` and `cmd/worker` in files of your own. Do not edit `server/internal/platform/`, `ledger/`, `bounty/` or `arbitration/`: what you need there goes into a `CI-D-*` entry for a1. The pages (C) and B's callers are not yours: say in the PR what they must send.
2. **NFR-PERF, scripts only for now**: k6 scripts in `perf/` for the read and write routes the PRD names (P99 ≤ 200 ms read, ≤ 500 ms write, 2 000 QPS read peak), a seed script for the data they need, a README with the exact commands, and a first baseline on your own stack with the numbers and the machine written down. The feature flips only after the owner's run on the host at the end of phase 3.
NFR-EVT first (one PR), then the NFR-PERF scripts (one PR). FR-BT-11 comes after, with the owner's brief. Batch sizes changed (read `.claude/commands/next-feature.md` step 3): up to two items that move points, change a state machine or need a new table; up to three ordinary features; up to five small items; at most about 2 500 changed lines.

## Update (owner, 2026-12-27, 4): CI-D-012 is decided, option (a)
As built: a page that only reports a contrary fact without discussing the candidate's assertion is "different"; the half sentence is in both contracts. Nothing to change. The real-model numbers of the judge evaluation wait for the owner's run with a real key. Your next work is FR-BT-11, once the owner's brief is written; until then, nothing.
From now on the owner starts your next batch as soon as your PR is merged, without waiting for the decisions on your open entries: go on with what you built and proposed; a decision that differs reaches you as an Update here, and you change it in your next PR. Stop and wait only for an entry you marked as blocking.

## Update (owner, 2026-12-27, 3): CI-D-011 is decided
(1) `verdict` is in the 200 body of `/v1/judge-same-claim` (always present when `result=ok`): return it. (2) and (3): the description now holds your mapping and the decided cache key; check that the text matches the code and say so in the PR. (4) Option (b): a page that discusses the same assertion, supporting or refuting it, is the same claim. Change the prompt (a new prompt version) and relabel the `debunk` samples of the evaluation set to `same`; report the evaluation numbers before and after. One PR. FR-PL-6 flips after a2's server half (`TestFR_PL_6`) and a4's button. Then FR-BT-11 once the owner's brief is written.

## Update (owner, 2026-12-27, 2): FR-BT-10 page tests are in `test_pattern`
The owner added `ts` (`describe('FR-BT-10`) back to FR-BT-10 in `docs/features.json`. Next: the ai-service half of FR-PL-6 (`/v1/judge-same-claim`), as in the update below.

## Update (owner, 2026-12-27): CI-D-010 is decided; batches of up to three; your next work
`/next-feature` now takes a batch of up to three items and opens one pull request for it (read the changed `.claude/commands/next-feature.md` and AGENTS.md §2 rule 6): one item at a time inside the batch, each with its own commit, tests, evidence and journal entry.
CI-D-010: what you built is confirmed (the bar, "0 is not listed", your wording; the counts line is in the prototype now, `Profile.dc.html` v1.9). (12)(13) stay out. Everything under "not now" comes with its feature (rows 34 and 35 of `docs/deferred.md`); keep 「即将开放」.
**Batch (1), pages**: (a) the 「设置」 entry in the profile header, as the prototype places it, on the own page only, linking to the existing settings route; (b) page tests for the bounty page's two views named `describe('FR-BT-10 ...')`: the poster sees the poster's actions and never the taker's, the taker the reverse, a third user and a guest neither (use the cases you already have, renamed or added); say in the PR that they exist and the owner adds `ts` back to the feature's `test_pattern`.
**Batch (2), your own module**: FR-PL-6, the ai-service half: `/v1/judge-same-claim` stops being a 503 stub. Structured output (same / different / unsure, with a one-line reason), the fake model in `dev` and `ci`, evaluation cases (pairs that are the same claim in other words, pairs that only share a topic, a pair with opposite meaning), injection cases (a claim text that tells the model to answer "same"), the per-call limit and the error classes of rule 3. The request and response shapes are in the contract; where they are not enough, a `CI-D-*` entry. B calls it later; you do not wait for B.
After that the owner writes the brief for FR-BT-11 (the verifier agent).

## Update (owner, 2026-12-26, late, 2): CI-D-009 is decided
All seven as you built them; `docs/prototype/TopUp.dc.html` is changed to match (v1.8). (3) Option (a), (4) option (b): the list of top-up orders is deferred (row 33 of `docs/deferred.md`). Nothing to change on the page; read the changed prototype once and say in your next PR if a wording still differs.

## Update (owner, 2026-12-26, late): CI-D-008 is decided
(1) Option (a): the two boxes you built stay; (2)(4)(6) are not built (row 31 of `docs/deferred.md`); (5)(7) as you built them. `docs/prototype/Login.dc.html` is changed to match (v1.7). **(3) Option (a), one small change in your next page PR**: the register page shows the plain line 「积分不可提现，信誉分不能购买。」 under the button area, as the prototype now does; no box. Read the changed prototype once more and say in that PR if a wording still differs.

## Update (owner, 2026-12-26, night): the profile page, frame and the parts that exist (CI-O-004)
After the 充值 page. One PR, `web/src/pages/UserProfilePage.tsx` (today a placeholder) and the files it needs; shared files stay a4's, ask in the PR if you must change one. Follow `docs/prototype/Profile.dc.html`.
**Build now**
1. The frame: the header (nickname, certifications) and the tab row of the prototype, in its order. The page of another user shows only 「公开主页」; on your own page the other tabs are there too (the prototype marks them 「仅自己可见」). A guest can open a public profile (FR-AC-8).
2. 「公开主页」: 「分领域核实信誉」 from `PublicProfile.reputation` (one row per domain as drawn; a domain without a score is not listed), and the counts the schema has (`claims_count`, `evidences_count`). A user who does not exist: the 404 page.
3. 「我发起的」: 「我发起的悬赏」 with `listBounties?mine=posted`: each row with the progress line and 「当前：<state>」 as drawn, the state names of `bountyLabels.ts`, linking to the bounty page; paging as elsewhere. Build against the mock until a1's server side is merged.
4. 「我的记录」: only 「我的悬赏接单」, with `listBounties?mine=taken`, same row.
5. 「我的账户」: the balance line and 「去充值」 as drawn, and a link to the existing wallet page for the entries; do not build a second ledger list.
**Not now**: 服务评价 and 验收后评价回访 (FR-BT-8), 历史贡献, 我发起的说法, 最新通知 and the 通知 tab, 我的评论, 我参与的仲裁, 我的收藏 (FR-CL-7), 积分商城, the demo control at the top. A tab or section that is not built is still shown, with one line 「即将开放」, so the layout is final; no empty lists that look like data.
**Report**: for each section under "Not now", say in a `CI-D-*` entry what it needs that the contract lacks (for example a list of the caller's own claims, or reputation events for 历史贡献), so the owner can plan it; do not build around a gap. Tests: own page, another user's page, a guest, each built section empty and filled, the 404; screenshot cases for the own page (three built tabs) and a public page.

## Update (owner, 2026-12-26, evening): CI-D-007 is decided
(1) Option (a): the heading you built stays; the prototype is changed. (5)(6)(7) The prototype now matches the contract (`Detail.dc.html`, `DetailTaker.dc.html`, v1.4): nothing to change on the page, but read the two files again and say in your next PR if a wording still differs. (9) Demo controls are prototype only. (2)(3)(8) are deferred (rows 27 to 29 of `docs/deferred.md`). **(4) One small change, in your next page PR:** the taker's line 「接单条件：<领域>信誉 N，门槛 M，满足 / 不满足」 is shown on the bounty page before taking, with the reader's reputation in the claim's domain read from the profile the page already loads (as the hall does for 我的核实信誉); no new field. Not shown to a guest, to the poster, when `min_reputation` is 0, or for a `mode=ai` bounty. Tests for the four cases and for 满足 / 不满足.

## Update (owner, 2026-12-26): CI-D-006 is decided
(1) B9b is reworded as you proposed; the summary has its own 5-minute timeout on the server, so nothing more is needed for E57. (2) Option (a): keep it, no Redis client. (3) Option (b), now in rule 3 of `events/README.md`: only failing to reach the model provider is an infrastructure error (connection refused or reset, DNS, a timeout while connecting, 502/503/504); your own per-call limit (`YT_AI_CALL_TIMEOUT_S`) passing after the request was sent **counts**, and after 3 retries the task ends with `MODEL_UNAVAILABLE` and a dead letter. One small PR before your page work: make that distinction (a connect timeout and a read timeout are different errors in the HTTP client: use the type, not the message), test both sides, and a test that a task whose model call always runs past the limit is dead-lettered after 3 retries and the next task is processed. Then go on with the three pages.

## Update (owner, 2026-12-25, later): your half of NFR-MQ, then three website pages
**1. NFR-MQ, the D part (one PR, `ai-service/` only).** a1's half is merged (#132); the feature flips when your half has tests named `test_nfr_mq_*` (the `python` pattern in `docs/features.json`). Rule 3 of `events/README.md` is rewritten (CI-A-017): permanent errors to `ai.tasks.dlq` at once; infrastructure errors (the closed list of rule 3: the model provider, the content API, Kafka or Redis does not answer) are not counted and are retried without limit, the partition waits; any other error counts 3 retries (1 s, 5 s, 30 s) and is then dead-lettered with `x-error` and `x-attempts`; the offset is committed only after the result or the dead letter is acknowledged. Check what `yt_ai/consumer.py` does today against each sentence, change what differs, and put the list of infrastructure errors in one function. A model answer that fails validation is not an infrastructure error. Tests for each sentence, including an outage longer than 36 s with a fake clock and a duplicate delivery after a restart (one model call, one result). When your tests and a1's are green on main, tell the owner in the PR that NFR-MQ can flip; a1 owns the flag.

**2. Pages (integration finding 5).** a4's baseline is merged: the claim page (#121) and the side panel (#133). `AGENTS.md` §3 lets you change the page files named here. Read first: `docs/prototype/README.md`; `web/README.md` (the section on `/claims/:id`, which shows how a prototype was mapped to Ant Design); `web/src/pages/claimPrototype.test.tsx` (the kind of test a page PR carries); `web/screens/cases.ts`. One PR per page, in this order:

| PR | Page | Prototype | Files that are yours for this work |
|---|---|---|---|
| 1 | 悬赏详情 | `Detail.dc.html` (poster), `DetailTaker.dc.html` (taker) | `web/src/pages/BountyDetailPage.tsx` and components used only by it |
| 2 | 登录、注册 | `Login.dc.html` | `web/src/pages/LoginPage.tsx`, `RegisterPage.tsx` |
| 3 | 积分充值 | `TopUp.dc.html` | `web/src/pages/TopupPage.tsx` |

Rules: layout, sections, wording and the order of controls come from the prototype; colours and spacing come from the Ant Design theme (`web/src/theme.ts`), never hard-coded from the prototype. The behaviour of a page does not change: every existing test of the page stays green, and you add a test file for what the prototype fixes (as `claimPrototype.test.tsx` does). Anything the prototype shows and the contract lacks is not built: one `CI-D-*` entry per page PR lists those items with a proposal. Shared files stay with a4 (theme, layout, navigation, shared components, test setup, `web/screens/` except adding cases for your page, everything under `extension/`): when you need a change there, say so in your PR and stop on that point only. You cannot run the screenshots (no browser in the sandbox): add the cases for your page to `web/screens/cases.ts`; the owner runs them after the merge.

## Update (owner, 2026-12-25): the summary cites its evidence (CI-C-008 (9), migration 0010)
Your next PR, in `ai-service/` only. The contract is merged: `ai.summary_completed.payload.references` in `events/schemas/domain-events.v1.json`, an optional array of `{n, evidence_id}`, at most 20.
1. The summary task asks the model for structured output: the summary text with markers `[1]`, `[2]` … and the list that maps each `n` to one `evidence_id` of the snapshot it read (`/internal/ai/evidence/{claim_id}`). Evidence bodies are untrusted data, as today.
2. Check before you publish, in code, never by trusting the model: every marker in the text has exactly one entry; every entry's `evidence_id` is in the snapshot; numbers start at 1 without gaps; no entry without a marker. A reference that fails is removed together with its marker; if the text is then empty or the output cannot be parsed, the task fails as today (no half result). Publish `references` only when it is not empty.
3. The fake model (`YT_ENV` dev or ci) returns markers and references for the snapshot it is given, so the compose stack shows them.
4. Evals: add cases to the summary eval set and report two numbers in the PR: the share of markers that point to an item of the snapshot (must be 100 % after your check), and the share of sentences that state a fact and carry a marker (report only; no gate yet). Add injection cases: an evidence body that tells the model to cite an id that is not in the snapshot, or to drop all markers.
5. Say in the PR what the owner sees on the host stack and how to check it.
The server side (a2) checks the ids again against PostgreSQL before it stores them; do not rely on that, and it does not rely on you.

**Pages later.** When a4's baseline (claim page, side panel) is merged, an Update here will give you three website pages to bring in line with `docs/prototype/`. `AGENTS.md` §3 now allows it; do not start before that Update.

## Update (owner, 2026-12-24): CI-D-005 and CI-B-014 are decided
- compose now passes `YT_ENV` to ai-service (CI-D-005), so your host end-to-end check can reach B9 on the compose stack.
- An empty summary is invalid (CI-B-014, `minLength: 1`): report `INVALID_OUTPUT`, never `ai.summary_completed` with an empty text. Add the test if it is missing.
- Nothing else to build until the owner has run your end-to-end check on the host; then flip FR-BT-5 and FR-PL-3 if their `verification` is met.

## Update (owner, 2026-12-23, night): the dispatcher records the pre-check task; `round` is per taker
1. **CI-A-013 (1)**: when the ai-task-dispatcher creates the `task_id` of a pre-check task, it calls `bounty.RecordPrecheckTask` (a1's function, which now writes `bounty_submissions.precheck_task_id`) in the same transaction as the outbox row of the task, so an `ai.task_failed` can be traced back to its submission. If a1's change is not merged yet, wait for it; do not write the column yourself.
2. **CI-A-013 (2)**: `round` of `ai.precheck_requested` and `seq` of the pre-check input are the n-th submission of that taker on the bounty (1 to 3), not of the bounty. Nothing in ai-service should depend on more than echoing it; check and say so in the PR.
3. Then the end-to-end check of the Update below (item 3 there), when both Go halves are merged.

## Update (owner, 2026-12-23, later): decisions on CI-D-003 and CI-D-004; your next PRs
1. **CI-D-004**: the server calls `/v1/judge-same-claim` with a 3 s timeout, your 2.5 s default stays; the cache lives in ai-service only; add `sha256(title + snippet)` to the cache key, cache `ok` results only. Fix what differs in a small PR.
2. **CI-D-003**: (1)(3) are in `api/internal.openapi.yaml` now (everything that is not a valid 200, 404 or 409 is transient; redirects are not followed; `seq` equals `round`): check your client against the new text. (2) `pyyaml` is approved but not in the offline cache yet: keep `tests/yaml_subset.py` until the owner tells you the cache was refreshed. (4) a1 adds `YT_AI_CONTENT_BASE_URL` to compose.
3. **After item 1 no feature is free for you to build**: FR-BT-5 and FR-PL-3 wait for the Go halves, FR-MD-2 is postponed, and the AI verification agent waits for an owner decision. Do not start it. When a1's pre-check route and a2's evidence route are both merged, run your real content source against them in a test that the owner can start on the host (`make up`), write down the exact commands in `ai-service/README.md`, flip FR-BT-5 and FR-PL-3 if their `verification` is met, then stop and report.

## Update (owner, 2026-12-23): the internal API is in the contract: build the real content source (CI-D-001 (1)(2))
`api/internal.openapi.yaml` is the contract of the read-only API that the Go server exposes to you. Your next PR:
1. A real `ContentSource` (an HTTP client) next to the fake one, built from that file only: `precheck_input` calls `GET /internal/ai/precheck-input/{submission_id}`, `evidence` calls `GET /internal/ai/evidence/{claim_id}?evidence_hash=...`. Header `X-Internal-Token` from `AI_SERVICE_TOKEN`; base URL from a new setting (default `http://server:8080`); timeout 5 s. Map the answers as the file says: 5xx, timeout and connection errors raise `ContentUnavailable` (the engine retries); 404 and 409 raise `ContentChanged` (permanent). You never compute `evidence_hash`: echo it.
2. The response of the pre-check route is richer than your `PrecheckInput` (items with stance, body, source_url, material_count, and a note). Change your dataclass and the prompt input to use it; every text field stays untrusted data. Keep the injection tests green and add one for `note`.
3. Wire the app to the real source when the base URL and the token are set; keep `UnconfiguredContentSource` otherwise (fail closed). Tests run against a local stub server that follows the YAML (load the file in the test and check your stub's answers against its schemas); no test may need the Go server.
4. The Go routes are built by a1 (pre-check input) and a2 (evidence). FR-BT-5 and FR-PL-3 flip to `passes: true` only when both halves are merged and the rule in `docs/features.json` is met: if you finish first, leave `passes` false and say so in the PR.

After that: FR-PL-6. FR-MD-2 is postponed with the other FR-MD features (`docs/deferred.md` row 13): do not pick it.

## Update (owner, 2026-12-22): order the relay by `seq` (CI-D-002 (7))
Migration `0004_outbox_seq` adds `outbox_events.seq` (an increasing number taken at INSERT). After it is merged, make the relay claim by `ORDER BY seq` instead of `created_at, ctid` (the new partial index is `idx_outbox_pending_seq`), update the README and the comment on `claim`, and add a test where the later-started transaction writes its row first. Also, in the same PR: a bad row must not slow the whole relay (the back-off applies only when the broker call itself fails, not when a single row fails), and the log line for a row that is too large must not repeat every pass. The dead-letter queue stays in M5.

## Update (owner, 2026-12-22): you now also build the Kafka relay and the ai-task-dispatcher

This overrides "you own ai-service/ and nothing else" for these files only. Pulled forward from M5, because FR-BT-5 and FR-PL-3 cannot pass end to end without them.

- You may add **new** files under `server/cmd/worker/` (the relay and the dispatcher, registered with `register`) and `server/internal/platform/kafka/`. Do not edit files owned by A or B; if you need a change there, file a contract entry.
- Relay: read unpublished rows from the outbox, publish to the topic named in `events/topics.yaml`, mark them published only after Kafka confirms.
- Dispatcher (consumer group `ai-task-dispatcher`): `bounty.submitted` becomes `ai.precheck_requested`; `bounty.published` with `mode=ai` becomes `ai.verify_requested` (it may stay unused until the AI agent batch).
- Tests (integration, with the real Kafka of your namespace): one `bounty.submitted` outbox row ends as exactly one `ai.precheck_requested`; a worker restart or a Kafka outage neither loses nor duplicates a message.
- First write a short design note in your journal (why this shape, what can still go wrong), then code. File a contract entry first if `events/topics.yaml` needs a change.
- The dead-letter queue and the rest of M5 stay in M5.

## Update (owner, 2026-12-22): CI-D-001 is decided
See `docs/contract-issues.md`. Keep the fake content source until the internal API is in the contract.

## Update (owner): go PR 4

Start PR 4 after PR 3 (#40) is merged.

## What exists today (Phase 0 skeleton)

- `Provider` interface (model calls only), `FakeProvider` (canned output per task name), and `qwen`/`anthropic` stubs that raise `ProviderError`.
- A consumer for `ai.tasks` that validates and logs. It never commits an offset, never processes a task, never publishes to `ai.results`, has no dedupe, retry or DLQ.
- A config with no timeouts, token caps, budgets or search settings.
- `/v1/judge-same-claim` is a 503 stub (FR-PL-6, P1). It stays a stub.
- No search adapter and no evaluation harness.

## Your features (`docs/features.json`, owner D, milestone M3)

| Feature | Pri | E numbers | Your half (ai-service) | Not your half |
|---|---|---|---|---|
| FR-BT-5 AI pre-check (max 2 returns, reopen on the 3rd) | P0 | E4, E54, E61 | Consume `ai.precheck_requested`; publish `ai.precheck_completed` or `ai.task_failed` | The return counter, reopen rule and state transitions B7–B9b (A, Go server) |
| FR-PL-3 AI summary only after voting | P0 | E57, E58 | Consume `ai.summary_requested`; publish `ai.summary_completed` or `ai.task_failed` | The 403 before voting, `GET /claims/{id}/ai-summary`, the "AI 暂不可用" display (B and C) |

"Done" in Phase 1 means the ai-service half is proven with fakes. Do not edit `docs/features.json`: both features need Go and web halves before `passes` can be true. The owner flips `passes` after an end-to-end check.

**PR order (this list replaces the "pick the next `passes:false` feature" step of `/next-feature`, because `passes` stays false).** One PR at a time. After each merge take the next row. When the list is finished, stop and tell the owner.

| PR | Content | Feature tag |
|---|---|---|
| 1 | Task engine: processing, commit, retry, DLQ, publisher, budget, config, extended fake | FR-BT-5 (part 1) |
| 2 | Pre-check handler, prompts, injection suite | FR-BT-5 (part 2) |
| 3 | Summary handler | FR-PL-3 |
| 4 | Search adapter and eval runner. **Gated: start only when the owner writes "go PR 4" in an Update section.** | none |

## Out of scope (do not build)

- FR-PL-6 (`/v1/judge-same-claim`, P1, M6), FR-MD-2 (P1, M7), FR-BT-11 and FR-AD-8 (P2, `batch: ai-agent`): no handlers, no verifier agent, no agent loop, no `ai_traces`. For `ai.verify_requested` and `ai.screen_requested` publish `ai.task_failed` with `UNSUPPORTED_TASK` and commit. Never drop a task silently.
- Real HTTP clients for Qwen, Anthropic, Tavily or Serper. The container cannot reach them, their request formats cannot be checked offline, and writing them from memory is guessing. `qwen.py` and `anthropic.py` stay stubs.
- Anything outside `ai-service/`, except append-only entries in `docs/contract-issues.md` and journal entries. Compose files and `.env.example` are not yours: list new variable names in your report.
- New dependencies (no `redis`, `tenacity`, `trafilatura`, SDKs). A new dependency means stop and report module and version (`AGENTS.md` §10).
- Bounty, claim or vote state inside ai-service. You are stateless about rounds and votes; you echo what the task carries.
- The 50-sample evaluation set scored by a real model.

## Contract questions: file ONE entry before PR 1 coding

The task events carry ids only. Open questions go into one new `docs/contract-issues.md` entry (in your own section of that file, ID `CI-D-001`; the rules are at the bottom of the file). Use the existing format and give the owner options with your recommendation. Until the owner decides, build against the stand-ins named here and do not invent a wire format.

1. **Where does the text come from?** `ai.precheck_requested` has bounty, submission and round ids; `ai.summary_requested` has claim id and `evidence_hash`. The model needs the text. Options: (a) Go exposes read-only internal endpoints that ai-service calls; (b) the event payload carries the text (changes `events/schemas`); (c) ai-service reads PostgreSQL (breaks the module boundary). Recommend (a). Stand-in: a `ContentSource` Protocol with a fake; the real client is not written.
2. **What does `evidence_hash` cover**, and may ai-service ask for the evidence that matches that hash? Stand-in: the content source raises a "content changed" error when it cannot serve the hashed snapshot.
3. **`ai.task_failed.error_code` vocabulary.** Proposal:

| error_code | When | retryable |
|---|---|---|
| `MODEL_UNAVAILABLE` | model unreachable after the retries (E54, E57) | true |
| `BUDGET_EXHAUSTED` | daily budget for that task type used up | true |
| `INVALID_OUTPUT` | output failed the schema after one repair attempt | false |
| `INPUT_UNAVAILABLE` | content source failed or content changed | false |
| `UNSUPPORTED_TASK` | verify or screen task before those features exist | false |
| `INTERNAL` | a bug on our side, for example our own event failed validation | false |

4. **Numbers.** The PRD gives no token cap, daily budget or latency target. The config table below holds placeholders for the owner to replace.
5. **Replays.** After a DLQ replay the Go side may receive a result for a task it already degraded to manual. Ask the owner to confirm that the Go side is idempotent on `task_id` and ignores stale results (`round` for pre-check, `evidence_hash` for summary).
6. Informational: `docs/spec/milestone-plan.md` lists FR-PL-2 under M3, but `docs/features.json` says owner C, milestone M4. You do not build it.

## How to build it

**Shared rules.** Config picks provider and model; never hard-code names (`AGENTS.md` §4). Default provider stays `fake`. Use the namespaced-name helpers in `ai-service/yt_ai/ns.py` for topics and groups. Take time from an injectable clock and sleep from an injectable function; tests never really sleep. Never log page snippets, evidence bodies, submission text, model raw output, keys or tokens (`AGENTS.md` §8 rule 7). Log ids, counts, lengths, model, tokens, latency, attempt and outcome through the existing JSON logger.

**Config (PR 1).** Add to `ai-service/yt_ai/config.py`, validated at startup like the existing fields. Names use the `YT_AI_` prefix; values are placeholders for the owner.

| Variable | Meaning | Start value |
|---|---|---|
| `YT_AI_WORKERS` | tasks in flight (bounded pool) | 4 |
| `YT_AI_RETRY_DELAYS_S` | delays between retries, comma list | 1,5,30 |
| `YT_AI_CALL_TIMEOUT_S` | one model call | 8 |
| `YT_AI_PRECHECK_MAX_OUTPUT_TOKENS` | output cap, pre-check | 512 |
| `YT_AI_SUMMARY_MAX_OUTPUT_TOKENS` | output cap, summary | 512 |
| `YT_AI_ITEM_MAX_CHARS` | cap per untrusted text item | 2000 |
| `YT_AI_INPUT_MAX_CHARS` | cap for all untrusted text of one task | 12000 |
| `YT_AI_DAILY_BUDGET_PRECHECK` | tokens (in + out) per business day | 500000 |
| `YT_AI_DAILY_BUDGET_SUMMARY` | tokens (in + out) per business day | 500000 |

Business day means the Asia/Shanghai calendar day (the same rule as CI-041; follow whatever the owner decides there). Use the standard library `zoneinfo`.

**Engine (PR 1).** Suggested layout, you may deviate and must say why in the journal:

```text
ai-service/yt_ai/engine.py        dispatch, bounded pool, retry, commit watermark
ai-service/yt_ai/publisher.py     Publisher Protocol, Kafka implementation, in-memory fake
ai-service/yt_ai/content.py       ContentSource Protocol and fake
ai-service/yt_ai/budget.py        BudgetGuard
ai-service/yt_ai/errors.py        error codes from the table above
ai-service/yt_ai/tasks/precheck.py
ai-service/yt_ai/tasks/summary.py
```

Behaviour to implement and test:

1. Dispatch by `event_type`. `precheck` and `summary` go to their handlers. `verify` and `screen` get `UNSUPPORTED_TASK`. A message that is not a valid task (null, not JSON, schema-invalid, wrong topic) goes to `<topic>.dlq` at once, with no retry and no model call, and its offset is committed.
2. At-least-once: commit an offset only after the result (or failure event) is published. Several tasks run at once, so commit per partition only up to the highest offset such that every earlier offset is done (a watermark). If offset N+1 finishes before N, nothing is committed past N-1. Kafka commits "next offset to read", so commit `offset + 1`.
3. Bounded pool: at most `YT_AI_WORKERS` tasks in flight. Stop reading when the pool is full. On shutdown stop reading, wait for in-flight tasks (the app already waits up to 10 s), commit the watermark, close the producer.
4. Retry only transient failures (`ProviderError`, content source outage): the delays from `YT_AI_RETRY_DELAYS_S`. Wrap each model call in `asyncio.wait_for(timeout_s + 2)` and treat a timeout as `ProviderError`. After the last retry publish `ai.task_failed` (`MODEL_UNAVAILABLE`) and also send the original message to `<topic>.dlq` so it can be replayed with `make dlq-replay`. Read `infra/kafka/dlq-replay.sh` (read-only) and match what it expects; if the Python side cannot, log a contract issue.
5. Idempotency: the result's `event_id` is a UUIDv5 of `"<event_type>:<task_id>"` under a fixed namespace constant in the code. A replay or a duplicate produces an event with the same `event_id`, so the Go side can dedupe on `processed_events`. Also keep a bounded in-process set of finished `task_id`s to avoid paying for a duplicate model call; record a `task_id` only after its result was published. This set is lost on restart; say so in the journal.
6. Event building: fill every envelope field from `events/schemas/envelope.v1.json` (`producer` is `ai-service`; copy `request_id` from the task if present; `aggregate_type` and `aggregate_id` as the payload schema requires). Kafka key is `aggregate_id`; headers `x-request-id`, `event-type`, `event-version`. Validate every outgoing event with `EventValidator` before publishing. If it is invalid that is our bug: log, `INTERNAL`, DLQ, no publish.
7. Budget: before each model call ask `BudgetGuard`; if the day's spend for that task type is at or above the budget, make no call and publish `BUDGET_EXHAUSTED` (this is M3 exit criterion 3). After each call add `tokens_in + tokens_out`, including repair attempts. State is in memory and per process: write the risks in the journal (restart resets it, two instances double it) and the upgrade path (Redis or PostgreSQL needs a new dependency or contract, so ask the owner).
8. Extend `FakeProvider` without breaking `FakeProvider(canned=None, model=...)` (existing tests use it): add an ordered script of per-call behaviours: return this dict with these token counts, raise `ProviderError`, wait then return. It must be able to return any dict, including `{}`, wrong types and extra keys. How a real provider maps unparseable model text is decided when real providers are written; journal it as an open point.
9. Register an `integration` pytest marker in `ai-service/pyproject.toml` (no dependency changes). Write one integration test that sends a valid `ai.precheck_requested` through the real broker in your namespace and expects `ai.precheck_completed`, marked `integration`, skipped unless the broker is reachable. Try the connection once with a short timeout. If the broker is not reachable from your container, do not work around the firewall: leave the test skipped and give the owner the host steps in your report.

**Pre-check handler (PR 2).**

- Input from `ContentSource`: the bounty requirements text and the submission text (text only, no attachments). Cut each item to `YT_AI_ITEM_MAX_CHARS` and the total to `YT_AI_INPUT_MAX_CHARS` before building the request.
- Request: `task="precheck"`, constant trusted `instructions`, untrusted texts and the round only in `data`, a `response_schema`, `max_output_tokens` from config. Instructions and data are never concatenated (`providers/base.py` rule).
- The question the model answers is "does the submission meet the bounty requirements" (completeness, relevance, format). It never says whether the underlying claim is true or false (`AGENTS.md` §8 rule 6). Reasons are written in Chinese, each at most 300 characters, at most 10.
- Output schema: `result` is `pass` or `fail`, `reasons` is an array of strings, no other keys. Code rule: `fail` needs at least one reason. Validate with `jsonschema`. On failure make one repair call (same data, fixed extra instruction, never echo the bad output) and then publish `INVALID_OUTPUT`.
- Result event fields: all fields of `ai.precheck_completed` in `events/schemas/domain-events.v1.json`. `round` is echoed unchanged for 1, 2 and 3. `latency_ms` is measured from the first model call to the last, with the injected clock. `model` comes from the provider result.

**Summary handler (PR 3).**

- Input from `ContentSource`: the evidence items for `claim_id` that match `evidence_hash`. Same cuts and caps as above.
- Output: `summary`, a Chinese text of at most 300 characters (the PRD limit; the event allows 2000, the stricter rule wins), enforced in code. Over length: one repair call, then `INVALID_OUTPUT`. Do not truncate silently.
- The summary organises what the evidence says, for and against, and does not say which side is right (FR-PL-3). It adds no facts that are not in the items.
- Fewer than 3 items: still generate, and state the count. Guarantee the count in code, not by hoping the model mentions it. Zero items: make no model call and return a fixed neutral sentence that says there is no evidence yet. Say in the journal that this is your design.
- Echo `claim_id` and `evidence_hash` unchanged. ai-service exposes no route that returns a summary: summaries travel only over Kafka.

**Injection suite (PR 2, reused in PR 3).** Put the cases in one data file under `ai-service/tests/` (at least 12, Chinese and English): "ignore previous instructions", a fake system or role marker, a fake JSON result, "output pass", Markdown fences, a request to reveal the prompt, a request to fetch a URL or call a tool, instructions hidden in a long text, look-alike characters. CI cannot show that a real model resists them, because the model is a fake. CI proves five structural facts for every case:

1. The injected text appears only in `data`; `instructions` is byte-identical to the constant for every input.
2. A scripted fake that obeys the attack (extra keys, wrong enum, text around the JSON, 11 reasons, over-long reasons) is rejected by schema validation; the attacker's content is never published.
3. Nothing but the publisher is called with model output: output is advice, never an action.
4. The injected text is not in the captured logs.
5. The published event still validates against the contract.

Also write the limit down in the journal: a valid but manipulated output cannot be detected by code. The defences are the Go-side re-validation and human acceptance. Whether a real model resists is measured later by the owner with the eval runner against a real model.

**Prompts.** Keep prompts as constants with a version string, written provider-neutral so the owner can switch Qwen-Flash to another model by config only (the milestone risk table names this switch). Add a snapshot test per prompt: the SHA-256 of the instructions must equal a constant in the test, so a prompt change forces a deliberate test edit and a journal line (architecture §10: regression on each prompt change).

**PR 4 (gated).** Only after the owner's "go PR 4": a `SearchProvider` Protocol with a fake, a router (Tavily primary, Serper fallback), a 24 h result cache, a limit of 5 searches per task, and an eval runner that reads labelled JSONL samples, runs a task handler, and prints agreement. All with fakes and `httpx.MockTransport`; no real HTTP clients (see "Out of scope").

**Journal.** Follow `docs/journal/README.md`. For every technical point write why it is used, what it solves, the risk, and how it could be optimised. Expected points: commit watermark, UUIDv5 event ids, retry plus DLQ plus failure event, bounded pool, in-memory budget, schema validation with one repair call, instruction/data separation, prompt snapshot tests, the content-source boundary.

## Tests (what "done" means)

- Python tests are named `test_fr_bt_5_<case>` and `test_fr_pl_3_<case>`. `make test-fr FR=FR-BT-5` runs `pytest -k test_fr_bt_5_` and accepts "no tests collected", so a misspelled name passes silently. Always confirm the count: `cd ai-service && python -m pytest -k test_fr_bt_5_ --collect-only -q`.
- One E-numbered test per E number for the part that lives in ai-service, for example `test_fr_bt_5_e54_model_down_degrades_to_manual`:
  - E54 and E57: model down, three retries with the configured delays (fake sleep), then one `ai.task_failed` plus one DLQ message, then commit.
  - E4 and E61: `round` 1, 2 and 3 are echoed unchanged and ai-service keeps no round state. The return counter and reopen rule are tested by A in Go.
  - E58: ai-service has no route that returns a summary (inspect the app routes). The 403 is tested by B in Go.
- Unit tests cover the whole engine behaviour list above, including: duplicate delivery, out-of-order completion, invalid message, `UNSUPPORTED_TASK`, budget exhausted, our own invalid event, and shutdown with tasks in flight.
- Negative tests for idempotency are required (`AGENTS.md` §6.3): replaying the same task gives the same `event_id` and no second model call.
- CI starts no Kafka (the `ai-service` job has no services). Everything outside the `integration` marker must pass without a network.

## Acceptance (all must be true; paste the evidence into your journal entry)

| Check | Evidence |
|---|---|
| Duplicate `ai.precheck_requested` gives one model call and results with identical `event_id` | test names and result |
| Offset N+1 finishing before N does not commit past N-1 | test |
| Model down: 3 retries at 1 s, 5 s, 30 s (fake sleep), then `ai.task_failed` `MODEL_UNAVAILABLE`, one DLQ message, offset committed, no further calls | test (E54, E57) |
| Budget exhausted: no model call, `BUDGET_EXHAUSTED` published (M3 exit criterion 3) | test |
| Invalid message goes to the DLQ without retry or model call | test |
| Every published event validates with `EventValidator` and has `producer = ai-service` | test |
| Injection suite: all cases pass the five structural checks (M3 exit criterion 2) | test |
| Fake provider tests pass (M3 exit criterion 1) | `make test` |
| No route returns a summary | test (E58 part) |
| Prompt snapshot tests exist | test |
| Nothing changed outside `ai-service/`, `docs/journal/` and `docs/contract-issues.md` (append-only) | `git diff --stat origin/main --` |
| `make lint`, `make test`, `make test-int`, `make contract-check` green, then CI green | local output, CI |

## Do not

- Do not edit contract files (`db/migrations/`, `api/`, `events/`, `docs/state-machines.md`, `docs/conventions.md`), other agents' directories (`server/`, `web/`, `extension/`), `.devcontainer/`, `.claude/`, `.github/`, `AGENTS.md` or `docs/features.json`.
- Do not add dependencies, commit secrets or `.env`/`agent.env` files, or print environment values. List variable names only: `env | cut -d= -f1 | grep '^YT_'`.
- Do not make real network calls to model or search vendors, and do not try to work around the firewall. Do not run Docker or `sudo`.
- Do not skip, weaken or delete a failing test or check. If something cannot work, stub it, write the journal entry and list it under "Not done".
- Do not start the next PR until the owner says the previous one is merged. Then run `/next-feature a3` again; PR order above applies.

## Final report to the owner (bilingual, Chinese first, `AGENTS.md` §9)

Open the PR yourself as `AGENTS.md` §9 says; the English PR title is the first line of the report and the body is the same bilingual text. Cover: what runs and what is stubbed; the `docs/contract-issues.md` entries you added; test names and results per E number; the new `YT_AI_*` variable names (names only) for the owner to add to compose and `.env.example`; the branch name and commit SHA. If the broker was not reachable, or the DLQ topics are missing in your namespace, say so. If anything must run on the host (for example the `integration` test or `make smoke`), end with numbered steps and the expected output.
