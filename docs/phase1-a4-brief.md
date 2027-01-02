# Phase 1 agent brief: C (website and browser extension, milestone M4)

You are agent C (clone `a4`, branch `agent/c-frontend`). You own `web/` and `extension/` and nothing else
(`AGENTS.md` §3). Read `AGENTS.md` first, then this brief, then the specs named below. If this brief and a spec
disagree, the spec wins; report it.

Read before you write code (read-only): `docs/spec/prd-v1.4.md` (§3, §13, FR-AC-8 and the FR of the current PR),
`docs/conventions.md` (errors, auth, URL normalisation), `api/openapi.yaml`, `web/README.md`, `extension/README.md`.
The clickable prototype linked from the PRD is not reachable from the sandbox: build from the PRD text.

## Update (owner, 2027-01-03): the plan to finish — every admin page now, against the mock server
The owner's plan of 2027-01-03: finish the twelve features in scope in about three batches (70/72; FR-AD-8 and FR-AD-10 stay postponed), with FR-BT-12 drafted alongside and built right after. Two rules change for this: a batch may hold four or five features when they are alike (lists with one or two actions); and pages are built against the mock server without waiting for the server. Everything else stands: tests first, one PR per coherent piece, a contract issue where the contract is silent.
Do not wait for a1's sign-in or a2's routes: the admin contract is on main (contract 50), so build the pages against the mock server now, in this order, two or three PRs:
1. The admin shell and sign-in of the update of 2027-01-02 (3), with `ACCOUNT_FROZEN` and the wallet notice.
2. Tickets (FR-AD-1, FR-AD-2, with FR-MD-4 and FR-MD-5 on the admin side): the list with filters, claim, batch claim and transfer, escalate, release, the detail with the AI pre-screen block (draw it from `AdminTicket.ai_screening` when present; its shape is CI-O-018 (5) and the contract patch brings it), resolve with the basis (E20: the basis may not copy the AI suggestion; show the server's refusal), view reporter behind a confirm.
3. Ledger and parameters (FR-AD-6, FR-AD-7): reconcile, adjust with the threshold explained, accounts, freezes and lift, approvals; parameters with `editable`, the confirm dialog (old value, new value, takes effect within about 30 s), the reason, versions and rollback.
4. Content, arbitrations, users, audit (FR-AD-3, FR-AD-4, FR-AD-5, FR-AD-9): lists with their one or two actions.
Menus and buttons follow the roles of `adminMe`. These are A's and B's features: you flip nothing; say in each report which page serves which feature and what the mock could not show. The items of the update of 2027-01-02 (4) (the moderation centre layout, two report entries, the 「其他」 rule) and the report spec come after item 2.

## Update (owner, 2027-01-02, 4): CI-C-021 is decided; the prototype has the moderation centre now (v1.13) — follow it, and add two report entries
Decisions: the prototype follows the contract (done, `Report.dc.html` v1.13); the detail is optional and required only for 「其他」 (the contract will say so); the AI pre-screen is never shown to a reporter; `TicketView` will get optional `stage_at` and `merged`; your entries on evidence and opinions stay as built.
After the items of the update below:
1. `docs/prototype/Moderation.dc.html` is in the repository now (it was in the design all along). Lay 审核中心 out as it draws: four tabs (我的工单, 联系审核团队, 提交申诉, 申请仲裁), the ticket list with a detail pane (five stages, 当前, the times, the result, 申诉 where `can_appeal`). Show `stage_at` and the merged line only when the server sends them. 「对我的处理」 depends on a2's proposal: draw what `listMyTickets` returns today.
2. Report entries on the bounty page and on a user's profile (`target_type` `bounty` and `user`), as the ones on the claim page.
3. On the report page: when the category is 「其他」, ask for at least 10 characters before sending (the server will refuse it once the contract patch is in).
4. (Changed 2027-01-03.) The owner's v1.14 edit of `Rules.dc.html` broke `rules.test.tsx` on main and is withdrawn by contract 53: the file is back to its earlier text, nothing to do on the rules page. If your branch is red on that test, merge main.

## Update (owner, 2027-01-02, 3): #310 is merged; contract 50 (admin sign-in, roles, adjustments, freezes, parameters) is in — the admin sign-in pages, the frozen-account notice, and a spec for reports
CI-C-021 has nine points and the owner has not decided them yet (the prototype against the contract, `ai_screening`, report entries on the bounty page and the profile); nothing in this update depends on them.
1. Admin console, against the mock server: the two sign-in steps (`adminLogin`, then `adminVerify2fa` with the code and the 「信任这台设备」 choice; 403 `UNTRUSTED_DEVICE` explained), `adminRefresh` and `adminLogout`, and the menu built from `AdminTokenPair.admin` / `adminMe` roles. Cookie mode with the header `X-YT-Client: web`; the refresh token never reaches script. The prototype has no admin screens: use the layout of what is in `web/src/pages/admin` today and say so in the report.
2. `ACCOUNT_FROZEN` (new in contract 50): when `createBounty`, `tipEvidence` or `createShopOrder` answers it, show the contract's message where the page shows its other refusals; on the wallet page show a notice when `Wallet.frozen_by_reconcile` is true. Tests for the three flows and the notice.
3. A Playwright spec for reports against the real server, now that FR-MD-1 and FR-MD-3 are on main: report a claim from its page, see the ticket under 「我的工单」, report it again as a second user and see one ticket. Put the host steps in `web/README.md` as for the other specs.
The other admin pages (parameters, approvals, adjustments and freezes, tickets) come after a1's PR 2 and the owner's decisions; do not start them.

## Update (owner, 2027-01-02, 2): #304 is merged; the five specs passed together on the host; B's report and moderation features are restored — their pages now
Facts from the host: `yt-e2e.sh` at 16:25 on 2027-01-02, main after #304: 6 passed (42.3 s), the first full pass of the five specs since #301.
Owner decision of 2027-01-02: the eleven postponed features of B are back in scope (deferred row 13), and a2 builds the user side first. This is your next work and comes before item 3 of the update below; the admin pages still wait for the admin contract.
One batch, against the mock server, pages as in `docs/prototype/` where it has them:
1. FR-MD-1: the report entry on the claim page and the report page (`createReport`).
2. FR-MD-3 and FR-MD-6: the moderation centre — my tickets and their progress (`listMyTickets`), contact the moderators (`contactModerators`).
3. FR-MD-5: the appeal entry and its form (`createAppeal`).
These are B's features with C supporting: you flip nothing. Say in the report which page belongs to which feature, so a2's flip can cite it. Where the prototype and the contract disagree, build to the contract and write a `CI-C-*` entry. No e2e spec in this batch: it comes when a2's PR 1 is on main.
4. A small item from the owner's own use of the site (2027-01-02). On an AI bounty (`mode=ai`) whose result the poster rejected, the page says 「你已驳回验收，等待接单人回应」 and 「现在轮到接单人」, and nothing happens. UTrust AI neither accepts the result nor requests arbitration (`docs/state-machines.md`, AI bounties, CI-024): the no-reply scan refunds the bounty when the 48 h pass. For `mode=ai` in the state `rejected`, tell the poster that: UTrust AI does not reply, and the points come back automatically, with the time if the answer carries it. Copy only, with a test; the rule does not change (whether an AI bounty should be refunded at once is an open owner question).

## Update (owner, 2027-01-02): #301 is merged; CI-B-036 and CI-A-038 are decided — the extension's message, then the admin pages when the contract is in
Host: `claim.spec.ts` alone passed on 2027-01-02 01:46 (7.2 s; the slowest API request of that run took 0.046 s), so the failure of 23:44 did not repeat and no slow request was seen. The five specs together have not been rerun since #301; the owner does that next and sends what `describePage` prints if a step fails.
1. **CI-B-036 (1)**: `LookupResponse.similar_unavailable` (optional boolean) is in the contract. When it is true the side panel shows the exact matches as usual and, in place of the related claims, that related claims are not available right now and to try again; it does not show "nothing found, start a verification" for that reason alone. The website's create-claim page, if it uses the same answer, follows. Unit tests for both.
2. **CI-A-038**: the admin pages have no prototype; build them with the default admin layout of Ant Design (a sider with the menu from `adminMe.menus`, a header, a content area) and do not wait for a design. Do not start before the owner's next patch puts the admin contract into `api/openapi.yaml`; then you may work against the mock server before a1's PRs are merged. Pages, in a1's order: the two-step sign-in, the navigation, the parameters (list, the confirmation with old and new value and "takes effect within about 30 s", the version drawer, rollback), then the ledger pages (reconcile, adjust, approvals, freezes).
No feature flips.

## Update (owner, 2027-01-01, 2): #284 and #288 are merged; one batch of three items — the gateway answered 429 to script chunks (the route gate turns the browser cache off), and CI-C-020 is decided
If the owner already pasted items 1 to 3 into your window and you built them, skip what is done and say so.

Host facts (bounty.spec.ts alone, one worker; both runs on the helper of #278, the owner's clone was not yet on #284/#288):
- 14:10: the same failure at `bounty.spec.ts:99`. The gateway's 4xx/5xx of those 27 s: `GET /assets/useBreakpoint-*.js` 429, `GET /assets/index-*.js` 429, `GET /api/v1/me` 429, `GET /api/v1/claims/<id>/ai-summary` 503.
- 16:16: the same step, this time `support.ts:261` (neither `user-entry` nor `guest-entry`: the app did not start). Requests of that run at the gateway: 230 under `/assets/`, 53 under `/api/`.
- Static files and the API share `yt_ip` (1200 r/min, burst 100, per address; `infra/nginx/nginx.conf`). A 429 on a script chunk means the page, or a part of it, never renders.

Inference, not proved on the host: `support.ts` calls `page.route` for the refresh gate (#278), and Playwright's documentation of `page.route` says "Enabling routing disables http cache", so every load and reload downloads every chunk again; a few loads close together pass the burst. `bounty.spec.ts` passed on the host on 2026-12-31 18:11, before #278, and has failed at this step in all four runs since.
1. **Remove the route-based gate** (and anything else that routes) from the e2e helpers, so that the browser cache works as it does for a user. #285 is merged: the server accepts a refresh token again within 10 s after a refresh first used it (CI-O-014), which is the race the gate protected against. Keep `describePage` and `expectOnPage`; collect the refresh statuses with `page.on('response')`. If a case remains that the grace time does not cover, say which and keep the gate only there. Check the inference where you can without a browser: where playwright-core turns the cache off when a route exists, and how many files under `/assets/` one cold load of the built site fetches (entry plus the bounty page).
2. **`describePage` lists failed requests that are not API calls** too (a script or a style that answered >= 400 or failed): that is what happened here and the message could not show it.
3. **CI-C-020 is decided, as you proposed** (`docs/conventions.md` §4): a page that already shows data keeps it when a refetch fails and shows the error bar above the title (the server's `message`, a retry); the whole-page error box only for a first read with no data; 404 still replaces the page. The two detail pages first, then check the list pages; `refetchError.test.tsx` changes with it. The same rule in the extension's side panel if it has the same pattern (say what you found). `docs/prototype/` is not changed.
4. The gateway's limits are not changed in this batch. Unit tests cannot cover item 1; say so in the PR. The owner reruns on the host and counts the requests under `/assets/` again.

After this batch, without waiting for a new brief: (a) in `web/README.md`, the host steps of the three later specs (arbitration, telemetry, extension) as one numbered list the owner's script can follow, with what each needs and how long it takes; (b) a pass over the unit tests that mock `fetch` for pages with a write followed by a refetch, for the new rule. No feature flips.

## Update (owner, 2027-01-01): #278 is merged; two host runs failed 2 of 6 — make a failure say what the page showed
Two host runs of the five original specs on main with #278 (one worker):
- 01:48, started right after merges (the services may have been rebuilding): `bounty.spec.ts:99` (`rating-theirs` not found after `reloadSignedIn(page)` returned), and `shop-certification.spec.ts`, step "用户登录" (`support.ts:261`, `expect(settled)`: neither `user-entry` nor `guest-entry` within 5 s).
- 02:18, services idle for 30 minutes: `bounty.spec.ts:99` again, the same step; and `claim.spec.ts:48` (after `like.click()` the button named 喜欢 in `like-column` was not found for 5 s).

The cause is not known. The output says which element was missing, not what the page showed instead. What the code says (read, not verified on the host): `BountyDetailPage` and `ClaimDetailPage` return `QueryError` for the whole page when the detail query is in error; `VotePanel` keeps `busy` until `await qc.invalidateQueries(detailKey)` ends. So a failed or slow read of the detail would explain both, and nothing in the output can confirm or rule it out.
1. One helper in `support.ts` that describes the page: URL, user or guest header (or neither), whether `query-error` is visible and its text, the gate's log, and the failed API responses of the page (collect `response` with status >= 400 and `requestfailed`: method, path with ids replaced, status). Use it as the message of the waits that can fail this way: `support.ts:261` and `:269` (no message today), and the first assertion after a reload or a write in the specs (a small wrapper). No tokens, cookies or passwords in the message.
2. With that, run what you can in the sandbox and say what you find. If a failed refetch replaces a page that already shows data and you think it should keep the data and show the error beside it, write a CI-C entry; do not change it in this PR.
3. `searchClaims` may answer 503 `SERVICE_UNAVAILABLE` with `Retry-After: 1` when the search fallback is full (CI-B-035 (1)); 429 stays for rate limits. Check the search page shows the server's message and add a unit test next to "a 429 shows the wait time".
No feature flips. `yt-e2e.sh` still runs the five original specs.

## Update (owner, 2026-12-31, 4): the row-60 batch is merged (#277); one small PR — the sign-in helper races with the page (CI-O-014)
Host run of 2026-12-31, cookie build (#272), `claim.spec.ts`, the step "发起人登录": `still the guest header after 5 loads; refresh answers: [401]; yt.session_user missing; yt_rt cookie present`. The other five tests passed. (If the owner already pasted this into your window and you built it, say so and stop.)

What the owner thinks happened (an inference, not confirmed): `signIn` loads the page as a guest, sets `yt.session_user`, then reloads. Between the two, any API request of the guest page makes the session layer start a refresh (your comment in `reloadSignedIn` says a guest that holds the marker refreshes on its next API request). The reload cuts that request off: the server has spent the token, the browser never stored the new cookie, and the refresh of the reloaded page gets 401 for a spent token, which keeps the cookie and clears the marker. That fits all four facts of the message, and could explain the failure of 13:58 the same day in body mode.
1. **Confirm or refute it** with a test of your own (a unit test of the session layer is enough): a refresh is in flight, the page goes away before the answer, the next load refreshes with the old token. Say in the PR what you found; if it is something else, say what.
2. **Take the race out of the helper:** set the marker before the first script of the page runs (an init script of the context or the page), so that the first load is the one that refreshes and nothing is reloaded on top of a refresh in flight. Check the other helpers and the eight specs for a reload or a navigation right after something that can start a refresh.
3. **The server gets a grace time** (CI-O-014, a2): a token presented again within 10 seconds after a refresh first used it is accepted, so for a real user a reload on top of a refresh no longer signs out. Do not rely on it in the helper; item 2 stays.
4. No feature flips. In the PR: anything that changes for the owner's host script.

## Update (owner, 2026-12-31, 3): the next browser paths (row 60 of `docs/deferred.md`)
The cookie change is merged (#272). On the host the five specs passed with the build before it (search needed a third run: the two failures of that day did not come back); the owner runs them again with the cookie build and passes you what fails. Your next batch, one PR, no feature flips:
1. **The arbitration path** as a spec in `web/e2e/`: the shortest complete path the PRD gives, from the request for arbitration to the decision the pages show. It needs users who may review and arbitrate. `make seed-reviewers` creates them on the host and prints their logins and passwords in the terminal; those lines must never reach the chat, a log that is passed on, or the repository. Find a way for the spec to use such users without anybody copying a password by hand (for example a git-ignored file under `web/e2e/.data/` that a host command writes and the helper reads), and say in the PR exactly what the owner has to run before the spec. If the seed command cannot serve that as it is, say what is missing in a `CI-C` entry; do not change `server/`.
2. **The telemetry path**: a visitor does one thing that is measured (pick one whose event is in `events/schemas/telemetry.v1.json`), and the spec sees the batch leave for `POST /api/v1/events` and a 2xx come back. Whether the row reaches `telemetry_events` is checked by the owner on the host, not by the spec.
3. **The extension side panel**: one spec that loads the unpacked build of `extension/` into Chromium and opens the side panel against the site of `make up`. If the Playwright image cannot load an extension the way the owner's script runs it (headless, `web/` as the working directory), do not force it: write down what you tried and what would be needed in a `CI-C` entry.
4. In the PR: the file names of the new specs and anything the host script must mount or run, so the owner can add them to `yt-e2e.sh`.

## Update (owner, 2026-12-31, 2): a2's server PR is merged (#268), so the cookie item can start; two notes
1. **Item 2 of the update below (the refresh token by cookie, website side) starts now.** Item 1 is done (#264).
2. **CI-B-033 is decided:** `logout` always answers 200 and revokes the access token, also when the cookie is already gone; a2 changes the server in a small PR. Until then such a logout answers 401. The website clears its local session after logout whatever the answer, so write it that way and do not wait for a2.
3. **One host failure to look at while you rework `web/e2e/support.ts`:** on 2026-12-31 `search.spec.ts` failed twice on the host, each time in a different step: once the visitor's result heading did not appear within 5 s (the inner `expect` inside `expect.poll` throws on the first slow or failed load, so the poll never retries: make that check return a value instead of throwing, and say on failure whether the page showed loading or the error box), and once `signIn` ended with the guest header after 5 loads. The cause of the second is not known; the owner will pass you the next host run.

## Update (owner, 2026-12-31): two things are coming to you; start neither before its input is there
1. **The fixes from the first host run of the browser tests.** The owner runs `web/e2e` on the host and passes you the failing steps. Fix locators and waits; change a page only where the test shows a real defect, and say which it was.
2. **The refresh token by cookie, website side** (CI-O-012 (2), row 1 of `docs/deferred.md`). Start only after a2's server PR is merged (the owner tells you). The rules are in `docs/conventions.md` §7. The generated types do not change.
   - Send `X-YT-Client: web` on `login`, `register`, `refreshToken` and `logout`. Send an empty `refresh_token` on refresh and logout (the cookie carries the token) and ignore the empty one in answers. Requests to `/api/v1/auth/` must include cookies (same origin; check the fetch options).
   - Remove `yt.refresh_token` from `localStorage`: stop writing it, and delete a leftover one at start after one last body-mode refresh has moved the session to the cookie, or simply sign such a user out; say which you chose and why.
   - The page cannot see the cookie. Keep the non-secret `yt.session_user` and use it to decide at load whether to call refresh; a guest still sends no request. Rebuild the cross-tab rules on it (logout in one tab signs the others out; an account switch refreshes; a plain rotation triggers nothing).
   - The extension does not change: it keeps body mode and its own storage, which page scripts cannot read.
   - Update `web/e2e/support.ts`: the helper that restores a session from local storage must work with the cookie (register through the browser context so the cookie lands in it).
   - Tests: no code path writes a refresh token to web storage (assert on the storage after login, refresh and reload); the session survives a reload; logout clears the marker; the three cross-tab cases.
   - Update the Session section of `web/README.md`, which still describes `localStorage`.
One PR per item. No feature flips.

## Update (owner, 2026-12-30, 2): your next batch — browser tests of five fixed user paths (Playwright), and the extension test setup (CI-O-011 (4))
**Why.** Every feature of this version except the load test passes, but nobody has yet walked through the pages in a browser against the whole system; the owner does that by hand today. Write the fixed paths as tests so that a person only has to judge how the pages look.

**How they run.** `web/playwright.config.ts` exists: with `E2E_BASE_URL` set, the tests run against that address and start no preview server. The owner runs them on the host in the official Playwright image (the version of `@playwright/test`), against the system of `make up`, with `E2E_BASE_URL` pointing at Nginx. Your container has no browser (row 23 of `docs/deferred.md`), so you cannot run them. Write them so that a failure on the first host run can be read without you: one `test.step` per user action, titled in Chinese with what the user does; `trace: 'retain-on-failure'` stays.

**1. Five spec files in `web/e2e/`**, each independent of the others:
- **account**: register, log in, the profile shows the nickname, log out, a protected page then asks for the login.
- **claim**: start a verification with a source URL, land on the claim page, vote, comment, then reach the same claim again from another page the site offers (the home list, the user's own pages or the search).
- **search**: create a claim whose text holds a token unique to the run, search for the token and find it (indexing is asynchronous: wait with `expect.poll`, up to 30 s), then a query that matches nothing shows the empty state.
- **bounty** (two users, two browser contexts): the poster gets points the way the pages offer it in dev, publishes a bounty; the second user accepts it and submits evidence; the AI pre-check passes (the fake model answers `pass` in dev; it is asynchronous, so poll); the poster accepts the result; both rate each other.
- **shop and certification**: exchange one shop item and see the order in the list; send a certification request with one uploaded image; a second identical request shows 「你已有相同的认证申请或认证」.

**Rules.**
- Every run makes its own users and data, with a suffix from the time and a random part; nothing depends on seed data or on what another spec left behind. Steps inside one file may be serial.
- Only the pages: no call to `/internal/`, no direct database or Redis access. A helper may register and log in through the public API to save time, except in the account spec, which uses the forms.
- No fixed waits (`waitForTimeout`); wait for what the user would see.
- Find elements the way a user does: role, label, visible text. Add a `data-testid` to a page only where that is not possible, and list each one in the PR.
- These specs need the backend. Skip them when `E2E_BASE_URL` is not set (`test.skip`), so `npm run e2e` without it behaves as today. They are not part of CI yet (row 60).
- If a step cannot be done through the pages in dev (for example, a new user has no way to get points), stop at that step, mark the rest of that spec `test.fixme` with the reason, and say so in the PR. Do not work around it through an internal route.

**2. Small, same PR: row 17 of `docs/deferred.md`**: port the test setup of #68 from `web/src/test/setup.ts` to `extension/src/test/setup.ts`, with the time of `App.test.tsx` before and after.

**In the PR:** the list of specs and their steps, which steps of the owner's manual checklist each replaces, every `data-testid` added, and what you could not check without a browser. `npm run lint`, `npm run typecheck` and `npm test` stay green; the specs must at least compile.
**Next batch (not now):** the fixes from the first host run; then the arbitration flow, the extension side panel and the telemetry path (row 60).

## Update (owner, 2026-12-30): the certification page follows CI-B-030 (FR-AC-2, with a2)
a2 builds `createCertification` now. One small PR on your side, against the contract of this patch (fixtures; you do not wait for a2):
1. The upload of a certification material asks `presignUpload` with `purpose: "certification"`; evidence uploads stay without it.
2. The form sends `domain` only when the type is 领域认证 and requires it then; the other two types send none.
3. 409 `CERTIFICATION_EXISTS` shows 「你已有相同的认证申请或认证」 beside the form and keeps what the user typed; a 400 marks the field the server names. The fallback line of the new code is already in `web/src/api/errors.ts` and `extension/src/api/http.ts` (the owner added it with the code; `make contract-check` now compares both lists with `ErrorCode`), so do not add it again.
4. Tests under `describe('FR-AC-2'`; screen cases for the 409 and for a field error.
After that the owner's manual run through the pages gives you the next list.

## Update (owner, 2026-12-29, 4): CI-C-019 is decided; next, the public result on the bounty page (FR-BT-9)
**CI-C-019.** (1) Not in this version: the four tags and the follow-up question; a rating stays stars and an optional comment (row 52 of `docs/deferred.md`; the prototype keeps both for now, do not build them). (2) Keep the card as built (1 plus at most 3 requests); a filter on `listBounties` comes later (row 53). (3) Confirmed: the card is on 我发起的 only. (4) Confirmed: every item is 「不限量」; the unused stock code is gone from `Profile.dc.html` (v1.11), the screen is unchanged.
**Next, one small PR: the page half of FR-BT-9 that needs no contract change.** Since #237 a reader who is not a party gets the accepted submission in `BountyDetail.submissions` once the result is public (before that: an empty array, as today). Show it on the bounty page to such a reader, under a heading that says it is the public result, with the evidence items as a party sees them and without the pre-check reasons (they are always empty for a non-party). Tests under `describe('FR-BT-9'` with fixtures for: a non-party before the result is public (nothing new on the page), a non-party after it, and a party (unchanged). Add the screen cases.
**No preview (CI-A-031 (1)):** between completion and the public date such a reader sees nothing of the result, only the card; build nothing for that period. From the public date on the accepted submission comes with its materials (CI-A-031 (3)): show them as a party sees them. **One sentence changes with it:** the last note on the publish page is now 「完整报告在悬赏完成 30 天后公开，在那之前只有你和接单人能看。」 (`Bounty.dc.html` v1.12); change `BountyPublishPage` and the test that compares it with the prototype in the same PR.
After that the owner's manual run through the pages (integration steps 5 to 6c) will give you a list of page fixes.

## Update (owner, 2026-12-29, 3): your next batch — the shop, the rules page, ratings (CI-O-008)
You had no task since #228: the owner's omission. Three ordinary features, one PR. a1 builds the server side of (1) and (3) at the same time; build against the contract with fixtures, and treat a field that is absent as the contract says (null).
1. **积分商城 (FR-AC-4)**: the shop tab of the profile as `docs/prototype/Profile.dc.html` shows it (the balance, the items, the list of what was redeemed), and `/shop`, which is a placeholder today. `listShop`, `createShopOrder` (one Idempotency-Key per press, so a double click makes one order; `INSUFFICIENT_BALANCE` shown as the server's message with the way to top up) and the new `listShopOrders` for the list. Tests under `describe('FR-AC-4'`, cases in `web/screens/`.
2. **社区规则**: a page at `/rules` from `docs/prototype/Rules.dc.html`, linked next to 热点 in the header, readable by guests. Static text, taken from the prototype as it is; the owner updates the sentence about ratings in the prototype later (row 50 of `docs/deferred.md`), do not rewrite it yourself.
3. **互评 (FR-BT-8)**: the card 「验收后评价回访」 of the prototype (profile, my bounties) and the same on the bounty detail page. Read the description of `rateBounty` first. Show the form (stars, optional comment) when `BountyDetail.rating_closes_at` is in the future and `my_rating` is null; after rating, "已评价 N 星"; show `their_rating` when it is there, and until then say that the other party's rating appears once both have rated or the window has closed; after the window, no form. A 409 from `rateBounty` shows the server's message and reloads the bounty. The public profile shows `service_rating` (mean and count) when `count` is above 0. Tests under `describe('FR-BT-8'`, with fixtures for: may rate, has rated, both rated, window closed, not a party.
No before-and-after numbers are needed unless you add a runtime dependency (§15 (e)).

## Update (owner, 2026-12-29, 2): before-and-after numbers for two kinds of page change (CI-O-006)
`docs/conventions.md` §15 (e) and one new bullet in `AGENTS.md` §6. A PR of yours needs numbers only when it adds a runtime dependency to `web/` or `extension/`, or changes how many requests a page sends when it opens: the gzip size of the changed chunks from the build output, before (the merge base) and after, and the number of API requests on first load, counted in the page test. The table goes into the PR description and one file in `docs/perf/entries/` (the template is in `docs/perf/README.md`). Nothing to measure for past PRs; other page work needs no numbers.

## Update (owner, 2026-12-29): CI-C-018 and CI-B-028 (1)
`AiProcess.sources_dropped_total` (optional): show 「放弃 N 个」 from it when present; when absent keep your rule (the list's length, 「至少 20 个」 at 20). `arbitration.statement_requested` is a notification type now: give it the 仲裁 category and its own label. Small items with your next batch.

## Update (owner, 2026-12-28, 6): CI-C-017 is decided
(1) `BountyDetail.my_favourite_id` is in the contract (optional; absent or null = not saved): the bounty page starts with 「已收藏」 when it is set; keep your fallback until a1 fills it. (2) `login_prompted.trigger` has `favourite`: add it to `LoginTrigger` in `web/src/lib/telemetry.ts` and send it when a guest presses 「收藏」. (3) The rows of 「我的收藏」 stay as built. (4) `?tab=arb` is accepted. (5) `UserMe.pending_as_arbitrator` and `pending_as_party`: place the two red dots from them (the first on 「仲裁」, the second on 「我的记录」) and drop the two list reads you made for it; fall back to `pending_arbitrations` on 「仲裁」 only while both new fields are absent. Small items; tests under `describe('FR-AC-7'` and `describe('FR-CL-7'`.

## Update (owner, 2026-12-28, 5): CI-O-005 — the conditions on the settings page get their ✓/✗
This replaces the "no ✓/✗" part of the update below. `getRoleEligibility` (`GET /api/v1/settings/eligibility`) returns, per role, every condition with `met`, `required`, `current`: show ✓ or ✗ before each condition, the numbers (「领域信誉 ≥ 60，目前最高 70」, 「完成 5 次评审，目前 2 次」), and disable the switch with the gaps listed when `eligible` is false (the server still decides: keep handling the 403). Below the reviewer's conditions list the PRD's two postponed ones, 「实名认证」 and 「近 30 天无被删内容或限制账号」, in grey with 「认证功能上线后生效」 and no ✓/✗. A small item, against the mock until a2's half is merged; tests under `describe('FR-AC-6'`.

## Update (owner, 2026-12-28, 4): CI-C-016 is decided
(1)(2)(3) Not in this version: your screens stay as built and the owner changes the prototype to match (`docs/deferred.md` row 45); the extension keeps its drawer. (4)(5) `Notification` now has optional `title`, `body` and `link` (`{kind, id}`), `listNotifications` takes `unread_only`, `UserMe` has `unread_notifications`: show the title and body, make the row lead to the link's page (`claim` → the claim, `bounty` → the bounty, `arbitration` → `/arbitrations/{id}`, `review` → the review page, `certification` → `/certifications/new`), keep your category label as the fallback for a row without a title, take the red dot and the count from `unread_notifications` (drop the once-a-minute read of the first page), and let the 「未读」 filter ask the server. (6) `listMyCertifications` feeds 「我的申请」. Against the mock until a2's server half is merged; tests under `describe('FR-AC-5'` and `describe('FR-AC-2'`.
From CI-D-015 (6): on the AI bounty page every URL of `ai_process` is plain text, never a link (a dropped source can be an attacker's address). Add a test with a `javascript:` URL.

## Update (owner, 2026-12-28, 3): the profile page gets its data
New in the contract (CI-B-025, CI-B-023): `listMyClaims` (「我发起的」), `listMyArbitrations` with `role=arbitrator|party` (「我的记录」里的仲裁, and the 「仲裁」 entry), `UserMe.pending_arbitrations` (the red dot; absent = 0), `PublicProfile.certification_details` (show 「领域认证：健康」; stop using the deprecated `certifications`), `FavouritePage` rows carry `title` (no request per row). Add these to your current or next batch of small items, against the mock, with tests under `describe('FR-AC-7'` and `describe('FR-CL-7'`. A row of `listMyArbitrations` links to `/arbitrations/{id}`; the 「仲裁」 entry is clickable only when `role=arbitrator` returns at least one row.

## Update (owner, 2026-12-28, 2): FR-BT-11, the page (after your current batch)
On the bounty page, a submission by UTrust AI shows 「AI 核实过程」 from `Submission.ai_process`: 搜索 N 次 · 阅读 N 个来源 · 采用 N 个 · 放弃 N 个, the dropped sources with their reason in words (无法打开、与问题无关、内容对不上、重复、质量低), how the run ended and how long it took. Against the mock, with tests (`describe('FR-BT-11'`). Deferred row 28 is this.

## Update (owner, 2026-12-28): CI-C-014 and CI-C-015 are decided; your next batch
CI-C-015: option (b), nothing to change. CI-C-014: `login_prompted.trigger` has `ai_judge` now; the `via: ai` rule is in the contract as you built it; the prototype has the button (`docs/prototype/Main.dc.html`, v1.10).
Your next batch, small items, one PR (split in two if it passes the line limit):
1. Follow-ups: send `trigger: ai_judge` for a guest's click on 「AI 帮我判断」 (web and extension `LoginTrigger`); send `url_hash` (the lookup's `LookupResponse.url_hash`) in the judge request; when `postEvents` answers 401, resend the batch once without the token (CI-D-013 (7)).
2. `SettingsPage` as `docs/prototype/Settings.dc.html` shows it (FR-AC-6: `getSettings`, `updateSettings`, `switchReviewer`, `switchArbitrator`).
3. `NotificationsPage` as `Notice.dc.html` (FR-AC-5: `listNotifications`, `markNotificationsRead`, the red dot).
4. The certification page as `Certify.dc.html` (FR-AC-2: `createCertification`).
5. `FavouritesPage` (FR-CL-7: `listFavourites`, `addFavourite`, `removeFavourite`; no prototype screen: a plain list in the style of the profile lists, and the two buttons where the prototype's claim and bounty pages show 收藏).
All against the mock, with tests (`describe('FR-AC-6'` and so on); the features are a2's to flip when its server halves are merged. Where a page needs something the contract lacks, write a `CI-C-*` entry and go on.

## Update (owner, 2026-12-27, 5): start the arbitration pages now, against the mock
Do not wait for a1's backend: `getArbitration`, `submitStatement`, `respondMediation`, `voteArbitration`, `recuseArbitrator` and `ArbitrationView` are in the contract. Build the arbitration pages against the mock as `docs/prototype/` shows them (bounty case and review-dissent case), with tests; they go live as a1's features merge. Order: the judge button of FR-PL-6 (three hints), then the arbitration pages. Batch sizes changed (read `.claude/commands/next-feature.md` step 3): up to two items that move points, change a state machine or need a new table; up to three ordinary features; up to five small items; at most about 2 500 changed lines. Pages are small items: up to five per batch when they stay under the line limit.

## Update (owner, 2026-12-27, 4): no waiting for decisions
From now on the owner starts your next batch as soon as your PR is merged, without waiting for the decisions on your open entries: go on with what you built and proposed; a decision that differs reaches you as an Update here, and you change it in your next PR. Stop and wait only for an entry you marked as blocking.
Your next batch is unchanged: the judge button of FR-PL-6 with its three hints (against the mock), then the arbitration pages (`ArbitrationView.ruling` is gone from the contract; show each member's `vote` and `reason` after the case is closed).

## Update (owner, 2026-12-27, 3): three hints for the judge button; arbitration votes
`JudgeResponse.verdict` (CI-D-011): the judge button of FR-PL-6 shows 「可能是第 N 条」 for `same`, 「都不是同一说法」 for `different` and 「AI 无法确定，请自己判断」 for `unsure`; `timeout` and `unavailable` stay as they are. Build it against the mock now (`describe('FR-PL-6'`); it goes live when a2's server half is merged. For the arbitration page later: `ArbMember.vote` and `reason` are null until the case is closed, then show each arbitrator's vote and reason with the nickname; do not use `ArbitrationView.ruling` (deprecated).

## Update (owner, 2026-12-27, 2): take the whole batch
#171 held one item (the hall filter and sort). The `CreateClaimPage` layout from the same batch is still waiting: take it with the claim-page review panels in one PR. If you take fewer items than the batch lists, give the reason in the PR description.

## Update (owner, 2026-12-27): batches of up to three
`/next-feature` now takes a batch of up to three items and opens one pull request for it (read the changed `.claude/commands/next-feature.md` and AGENTS.md §2 rule 6): one item at a time inside the batch, each with its own commit, tests, evidence and journal entry. Your batches, in this order: **(1)** `CreateClaimPage` laid out as `Create.dc.html` + the hall's 核实方式 filter and sort (a1's server side is on main); **(2)** the claim page shows the closed review panels with `listClaimReviews` (a2's server side is on main; FR-RV-2: say in the PR whether the acceptance text is met so the feature can be flipped) + the review page (`Review.dc.html`) with the criterion text of CI-B-018 (3). The arbitration pages wait for a1's batches.

## Update (owner, 2026-12-26, late, 3): CI-C-013 and CI-B-018 (3)
CI-C-013: agreed as you built it, no state filter on a lookup by web address; the prototype is changed (`Home.dc.html`, v1.8). CI-B-018 (3): when you build the review page, the voting area states the criterion reviewers judge by, for example 「有权威一手来源且至少 2 条独立证据支持时选属实或不实，否则选证据不足」, above the three choices; the exact words are yours, say them in the PR.

## Update (owner, 2026-12-26, late, 2): the claim page shows review reasons (FR-RV-2, CI-B-017 (2))
`listClaimReviews` (`GET /api/v1/claims/{claim_id}/reviews`) is in the contract; a2 builds the server side next. When you build the review pages (your last queue item), the claim page gets the closed panels as `docs/prototype/Claim.dc.html` and `Review.dc.html` show review results: round, result, and per reviewer the nickname (a link to the profile), the decision and the reason. Build against the mock; nothing is shown for a claim without a closed panel.

## Update (owner, 2026-12-26, late): CI-C-012 is decided
(1)(2)(4)(6)(7) As you built them; `docs/prototype/Bounty.dc.html` is changed to match (v1.6). (5) The checkbox stays as built. **(3) is decided the other way**: the conclusion and the key sources are public as soon as the bounty is completed, and the full report 30 days later; FR-BT-9 is changed in the contract (state machine B10, `BountyDetail`). In your next page PR change the line in 「发布之后」 to the prototype's 「结论和关键来源在悬赏完成后立即公开，完整报告 30 天后公开。」 and check that the bounty page says nothing else about publication. Nothing to build for the rule itself: FR-BT-9 is P2 and a1's.

## Update (owner, 2026-12-26, night): the prototype has a 发起核实 screen now (`docs/prototype/Create.dc.html`, v1.5)
The prototype had no screen for creating a claim, so `CreateClaimPage` was built from the PRD alone. The screen is added and follows the contract and your page (same fields, same messages). In your next page PR, lay `CreateClaimPage` out as it shows: the two columns with 「发起之后」 and 「怎样写标题」 on the right, the line under the title field (count and minimum), the rule line under the button. The domain may stay an Ant Design select if you find nine buttons too wide on a phone: say which you chose. No behaviour changes; where the screen and your page differ in behaviour, your page and the contract win and you say so in the PR. Screenshot cases for the empty form and for the similar-claims notice.

## Update (owner, 2026-12-26, evening): CI-C-011 is decided — the hall gets the mode filter and the sort
(4)(5) Your wording and the default 「待接单」 stay; `docs/prototype/Plaza.dc.html` is changed to match (v1.4). (3) The service rating is not shown until FR-BT-8. **(1)(2) stay in the prototype and are in the contract now**: `listBounties` has `mode` (`human`, `ai`) and `sort` (`newest`, `reward_desc`, `deadline_asc`). One small PR after a1's server side is merged (build against the mock first): the row 「核实方式：不限 / 真人核实 / UTrust AI」 and the button 「排序：赏金从高到低 / 截止时间最近」 as drawn, plus the default order (no sort sent) when the page opens; every change resets the page to 1 and is kept in the URL like the other filters. (6) `login_prompted.trigger` has `bounty_take`: use it for a guest's 「接单」 in the hall. Tests and screenshot cases. Order of your work: 发起悬赏, the home page filter and counts (a2's server side is merged), the tip refusal messages (a1's server side is merged), then this.

## Update (owner, 2026-12-26): CI-C-010 is decided — the home page keeps the filter and the counts
(4)(5)(6): your wording and the hidden sort switch are accepted; `docs/prototype/Home.dc.html` is changed to match (v1.3). (1)(2)(3) **stay in the prototype** and are in the contract now: `verdict_filter` on `getHotClaims` and `searchClaims`, and the optional `sources_count`, `recent_participants`, `recent_evidence` on `ClaimSummary`. One small PR after a2's server side is merged (build against the mock first): the filter 「全部 / 尚无定论 / 暂定 / 定论」 sends `verdict_filter` (none, `open`, `provisional`, `final`) and resets the page to 1; an empty result under a filter reads 「当前筛选下没有说法，换一个状态试试。」; each row shows 「领域 · 关联网页 N 个 · 今日新增 N 人参与、新证据 N 条」 when the three fields are present and the line you show today when they are absent. Tests and screenshot cases for the filtered and the empty state. Order of your work: the evidence form in the side panel, 悬赏广场, 发起悬赏, then this.

## Update (owner, 2026-12-25, later): CI-C-009 is decided; a3 takes three pages
- **CI-C-009**: everything you did is accepted; see the entry for each item. `docs/prototype/Main.dc.html` is updated to match (also `Home.dc.html` and `Plaza.dc.html`: domains and verdict wording now use the contract's values, so those two will not send you back here for that).
- **Now, one PR** — (4) option (b): a small evidence form in the side panel, as the updated `Main.dc.html` shows: stance (支持 / 反驳), one sentence, a source link, 「提交证据」; it calls the existing `createEvidence` (no materials; the line under the form sends the reader to the claim page for pictures and files); a guest gets the login prompt first; the answer of a request that arrives after a sign-out is dropped, as for votes and the create form; after success the evidence list of the card is read again. Tests for each sentence, and screenshot cases for the empty and the filled form.
- **Pages, in this order, one PR each**: 热点首页 (`Home.dc.html`), 悬赏广场 (`Plaza.dc.html`), 发起悬赏 (`Bounty.dc.html`). a3 does 悬赏详情, 登录和注册, 积分充值 in parallel (its brief names the page files that are its own for that work). Everything shared stays yours: when a3 asks for a change in a shared file, do it in a small PR of its own so that a3 is not blocked.
- The review and arbitration pages still wait for their back ends.

## Update (owner, 2026-12-25): refused tips (CI-A-016 (4))
In your next claim page PR: `tipEvidence` can answer 409 `CLAIM_FOLDED` and 403 `FORBIDDEN` with `details.reason` = `author_not_tippable`; show the server's message in the tip box and keep the box open. Do not hide the tip button by guessing: the page does not know whether an author is an AI account.
## Update (owner, 2026-12-25): pages for review and arbitration come after their back ends
Not now: after a2's review PR 2 (panels and votes) the review page (`docs/prototype/Review.dc.html`), after a1's arbitration PR 3 the arbitration page (`Arbitration.dc.html`). An Update will say so. Until then keep to the order of the section below (side panel, summary references, then `Home`, `Plaza`, `Bounty`).

## Update (owner, 2026-12-25): CI-C-008 is decided; summary references on the claim page
- **CI-C-008**: your nine items are decided one by one (see the entry). Dropped from the prototype: "event", up and down on evidence and opinions, "add to a bounty" (the button is 「发悬赏」, as you built it). The credibility buttons stay after a vote, as you built it. `docs/prototype/Claim.dc.html` is updated to match. (2) and (8) come with review, (3) and (4) are in the contract and come with their features: do not build them now.
- **Summary references** (one small PR, after a2's server side is merged; build against the mock first): where `AiSummary.references` is present, each marker `[n]` in the summary is a link that scrolls to that evidence item and marks it briefly; the evidence list shows the same numbers. A marker without an entry is shown as plain text. No `references`: as today.
- **Screenshots**: the owner runs them on the host (`tools/owner/yt-screens.sh`) after merging a page PR, because your sandbox has no browser. Keep adding cases to `web/screens/cases.ts` with each page PR.
- Next after this: the side panel as in `Main.dc.html`, then `Home`, `Plaza`, `Bounty`. An Update will then split the remaining pages between you and a3; the shared files (theme, layout, navigation, shared components, test setup, `web/screens/`) stay yours.

## Update (owner, 2026-12-24, integration 2): follow the prototype; screenshots; three credibility levels (CI-O-003)
Integration finding 5: the pages do not look like the owner's design prototype, because it was not in the repository. It is now: read `docs/prototype/README.md` first. In this order, one PR each.
1. **Three credibility levels** (contract merged; server by a2): the claim page and the side panel offer 可信、部分可信、不可信; the credibility bar has three parts (each count ÷ the sum of the three, 0 % when the sum is 0); when `partly_credible_count` is absent (older server) treat it as 0. Tests for each state.
2. **Screenshots**: a Playwright script (the project already has `@playwright/test`), run by one make target, that opens each built page against the fetch mock in a fixed viewport and writes one PNG per page and state to `docs/screens/` (fixed names, overwritten each time, so the repository holds one copy). From now on every PR of yours that changes a page commits the screenshots of the changed pages; the owner compares them with the prototype. Say in the PR how long the script takes; it does not have to run in CI yet.
3. **Follow the prototype, page by page**: start with the two pages users see most, `Claim.dc.html` (web claim page) and `Main.dc.html` (side panel), then `Home`, `Plaza`, `Detail`/`DetailTaker`, `Bounty`, then the rest. For each page: list the differences between the prototype and the built page in the PR (layout, sections, wording, order of controls), fix them, attach the screenshots. Where the prototype shows something the contract does not have, do not build it: open a `CI-C-*` entry that names the screen. Rules are in the README (the contract wins; map colours to the Ant Design theme).

## Update (owner, 2026-12-24, integration): dislike (CI-O-002)
One small PR after a2's server side is merged (the contract is merged now, so you can build against the mock first): the 喜爱度 column of the claim page gets 「喜欢」 and 「不喜欢」; pressing the one that is active removes the vote (`removeLike`), pressing the other replaces it. The like bar shows like_count ÷ (like_count + dislike_count), 0 % when both are 0, and the two numbers. When `dislike_count` is absent (older server) show the bar as today. Same telemetry trigger as like. Tests for each state.

## Update (owner, 2026-12-24): the three contract additions you waited for
One small PR:
1. **CI-C-005 (1)**: `SubmissionEvidence.materials` (`MaterialRef` with a 15-minute `download_url`) is in the contract: the bounty page shows the taker's uploaded files as links for the poster and the taker. Until the server sends it, the field is absent: keep showing the number of files then.
2. **CI-C-004 (4)**: read `publish_fee` and `compensation_percent` from `Wallet.bounty_fees` and drop your copies; when the field is absent, keep the current numbers.
3. **CI-A-012 (2)**: trust `allowed_actions` as "would succeed now"; remove client-side guesses that duplicate it (deadline passed, endpoint not built).
`submission_count` stays optional for now. After this PR, stop and report: integration on the owner's host comes next and will bring short fix requests.

## Update (owner, 2026-12-23, night): the AI summary card retries on 503 (CI-B-013 (2))
`getAiSummary` answers 503 `AI_UNAVAILABLE` with a `Retry-After` header (seconds) while the summary is being made: the first reader after a vote always gets it. The card (website and side panel) shows "生成中" and retries after `Retry-After` seconds, at most 5 times and never more often than once a second, then shows 「AI 暂不可用」 with a retry button. A 503 without `Retry-After` is the model being down: no automatic retry. Tests with a fake clock for both cases. One small PR.

## Update (owner, 2026-12-23, later): CI-C-007 is decided; your next PRs
1. **CI-C-007**: (1) the skip list covers subdomains (keep your code). (2) `auto_hint` is stored and has no effect in P0: say so next to the switch or hide it, your choice, and say which in the PR. (3) send only changed fields; `skip_domains` is replaced as a whole. (4) logging out restores the guest's own local settings: store the account copy and the guest copy under two keys.
2. **Get the website ready for the real back end** (integration is next): add `/mock-gateway` to the dev proxy in `web/vite.config.ts` (CI-A-011 (3)); then go through every page with the mock server switched off in your head: list in the PR each page and the operation ids it calls, and mark those the server does not implement yet (compare with the routes registered in `server/`; read-only, do not change server code). This list is what the owner uses to plan integration.
3. Then stop and report.

## Update (owner, 2026-12-23): decisions on CI-C-004, CI-C-005, CI-C-006; make the extension tests fast
1. **First, in your next PR: the extension tests.** The `extension` check failed on a PR that does not touch the extension: `src/sidepanel/App.test.tsx` "logging in from the prompt signs the panel in; the next 「就是这条」 binds" timed out at the default 5000 ms (5362 ms; the file's 37 tests take 42 s). This is the problem you solved for the web in #68: port that fix to `extension/src/test/setup.ts`, report the times before and after, and do not only raise the timeout.
2. **CI-C-006**: (1) add `host_permissions` to the manifest with only the API origin (dev `https://localhost:8443/*`); no CORS on the server. (3) Login happens inside the extension; registration opens the website. (4) Show `in_review` as 「评审中」. (2) Keep the thin client.
3. **CI-C-004**: (3) all pages show Beijing time, the deadline input included (say so next to the field). (2)(5) the bounty hall is ordered by `created_at` descending and lists every status when none is chosen: the server does this, send no new parameter. (1) the mock payment page is built by a1 on the server: nothing to change on the website. (4) keep your copy of the publish fee and the compensation ratio until the contract gives you a way to read them.
4. **CI-C-005**: the download links of submission materials and the required `submission_count` come with the next contract PR; until then keep showing the number of materials.
5. After the PR list below is finished, stop and report: the next list (pages for review and arbitration) comes when those back ends exist. FR-AD-10 is postponed (`docs/deferred.md` row 13).

## Update (owner, 2026-12-22): the `evidence` login trigger and the creator's AI summary
- The telemetry schema now accepts `evidence` as a `login_prompted.trigger`. In your next PR, add `'evidence'` to `LoginTrigger` in `web/src/lib/telemetry.ts` and use it when a guest clicks 「提交证据」 (today it is `other`). Update the matching test.
- The claim creator may see the AI summary (CI-C-003 (3)). The page already follows `ai_summary_available`, so no change on your side; a2 makes the server answer 200 to the creator.

## Update (owner, 2026-12-22): the like bar (CI-C-002 (1))
The contract gets `ClaimStats.participant_count`. When a2 returns it, show like % = `like_count` ÷ `participant_count` (and nothing when it is 0). Until then keep "N 人喜欢". `vote_count` stays hidden in every client (CI-C-002 (3)).

## What exists today
- `web/`: every route in `src/routes.tsx` with an empty placeholder page, a typed `openapi-fetch` client generated
  from the contract, the Ant Design theme, `anonId`.
- `extension/`: MV3 side panel skeleton, `readPage`, and a real `normalizeUrl` with its tests.
- The backend is only partly built. Build against the contract, not against the server code.

## PR order (this list replaces step 3 of `/next-feature`)
Take the first row that is not merged yet. One row = one PR, then stop.

| PR | Content | Features (web/extension half) |
|---|---|---|
| 1 | App shell, register, login, token refresh, logout, error display by `ErrorCode`, guest gate | FR-AC-1, FR-AC-8 |
| 2 | Hot list, keyword search, claim page (read) | FR-CL-1, FR-CL-2, FR-CL-3 |
| 3 | Claim page writes: likes, credibility vote, evidence, comments; AI summary only after voting | FR-CL-4, FR-CL-5, FR-PL-3 |
| 4 | Wallet, top-up, bounty hall, publish a bounty | FR-AC-3, FR-BT-1 |
| 5 | Bounty page: take, submit evidence, accept or reject | FR-BT-3, FR-BT-4, FR-BT-6, FR-BT-7 |
| 6 | Extension side panel: lookup result states, three evidence items and no vote numbers before voting, confirm the claim | FR-PL-1, FR-PL-2, FR-PL-5 |
| 7 | Extension privacy settings | FR-PL-4 |

P1 and P2 pages (reviews, tickets, arbitration, admin console, shop, notifications) come in a later Update section.

## Rules for this layer
- API calls go through the generated client. Never edit `src/api/schema.d.ts`; a wrong contract goes into
  `docs/contract-issues.md`.
- All user text and AI text (including pre-check `reasons`) is rendered as plain text. No `dangerouslySetInnerHTML`.
- A claim's creator sees `stats` without voting (CI-B-004 (7)). The `getClaim` description in the contract is out of
  date (CI-B-005): do not hide the creator's stats on the client.
- Never invent an endpoint or a field. If the page needs one that the contract lacks, file an entry.
- The extension reads the page only when the user asks, sends at most URL, title and a 500-character snippet, and
  keeps its current permissions. If it needs `host_permissions` or server CORS to reach the API, file an entry.
- `normalizeUrl` must keep passing every case in `testdata/url_normalize.json`.

## Tests and definition of done
- Tests are Vitest + Testing Library, named as `test_pattern` in `docs/features.json` says (`describe('FR-XX-N'`).
  Mock the API at the fetch boundary.
- Before a PR, in each folder you touched: `npm run lint && npm run typecheck && npm test && npm run build`.
  In `web/` also `npm run gen:api` and check that `schema.d.ts` did not change.
- Flip `passes` only for features you own (FR-PL-2, FR-PL-4), and only when `AGENTS.md` §6 is met.
- Playwright browsers cannot be downloaded in the sandbox. Do not report e2e tests as run.
- Your report lists how the owner can look at the new pages (command and URL), and what was not checked by eye.

## Dependencies
The owner installed `node_modules` from the two lock files. Do not run `npm install` or `npm ci`. If you need a new
package, stop that row and name the package and version in your report.

## Contract questions
Write them in your own section of `docs/contract-issues.md` (IDs `CI-C-001`, ...).
