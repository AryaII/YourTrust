# extension/ — Chrome MV3 side panel (owner: agent C)

TypeScript · Vite · React 18 · Ant Design 5 (same theme as `web/`).

| Path                               | What                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                        |
| ---------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `public/manifest.json`             | MV3 manifest: side panel, module service worker, permissions `sidePanel activeTab scripting storage`, `host_permissions` only the API origin (CI-C-006)                                                                                                                                                                                                                                                                                                                                                     |
| `src/background/service-worker.ts` | stub: opens the side panel on toolbar click                                                                                                                                                                                                                                                                                                                                                                                                                                                                 |
| `src/content/content-script.ts`    | **not** in the manifest; injected by the side panel when it opens (or on 重新查询), answers one message with `{url, title, snippet}`                                                                                                                                                                                                                                                                                                                                                                        |
| `src/content/readPage.ts`          | reads `location.href`, `document.title`, the first 500 characters of the page text (never logged)                                                                                                                                                                                                                                                                                                                                                                                                           |
| `src/shared/normalizeUrl.ts`       | URL normaliser + `url_hash` / `domain_hash` (`docs/conventions.md` §9, §1) — real code                                                                                                                                                                                                                                                                                                                                                                                                                      |
| `src/shared/config.ts`             | `VITE_API_BASE_URL` (default `http://localhost:4010`, the Prism mock) and `VITE_WEB_BASE_URL` (default `http://localhost:5173`), read at build time                                                                                                                                                                                                                                                                                                                                                         |
| `src/api/types.ts`                 | type-only import of `web/src/api/schema.d.ts` (one generated file for both clients)                                                                                                                                                                                                                                                                                                                                                                                                                         |
| `src/api/http.ts`                  | thin typed fetch client over the generated `paths`; error texts by `ErrorCode` (CI-C-006: `openapi-fetch` is not in this lock file)                                                                                                                                                                                                                                                                                                                                                                         |
| `src/auth/session.ts`              | login, rotating refresh (token in `chrome.storage.local`, access token in memory), logout, 401 handling                                                                                                                                                                                                                                                                                                                                                                                                     |
| `src/lookup/lookup.ts`             | FR-PL-1 request building (E23, E24, E25), 3 s limit (E13), 5 s reuse per tab in `chrome.storage.session`                                                                                                                                                                                                                                                                                                                                                                                                    |
| `src/settings/privacy.ts`          | FR-PL-4 settings store (guest copy and account copy, two keys), skip-list normalising and matching                                                                                                                                                                                                                                                                                                                                                                                                          |
| `src/lib/telemetry.ts`             | plugin events `panel_opened`, `lookup_result`, `lookup_bind_confirmed`, `login_prompted`; `anon_id` only for guests; never URL, title or snippet                                                                                                                                                                                                                                                                                                                                                            |
| `src/sidepanel/`                   | `App` (result states, prototype `Main.dc.html`), `ClaimList` (matched cards, candidate rows with 「就是这条」), `JudgeBox` (「AI 帮我判断」, FR-PL-6), `MatchedClaim` (an opened matched card), `VoteRows` (三档 vote and 喜欢/不喜欢, no numbers), `useAiSummary` + `AiSummaryBox` (summary after the vote, 503 retry, references), `EvidenceList` (3 items, numbered by the summary), `CreateClaimForm` (发起核实 in the panel), `LoginDialog` (FR-AC-8 prompt + login), `deps` (wiring, `readActiveTab`) |
| `../testdata/url_normalize.json`   | shared table of cases (rules + expected output + hashes); the Go server must pass the same file                                                                                                                                                                                                                                                                                                                                                                                                             |
| `scripts/check-build.mjs`          | post-build: manifest files exist, content script has no `import`/`export`, theme equals `web/src/theme.ts`                                                                                                                                                                                                                                                                                                                                                                                                  |

## What the side panel does (FR-PL-1, FR-PL-2, FR-PL-5)

Opening the panel from the toolbar icon is the user's action: the panel injects the content script into the active
tab (activeTab), reads URL, title and a 500-character snippet, and calls `POST /api/v1/claims/lookup` once.

| Result                                    | Panel                                                                                                                                                                                                                                                                   |
| ----------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `exact`                                   | 「已匹配说法」, at most 3 cards, the first one open (see below)                                                                                                                                                                                                         |
| `related`                                 | 「这个网页还没有关联说法」; up to 5 candidate rows in rank order with 「就是这条」; 「都不是？发起核实」 form                                                                                                                                                           |
| `none`                                    | 「暂无说法」 and the 「发起核实」 form                                                                                                                                                                                                                                  |
| `none` + `similar_unavailable` (CI-B-036) | 「这个网页还没有关联说法」 and 「可能相关暂时不可用，请稍后重试」 (not 「暂无说法」); the 「发起核实」 form without the invite line; 重新查询 asks the server again: such an answer is not reused for 5 s. An `exact` answer with the flag shows as usual and is reused |
| `unverifiable` (E56)                      | 「这个页面暂不核实」, no entry to start a verification                                                                                                                                                                                                                  |
| skip list (E11)                           | 「这个网站在你的不查询名单里」, the entry that covers it, 「移出名单并查询」, 「打开隐私设置」; nothing is read                                                                                                                                                         |
| not http(s) (E23)                         | 「当前页面不支持查询」, nothing is sent                                                                                                                                                                                                                                 |
| error or > 3 s (E13)                      | 「暂时无法查询，请稍后重试」 and 重新查询                                                                                                                                                                                                                               |
| URL > 2048 characters (E24)               | no `url` in the request, only `domain_hash`, title, snippet; 「就是这条」 disabled, the form attaches no address                                                                                                                                                        |

The layout follows the owner's prototype `docs/prototype/Main.dc.html`; what the prototype shows and the contract does
not have is listed in `docs/contract-issues.md` CI-C-009.

**Candidates** (FR-PL-1, FR-PL-5). One row each: the title (cut at 40 characters, a link to the claim page), domain,
state and the basis 「标题相似」/「片段相似」. 「就是这条」 needs a signed-in user (a guest gets 「完整功能请登录」,
E14); it is disabled while the request runs, then reads 「已确认」 and the row says 「已把这个网页关联到「…」…」; a
repeat (E27) shows the same, a refusal (E28 `BIND_RATE_LIMITED`, `CLAIM_FOLDED`) shows the server message.

**AI 帮我判断** (FR-PL-6, E15; `JudgeBox`, `lookup/judge.ts`). Above the candidate rows. It sends `judgeSameClaim` the
first 3 candidates in the order shown, with the title and snippet the lookup sent (no URL). The answer (CI-D-011) is
one hint plus 「依据：…」 as plain text: `same` → 「可能是第 N 条」 (N counted in the list as shown), `different` →
「都不是同一说法」, `unsure`, or a `same` naming no candidate that was sent → 「AI 无法确定，请自己判断」. Nothing is
bound: 「就是这条」 on the row the AI named sends `via: ai`, every other confirm `manual` (CI-C-014 (2)). `timeout`,
`unavailable`, any 5xx, the network, or no answer within 10 s (`JUDGE_TIMEOUT_MS`; the server waits 8 s) turn the
button into 「暂不可用」 until the next lookup (E15); manual confirmation is not affected. 400, 403 and 429 show the
server message and the button can be used again. A guest gets the login prompt (trigger `other`, CI-C-014 (1)). An
answer that arrives after 「重新查询」 or a sign-out is dropped; signing out also clears a shown hint.
`ai_judge_requested` records `candidate_count` and `result` (`ok`, `timeout`, `unavailable`).

**发起核实** (`CreateClaimForm`, `createClaim` with `via: plugin`). The text is prefilled with the page title and can
be edited (5 to 120 characters, checked before sending); the domain is one of the nine of the contract (民生 chosen
first, as in the prototype); the page address is attached as `source_url` when the settings allow it (E11, E12, E24:
checked again at the click; the form says when it is not attached). A guest gets the login prompt (trigger
`create_claim`). One `Idempotency-Key` per request body until it succeeds; a double click is one request. On success
the form becomes 「已创建说法，状态：…」 with 「打开说法页」 and 「发起悬赏核实」, and the reused lookup result is dropped.
For a `related` result the candidates above the form are the similar claims (E30); for `none` the lookup found no
claim similar to the page. A guest gets the login prompt before the text is checked; an answer that arrives after a
sign-out or an account switch is dropped. The length is counted in characters (code points), as on the server.

**An opened matched card** (`MatchedClaim`), top to bottom:

1. 「你觉得它是真的吗？」 with 可信 / 部分可信 / 不可信 (CI-O-003) and 「喜欢这篇内容吗？」 with 喜欢 / 不喜欢 (CI-O-002;
   pressing the active one removes it with `removeLike`, the other replaces it). A guest gets the login prompt
   (trigger `vote`) and nothing is sent or read. A signed-in user's votes and `allowed_actions` come from one
   `getClaim` per card: no `vote` allowed, or the claim cannot be read → no rows; the creator gets
   「发起人不能给自己的说法投可信度票」 and can still like. Each vote carries an `Idempotency-Key` kept for the same body
   until it succeeds; one vote at a time; an answer after a sign-out or account switch is dropped.
2. Before the credibility vote: 「投票后显示 AI 总结」. After it (or with `ai_summary_available`, the creator): the AI
   summary, plain text. A 503 `AI_UNAVAILABLE` with `Retry-After` shows 「生成中」 and asks again after that many seconds
   (at least 1), at most 5 times; then, or on a 503 without `Retry-After`, 「AI 暂不可用」 with 「重试」 (CI-B-013 (2)).
   A 403 shows nothing (E58). A marker `[n]` whose evidence item is among the 3 shown is a link that scrolls to it,
   focuses it and marks it for 2 seconds; the item carries the same number; other markers stay plain text.
3. 「事实证据」: 3 items, newest first, plain text, 「查看原文」 for http(s) sources only.
4. 「提交证据」 is a small form in the card (CI-C-009 (4) option (b), `src/sidepanel/EvidenceForm.tsx`): 支持 / 反驳,
   one sentence (1 to 1000 characters), a source link (http or https, at most 2048, checked for its form only: E31,
   E32), then `createEvidence` without materials; the line under it sends the reader to the claim page for pictures
   and files. A check message sits under its field, which is marked (E31). A guest gets the login prompt first
   (trigger `evidence`) and nothing is sent; the typed text survives the sign-in, because the form stays mounted
   (unable to send) while the user's claim is read. A signed-in user's draft is cleared when they sign out or
   another account takes over. One `Idempotency-Key` per request body until it succeeds; one request at a time; an
   answer after a sign-out, an account switch or for another claim is dropped. On success: 「已提交证据」, the form
   empties, and the card reads its evidence again (the old items stay on screen until the answer, and stay if that
   read fails, with the error bar `refetch-error` above them: the message and 重试, CI-C-020). Server errors (for example `CLAIM_FOLDED`, E34) show the server's message and keep the text.
5. 「打开说法页」 opens the claim page; 「发起悬赏核实」 opens the website's bounty form for this claim.
   A signed-in user loses the form once `allowed_actions` lacks `add_evidence` (or the claim cannot be read), and
   gets 「发起悬赏核实」 only when it has `create_bounty`.

No vote count, no like count and no percentage anywhere in the panel, before or after a vote (FR-PL-2).

## Privacy settings (FR-PL-4)

「设置」 in the header opens 「隐私设置」 (`src/sidepanel/SettingsDrawer.tsx`, store in `src/settings/privacy.ts`).

| Setting          | Effect                                                                                                                                                                                                                                                                                        |
| ---------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 完整网址查询 off | E12: the lookup has no `url`, only `domain_hash`, title, snippet. 「就是这条」 is disabled (binding would send the URL) and 「发起核实」 gives the website the title only. Checked again at the click, so turning it off applies to a result already on screen.                               |
| 自动提示 off     | Saved (`auto_hint`), no effect in P0 (CI-C-007 (2)); the note next to the switch says so. The panel reads a page only when the user opens it.                                                                                                                                                 |
| 不查询名单       | E11: a listed site (and its subdomains, CI-C-007 (1)) is not read (checked on the tab URL before injection, and again on the URL read), no request, no `panel_opened` / `lookup_result`. At most 200; entries are lower case, punycode, no `www.`, scheme, port or path; full → 「名单已满」. |
| 清除查询记录     | Removes the 5-second reused results of every tab, the `anon_id` (the guest id changes) and starts a new telemetry `session_id`. Telemetry is sent at once and never queued, so no stored events exist. The session is not touched.                                                            |

Storage: two copies in `chrome.storage.local`, under two keys (CI-C-007 (4)). The guest copy (`yt.settings`) is what
a guest set and is never sent. The account copy (`yt.settings.account`, `{user_id, settings}`) is the account's
(`getSettings` / `updateSettings`): read before the first lookup (at most 1 s, then the copy that applies so far; the
wait counts against the 3-second limit of E13) and again at every sign-in, where the account wins. Which copy
applies: signed in → the account copy of that user (the guest copy until it has been read); a stored session that
cannot be restored right now (network, 5xx) → the account copy, but only if it belongs to the user of the stored
token (`yt.refresh_token.user`, written and removed with the token), and edits are refused with a message; signed
out → the guest copy. A read of the copies that overlaps a write is redone, so an old copy is never put back.
Logout (here, in another window, or a refused refresh) deletes the account copy, so the next guest neither sees nor
obeys the previous user's list; a fresh panel without a refresh token deletes a leftover one. If not even the local
copies can be read in time, the panel shows E13 and reads and sends nothing. A change is sent first (changed fields
only; `skip_domains` replaces the whole list, CI-C-007 (3)) and saved from the server's answer; a refusal shows the
message and changes nothing. A result reused within 5 seconds is
keyed with the full-URL setting, so turning it off asks again. 「清除查询记录」 in one window makes the other windows'
panels drop the old `anon_id` and session too (storage change events).

```bash
npm run lint && npm run typecheck && npm test && npm run build   # load dist/ as an unpacked extension
VITE_API_BASE_URL=http://localhost:4010 VITE_WEB_BASE_URL=http://localhost:5173 npm run build
```

Test speed: `src/test/setup.ts` has the same unbounded nwsapi selector cache as `web/` (see `web/README.md`) and the
same `findBy*`/`waitFor` wait of 5 s (`asyncUtilTimeout`; it only lengthens a failing wait). Tests of
the 3-second lookup limit and the 1-second settings wait use `fakeClock()` from `src/test/clock.ts` (fake timers that
still advance with real time, `performance` included) and jump ahead instead of sleeping. A role query over a long
list (the 200-entry skip list) is scoped with `within(...)` to the part of the panel it needs. Keep every test under
1 s locally (`npx vitest run --reporter=verbose`); raising a timeout is not a fix.

The API is cross-origin for an extension page. The server sends no CORS headers; the manifest grants
`host_permissions` for the API origin only (CI-C-006 (1)): dev `https://localhost:8443/*`, the Nginx gateway of
`make up`. The Prism mock (`make mock`, port 4010) sends CORS headers itself and needs no entry. `vite build` stops
(`yt-host-permissions`, `src/shared/hostPermissions.ts`) when `VITE_API_BASE_URL` is neither a granted origin nor the
mock, or when an entry is not one exact origin (`<all_urls>`, wildcards and paths are refused). For production, add
the production API origin to `public/manifest.json` at deploy time.

```bash
VITE_API_BASE_URL=https://localhost:8443 npm run build   # against the real dev stack behind Nginx
```

The dev certificate is self-signed (`infra/nginx/gen-cert.sh`, `.data/nginx-certs/localhost.crt`). `host_permissions`
lifts CORS, not TLS checks: open `https://localhost:8443` in a tab once and accept the certificate (or trust the
`.crt` in the OS), otherwise the panel's requests fail with `net::ERR_CERT_AUTHORITY_INVALID` and show E13.
