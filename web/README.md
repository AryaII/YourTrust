# web/ — website and admin console (owner: agent C)

React 18 · TypeScript · Vite · Ant Design 5 · react-router · TanStack Query · `openapi-fetch` client generated from
`api/openapi.yaml` · Vitest + Testing Library · Playwright.

| Path                                               | What                                                                                                                                   |
| -------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| `src/routes.tsx`                                   | every page with its stable route name (website + `/admin/*`); `access: 'user'` pages are behind the guest gate                         |
| `src/pages/`                                       | one component per route (built: login, register, hot list, search, claim page, create claim; the rest are placeholders until their PR) |
| `src/api/query.ts`                                 | `unwrap()` for query functions (throws `UiError`), `newIdempotencyKey()`                                                               |
| `src/lib/urlInput.ts`                              | URL query box check (「请输入完整网址」), `domain_hash`, `safeHref` (only http(s) becomes a link)                                      |
| `src/lib/claimLabels.ts`, `src/lib/claimRules.ts`  | domain and verdict labels; paging, credibility percentages, create-claim field rules                                                   |
| `src/components/ClaimCard.tsx`                     | one claim in a list: evidence and comment counts, never vote numbers                                                                   |
| `src/components/claim/`                            | claim page parts: `VotePanel`, `EvidenceForm`, `CommentForm`, `AiSummaryCard`, `TipBox`, `BountyCard` (see below)                      |
| `src/components/bounty/`, `src/lib/bountyRules.ts` | bounty page actions: `useBountyAction`, `BountyActions`, `BountySubmitForm`; reject reason, submissions left, field paths (see below)  |
| `src/lib/evidenceRules.ts`, `src/lib/upload.ts`    | evidence and comment field rules (E31); material upload (presign, then PUT to the object store)                                        |
| `src/lib/intentKey.ts`                             | `useIntentKey()`: one `Idempotency-Key` per request body until it succeeds                                                             |
| `src/lib/points.ts`, `src/lib/bountyLabels.ts`     | top-up and publish rules (E42, E45, E46, E1 cost shown with the 20 % hold); bounty state and mode labels                               |
| `src/components/AppLayout.tsx`                     | site shell: top navigation, personal entry (「访客 xxxxxx」 for a guest, nickname menu with logout for a user)                         |
| `src/api/schema.d.ts`                              | **generated** by `npm run gen:api` (`make gen`); do not edit                                                                           |
| `src/api/client.ts`                                | `api` (typed client with the session's fetch), `session`, `makeClient`, error-body guard                                               |
| `src/api/errors.ts`                                | `toUiError`: error body → message, field errors (`VALIDATION_FAILED`, `EMAIL_TAKEN`…), `Retry-After`                                   |
| `src/auth/session.ts`                              | tokens and refresh (see below)                                                                                                         |
| `src/auth/LoginPrompt.tsx`                         | login prompt 「完整功能请登录」 (modal + page gate), records `login_prompted`                                                          |
| `src/auth/useSession.ts`                           | `useSession()`, `useLoginPrompt()`, `useRequireLogin()` for write buttons                                                              |
| `src/auth/RequireLogin.tsx`                        | route guard for login-only pages                                                                                                       |
| `src/lib/anonId.ts`                                | guest id (UUID v4 in localStorage, memory fallback, reset); telemetry only, never auth                                                 |
| `src/lib/telemetry.ts`                             | `track()` → `POST /api/v1/events`, fire and forget; `anon_id` only while a guest                                                       |
| `src/theme.ts`                                     | Ant Design theme shared with the extension                                                                                             |
| `src/test/`                                        | test setup, `mockFetch` (API mocked at the fetch boundary), `renderApp`                                                                |
| `e2e/`                                             | Playwright tests (`npx playwright install chromium` once, then `npm run e2e`)                                                          |
| `screens/`                                         | screenshot script: one PNG per page and state into `docs/screens/` (`npm run screens`, `make screens`; see below)                      |

## A failed read (CI-C-020, conventions §4)

A page or section whose first read fails (no data yet) shows the error box `QueryError` (`query-error`: the
server's `message` or the fallback by code, and 重试) in place of its content. A later read that fails (the refetch
after a write, the home list's minute refresh, a poll, 加载更多) keeps what is on screen and shows the bar
`RefetchError` (`refetch-error`, the same box inside) above the page's title or the section's list; 重试 reads again
(for a failed 加载更多, that page). A 404 still replaces the detail pages (说法不存在, 悬赏不存在, the profile's
404 page). Both live in `src/components/QueryError.tsx`; pages test `isLoadingError` for the box.
`src/pages/refetchError.test.tsx` covers the two detail pages, a failed 加载更多, the hall and the notifications.

## Session (FR-AC-1, conventions §7)

- Access token (15 min) in memory only. Refresh token (7 days, rotating) in the cookie `yt_rt` (`HttpOnly`, `Secure`,
  `SameSite=Strict`, `Path=/api/v1/auth`; CI-O-012 (2), conventions §7), which page scripts cannot read. Every call
  to `/api/v1/auth/` sends `X-YT-Client: web` with `credentials: 'same-origin'` (`asWebClient` in
  `src/auth/session.ts`); refresh and logout send `refresh_token: ""`, and the token field of answers is ignored.
  No refresh token is ever written to web storage. So `VITE_API_BASE_URL` must be the site's own origin (empty, as
  behind Nginx and the Vite proxy): with another origin the cookie is never sent and every reload signs the user out.
- `localStorage` keeps only the non-secret `yt.session_user` (the signed-in user's id). On load it decides whether to
  call refresh; without it the visitor is a guest and no request is sent. A `yt.refresh_token` left by an older
  version is deleted at load and signs the user out with 「登录已过期，请重新登录」, without a request: a body-mode
  refresh would answer in the body again, so it cannot move the session to the cookie. One-time costs of the
  change: a tab of the old version still open after the deploy writes that key again on its next rotation, so the
  next load of a new tab signs the user out once more (all tabs, then it stops); and the deleted token is not
  revoked on the server, it expires within its 7 days.
- `session.fetch` adds `Authorization`, refreshes 30 s before expiry, and on 401 `UNAUTHENTICATED` refreshes once and
  retries once. Refresh is single-flight (plus Web Locks across tabs; without Web Locks a 401 refresh is tried once
  more, since another tab may have just rotated the shared cookie). A refused refresh signs the user out; a network
  error, 429 or 5xx keeps the marker. 401 `LOGIN_REQUIRED` opens the login prompt. 403 `ACCOUNT_BANNED` on refresh
  signs out with 「账号已被封禁」. Logout clears the local session whatever the server answers (CI-B-033).
- Other tabs (`storage` event on `yt.session_user`): removed means a logout, so they sign out; a guest tab follows a
  sign-in with one refresh; a signed-in tab refreshes only when the id changes (account switch). A plain rotation
  writes the same id and triggers nothing, so two tabs never refresh each other in a loop.
- Tests seed a signed-in reload with `rememberSession()` (`src/test/users.ts`); the mocked refresh plays the cookie.
  The browser tests (`e2e/support.ts`) register through `page.request`, so the cookie lands in that browser context.
- Login, register and refresh never carry a bearer token. `?redirect=` accepts same-site paths only.
- `/login` and `/register` are laid out as the owner's prototype `docs/prototype/Login.dc.html`
  (`src/components/auth/AuthFrame.tsx`): on the left 「先看证据，再下判断」, one line on the community, the box
  「不登录也能浏览说法。投票、提交证据、发起悬赏、举报需要登录。」 and the note on certification; on the right the
  登录 / 注册 switch (two links in a `nav`; they change the route, keep `?redirect=`, and open in a new tab on a
  modified click), the fields, the button, and an error under the button. The form column is a region named by a
  heading read only by screen readers. The password label is 「密码」 with the prototype's 「至少 8 位」 as help text
  (so the accessible name equals the visible label). The contract wins over the prototype: register keeps
  two contact fields (邮箱, 手机号) as `RegisterRequest` has them, and success still goes back to `redirect` instead
  of a success panel; the verification code, the agreement box, password reset and the admin entry are not in the
  contract and are not built (CI-D-008). Tests: `src/pages/authPrototype.test.tsx` (layout) and
  `src/pages/auth.test.tsx` (behaviour).

## Claims (FR-CL-1, FR-CL-2, FR-CL-3)

- `/`, laid out as the owner's prototype `docs/prototype/Home.dc.html`: 「查一查，这件事核实了吗」, the two search boxes
  (「按说法关键词搜索」, 「按网页地址查找」), 「排序：热度 / 最新」 while browsing, then the list (one row per claim:
  title, state badge, the row line below, never vote numbers) under a heading, and a side column: the guide box
  with 「发起核实」 and the 悬赏广场 box. The view is in the address (`?q=`, `?url=`, `?sort=new`, `?filter=`, `?page=`).
  - 热度 (default): `getHotClaims`, the server's order, 20 per page, at most 5 pages; 最新 (`?sort=new`):
    `searchClaims` without a keyword (the contract's "latest"), no page cap. Both refetch every minute; empty →
    「暂时没有热点」 / 「还没有说法」.
  - Keyword (`searchClaims`, `?q=`, trimmed, 1 to 100 characters; an empty keyword sends nothing; records
    `search_submitted` with length and count only): heading 「匹配到 N 条说法」 (no number when `total` is null,
    E36); no result → 「没有找到和“…”相关的说法」 and the guide box outlined, 「没找到？发起一次核实」, with the keyword
    as the draft title. The sort switch is hidden: search results are in relevance order.
  - URL (`lookupClaims` with `url` and `domain_hash`, `?url=`; must start with http or https, else 「请输入完整网址」):
    exact 「这个网页已关联 N 条说法」; related 「这个网页还没有关联说法，以下是可能相关的」 (with similarity); none
    「这个网页还没有关联说法」 + 「暂无说法」; related and none outline the guide box with the URL as source;
    unverifiable 「暂不核实」, and no guide box when `can_create` is false (E56).
    `similar_unavailable` (CI-B-036 (1)) on a none answer: 「这个网页还没有关联说法」 + 「可能相关暂时不可用，请稍后重试」
    with 重试 (not 「暂无说法」), and the guide box is not outlined; that answer is not kept for the default 30 s,
    so coming back to the URL asks again.
  - 悬赏广场: `listBounties` with `page_size=3` and no `status` (every state, newest first): title (cut at 40),
    「N 积分 · 状态」, 「查看全部悬赏」. A failure there shows one line and never hides the claim list.
  - Each result kind returns its two columns from the same place in the tree in every state, so the side column is
    not remounted when an answer arrives (a remount would drop a click on 「发起核实」 made during loading).
  - State filter 「全部 / 尚无定论 / 暂定 / 定论」 (CI-C-010 (1)) above the list, while browsing and on a keyword
    search: sends `verdict_filter` (none, `open`, `provisional`, `final`) to `getHotClaims` and `searchClaims`, kept
    in `?filter=` (an unknown value is 全部), and every change (filter, sort, new keyword) returns to page 1; the
    sort and the keyword are kept, a URL query drops it (`lookupClaims` has no such parameter, so the row is hidden
    there). An empty first page under a filter reads 「当前筛选下没有说法，换一个状态试试。」 (on a search the guide box
    is then not outlined: matches in other states are not known).
  - Row line (CI-C-010 (2)(3)): 「领域 · 关联网页 N 个 · 今日新增 N 人参与、新证据 N 条」 when `sources_count`,
    `recent_participants` and `recent_evidence` are all present (the last 24 hours); otherwise
    「领域 · 证据 N 条 · 评论 N 条」. The prototype's header links 社区规则, 评审, 通知, 我的主页 come with their pages.
- `/search?…` redirects to `/` with the same query (old links keep working); the top navigation has no 搜索 item.
- `/claims/new` (login only, trigger `create_claim`; reached from the top navigation, the hot list and search):
  title, domain, optional URL. While the user types, after a 400 ms pause, the page runs the existing lookups
  (`searchClaims` for the title, `lookupClaims` for the URL) and lists what they find above the submit button
  (「已有相似说法，先看看」, E30); the button then reads 「仍然发起」. A submit before the title lookup answered
  waits for it and stops if it found anything. A URL answer with `similar_unavailable` (CI-B-036 (1)) adds
  「可能相关暂时不可用，请稍后重试」 with 重试 under the list, and is not kept for the 60 s the other answers are.
  waits for it and stops if it found anything. A failed lookup never blocks creating; the server rule is
  unchanged. One `Idempotency-Key` per content; a retry of the same content reuses it. Laid out as the prototype
  `docs/prototype/Create.dc.html`: the `h1` 发起核实 and its line, then two columns. Left: 说法标题 (one line, with
  「N / 120，至少 5 个字」 under it; N, the field check and the typing limit all count characters (code points) after
  trimming, as the server does; Enter in the title submits, where the old text area took a line break), 领域 as nine
  buttons in one group (`aria-pressed`; `aria-invalid` and the error text on a failed check; they wrap on a phone,
  so no select is needed), 网址（可选）, the E30 notice (each claim with
  「领域 · 状态」 on the right), the full-width button, the server's refusal under it, then the rule line 「发起即表示
  遵守社区规则：不涉及人肉搜索或他人隐私。」 (社区规则 is plain text until a rules page exists). Right: 「发起之后」 (four
  steps; step 1 says 「登录用户」 where the prototype says 「任何人」, because every write needs a login) and 「怎样写
  标题」. Not built: the prototype's 「演示用：填入示例」 (a demo control) and its success line (the page opens the
  new claim instead).
- `/claims/:id`, laid out as the owner's prototype `docs/prototype/Claim.dc.html`: a title band (domain · 关联网页 N
  个 · creator · time, the title as the `h1`, the verdict tag), then two columns. Main column: 「投票后显示 AI 总结和投票
  统计」 for a reader who could vote credibility and has not, the AI summary after the vote, then the tabs 「事实证据
  N」 and 「观点 N」 (evidence and comments), each list with its write form below it. Side column: 「你觉得它是真的吗？」
  (three buttons; they stay after a vote so it can be changed, unlike the prototype), 「你喜欢这条说法吗？」,
  「投票统计」 with both bars, and the 悬赏核实 box (`BountyCard`). What the prototype shows and the contract lacks is not
  built (CI-C-008). The bars appear only when the server sends `stats` (after a credibility vote, or for
  the creator); the credibility heading says 「可信度 · N 人」. Credibility bar (CI-O-003) = three parts 可信 / 部分可信 / 不可信 in the theme's success, warning and
  error colours, each count ÷ the sum of the three, whole percentages that add up to 100 (largest remainder; a part
  with votes never shows 0 %), each with its count; 0 % each and 「还没有可信度投票」 when the sum is 0; a missing
  `partly_credible_count` (older server) counts as 0. Like bar = `like_count` ÷ (`like_count` + `dislike_count`)
  (CI-O-002), 0 % when both are 0, kept in 1–99 when both are positive, drawn as two parts 喜欢 / 不喜欢 under
  「喜爱度 · N 人 · 喜欢 ÷（喜欢 + 不喜欢）」, each part with its count. When the server
  sends no `dislike_count` (older server) the like bar is `like_count` ÷ `participant_count` as before (CI-C-002 (1)):
  rounded and kept in 1–99, with the like count; 「还没有人投票」 and no number when `participant_count` is 0. Before that: the vote buttons and no number anywhere. Evidence and comments are separate lists with
  separate counts and 「加载更多」. All text is plain text; an evidence source or material is a link only when it is
  http(s), opened with `rel="noopener noreferrer"`. 404 (missing, or folded and not yours) → 「说法不存在」; the
  author of a folded claim sees a notice. 评审记录 (FR-RV-2, `listClaimReviews`, `components/claim/ReviewRecord.tsx`) is
  the last block of the side column, where the prototype has 结论记录: the closed panels in the server's order
  (newest round first), per panel 「第 N 轮评审 · 结果：属实 / 不实」 or 「未形成结论」 (C3) and when it closed, per vote
  the nickname (a link to `/users/:id`), the decision (属实 / 不实 / 证据不足), the signed reason as plain text and
  the vote time. Guests read it. Nothing at all while loading, without a closed panel, or on 404 (folded); another
  failure shows 「评审记录读取失败」 with 重试 under the heading. The prototype's other 结论记录 lines (created, evidence
  received) have no read in the contract, so the heading is 评审记录.
- Lists never show vote numbers (spec 13.2: no statistics before voting).

## Claim page writes (FR-CL-4, FR-CL-5, FR-PL-3)

Components in `src/components/claim/`. Each write is shown only when `allowed_actions` has it (`vote`, `comment`,
`add_evidence`); a guest sees the buttons and gets the login prompt (`vote`, `comment`, and `other` for evidence:
the telemetry enum has no evidence trigger, CI-C-003). Every POST carries an `Idempotency-Key` from
`src/lib/intentKey.ts`: the same body keeps its key until it succeeds, so a retry never acts twice.

- `VotePanel` (`castVote`, `removeLike`): the side column, 可信 / 部分可信 / 不可信 (CI-O-003) and 喜欢 / 不喜欢,
  then the two bars under 「投票统计」, completely separate. The credibility vote can be
  changed to any of the three values; the chosen value is marked (`aria-pressed`) and clicking it again sends nothing. In the like column
  (CI-O-002) pressing the active one sends `removeLike`, pressing the other sends `{kind: like, value}` and replaces
  the vote; 「喜爱度和可信度互不影响」 is always shown, with 「；再点一次取消」 while one is active. On a folded claim its author sees only the active one, to
  withdraw it. All buttons are disabled from the click to the response, and a second click while a
  request is in flight sends nothing (E33). After a vote the claim is read again at once (stats within 5 s). The
  creator gets no credibility buttons on their own claim (CI-B-003 (1)). 409 `CLAIM_FOLDED` (E34) shows the
  message and re-reads the claim.
- `EvidenceForm` (`createEvidence`, `presignUpload`): stance, explanation (1 to 1000), source link and up to 5
  materials (JPEG, PNG, WebP or PDF, 10 MB each). Link or material is required, and a link must start with
  `http://` or `https://` (E31, shown next to the source field); the link is never fetched (E32). Materials are
  uploaded on submit by `src/lib/upload.ts`: presign, then a PUT with the signed headers straight to the object
  store, without the bearer token. An uploaded file keeps its `object_key`, so a retry does not upload it again.
  A file whose upload failed is never part of a request (`src/lib/materialUploads.ts`,
  `src/components/MaterialPicker.tsx`): it shows its message with 「重试」 and 「移除」, and the form refuses to
  submit (「有材料上传失败，请重试或移除」) until each failed file is retried or removed. A 400 on
  `material_keys` (invalid, expired or used) shows the server's message and marks the files failed the same way.
  Server field errors go next to their fields.
- `CommentForm` (`createComment`): 1 to 500 characters, trimmed; comments never go into the evidence list. On the
  page they are the 「观点」 tab (spec FR-PL-2's word), each marked 「观点，不计入定论」 as in the prototype.
- `TipBox` (`tipEvidence`, FR-CL-6): under each active evidence item, 「打赏」 and 「已收到打赏 N 积分」 (`tips_total`).
  The row opens with 10 / 20 / 50 (20 chosen), 「确认打赏 N 积分」 and 「可用积分 N。积分直接转给对方，不影响信誉分，打赏
  后不可撤回。」; the wallet is read only when the row opens. More than the available points: 「积分不足，还差 N 积分」 and
  nothing is sent; a server `INSUFFICIENT_BALANCE` re-reads the wallet. The same evidence and amount keep their
  `Idempotency-Key` until success; after a result that is unknown (network error or 5xx) the amount is locked until a retry settles it (「上次结果未知，请再次确认（不会重复打赏）」), so changing it and back cannot tip twice; a 4xx unlocks it. The local balance check uses only a finished fresh read. A double click is one request. The author never sees 「打赏」 on their own evidence
  (the server says 403); a guest gets the login prompt (trigger `other`, no `tip` value in the telemetry enum). After
  a tip the evidence list and the wallet are read again. Refused tips (CI-A-016 (4)): 409 `CLAIM_FOLDED` and 403
  `FORBIDDEN` with `details.reason` = `author_not_tippable` show the server's message in the box (without a message:
  「该证据的作者不能接受打赏」), the row stays open and nothing is read again (a re-read would remove a folded item and
  the message with it). The button is never hidden by guessing whether the author is an AI account.
- `BountyCard` (`getBounty`): the prototype's 「悬赏核实」 box. A signed-in reader sees the first of
  `ClaimDetail.bounty_ids`: 「悬赏核实 · N 积分」, its acceptance criteria and status, 「查看悬赏」, and 「共 N 个悬赏」
  when there are more. A guest sees 「这条说法有 N 个悬赏」 and the link, and nothing is requested (`getBounty`
  needs a token). No bounty: 「还没有人悬赏核实这条说法」 with 「发悬赏」 (`BountyEntry`), or no box at all without
  `create_bounty`.
- `AiSummaryCard` (`getAiSummary`): requested only for a signed-in user who has cast a credibility vote (or when
  the server sets `ai_summary_available`); before that nothing is requested or shown (E58), and a 403 is treated
  the same way. While the server makes the summary it answers 503 `AI_UNAVAILABLE` with `Retry-After`: the card
  shows 「生成中」 and asks again after that many seconds (at least 1 s), at most 5 times per request (CI-B-013 (2));
  in a background tab the retry waits for focus and the card keeps 「生成中」. Retries used up, a 503 without
  `Retry-After` (the model is down: no automatic retry), any other 503 code, or any other failure show 「AI 暂不可用」
  with 「重试」, while the rest of the page works (E57). A summary already shown stays on screen, with the state
  above it, while a newer one is being made or cannot be had. Plain text, with the evidence count and the
  note 「AI 只整理证据，不判断说法真假。」 The side panel shows no AI summary (FR-PL-2, thin client), so it has
  no retry to add. The query is `useAiSummary`, held by the page, because the evidence list needs it too.
- Summary references (CI-C-008 (9), `src/lib/summaryRefs.ts`): where `AiSummary.references` is present, each marker
  `[n]` of the summary that has an entry is a link (`href="#evidence-<id>"`, the URL is not changed). A click opens
  the 「事实证据」 tab, loads further pages until the item is there, scrolls it into view and marks it for 2 s
  (`data-marked`, the theme's warning background). Each evidence item shows its numbers 「[1]」 before the author;
  an item whose page is not loaded yet shows its numbers once loaded. A marker without an entry (or `[01]`) stays
  plain text; an id that is in no page is given up silently. No `references` (older summaries): the text as before,
  no numbers. Before the credibility vote there is no summary, so no numbers either (E58).

## Wallet, top-up and bounties (FR-AC-3, FR-BT-1)

Points are whole numbers everywhere; every amount is integer arithmetic (`src/lib/points.ts`). Number inputs have
no `min`, `max` or `precision`: Ant Design's `InputNumber` would silently change 9 to 10 or 10.5 to 11 on blur,
so the value stays as typed and the field rule refuses it.

- `/wallet` (login only): available and frozen points (`getWallet`), entries to top up and to publish, and the
  ledger (`listLedger`) newest first with 「加载更多」. Accounts are credit-normal (conventions §3): a credit is
  `+`, a debit `−`; each line says 可用 or 冻结.
- Reconciliation freeze (CI-A-037 (7), contract 50): while `Wallet.frozen_by_reconcile` is true the wallet shows the
  contract's message 「账户积分正在核对，暂时不能使用积分，请联系客服」 and that income still arrives. When
  `createBounty`, `tipEvidence` or `createShopOrder` answers 403 `ACCOUNT_FROZEN`, the server's message is shown where
  that flow shows its other refusals (the publish alert, the tip note, the shop note; no 去充值) and the wallet is
  read again. Tests: `wallet.test.tsx`, `bounty.test.tsx`, `claimPrototype.test.tsx`, `shop.test.tsx` (`ACCOUNT_FROZEN`
  in the test name).
- `/wallet/topup` (login only): quick tiers 10, 50, 100, 500 CNY (default 100) or another whole amount 10 to 5000
  (E42); 1 CNY = 10 points. 「确认支付」 calls `createTopup` with an `Idempotency-Key` and is disabled until the
  answer. The order id goes into `?order=`; the page shows 「去支付」 (the order's `pay_url`, resolved against this
  site, http(s) only, new tab) and reads `getTopup` every 3 s while `pending`, also in a background tab (the user
  is paying in the gateway tab). `paid` → 「已到账 N 积分」 and the wallet is read again; `closed` → 「订单已关闭」,
  nothing credited (E44). The website never calls `topupCallback`: it is signed with the gateway secret, which only
  the server side holds. The gateway page behind `pay_url` does not exist yet (CI-038 (1), CI-C-004).
  Laid out as the prototype `TopUp.dc.html` (`topupPrototype.test.tsx`): heading 「积分充值」 with 「返回个人主页」
  (`/users/<own id>`); main column 「当前可用积分 N」 (`getWallet`; a failed read shows 重试 and does not block the
  order), 「选择金额（1 元 = 10 积分）」 and the tiers (a labelled `radiogroup`), the other amount 「充值金额（元）」
  with 「10 到 5000 的整数」 as its description, 「支付方式」 (the mock gateway only), the sentence 「积分只能在平台内使用，
  不能提现，充值后不可退款。」, 「确认支付」, the error under it; right column 「订单摘要」 (「充值 ¥N，获得 M 积分」,
  「支付后余额：B 积分」; only while choosing), 「充值记录」 (a link to `/wallet`: the contract has no list of top-up
  orders) and the prototype's note (its last sentence in E44's words, CI-D-009 (7)). Following an order keeps the frame and
  does not read the wallet. Not built (CI-D-009): 支付宝 / 微信支付 /
  银行卡, the tick box before paying, a list of top-ups; the labels 「N 元」「其他金额」「确认支付」 stay, so
  `wallet.test.tsx` passes unchanged.
- `/bounties`, 悬赏广场 (guests too), laid out as the prototype `Plaza.dc.html`: 「待接单」 by default (PRD 13.4),
  newest first, 20 per page. State buttons 「全部、待接单、进行中、待验收、已完成」 plus a 「其他状态」 picker
  (`?status=`, `all` for every state), the domain (`?domain=`), 「核实方式：不限 / 真人核实 / UTrust AI」 (`?mode=`,
  sent as `mode`) and the button 「排序：最新发布 / 赏金从高到低 / 截止时间最近」 (each click steps to the next order;
  `?sort=reward_desc|deadline_asc`; the page opens with no `sort` sent, the server's default newest first,
  CI-C-011 (1)(2)); every change goes back to page 1, and the order is not a filter. Each row: claim
  title (cut at 40, the link to `/bounties/:id`, login only: a guest gets the prompt, trigger `bounty_detail`), the
  state, 「领域 · 剩 N 小时截止 · 发起人 X」 (whole days from 48 hours; 「等待发起人验收」 while 待验收), 「由真人核实，需要 X
  领域信誉 ≥ N」 or 「由 UTrust AI 核实」 with the deadline, the reward, and one button: 「接单」 (open, human; a
  confirm, then `takeBounty` through `useBountyAction`, so the server's refusal E49 to E51, E59, E60 is shown under
  the row; a guest gets the prompt, trigger `bounty_take`, CI-C-011 (6)), 「AI 自动处理」 (open, UTrust AI: says a person
  cannot take it, no request), else 「查看详情」; after a take 「去提交证据」. A row that leaves the list when it is
  read again (taken under 「待接单」, E49) keeps its answer above the list. Answers belong to one user and one view:
  another filter or page, a sign-out or an account switch clears them, and an answer that arrives after a sign-out
  or an account switch is dropped. Refusals are `role="alert"`, a take `role="status"`. Side column: 我的核实信誉 (`UserMe.reputation` of the
  session, domains with a score, highest first; a guest sees none, FR-AC-8), 接单规则, 「发起悬赏」. No bounty at
  all → 「暂无悬赏」 and 「发起悬赏」; none under a filter → 「没有符合条件的悬赏。换一个状态、领域或核实方式试试。」 Not
  shown until FR-BT-8 (CI-C-011 (3)): the poster's service rating.
- `/bounties/new` (login only), 发起悬赏 laid out as the prototype `Bounty.dc.html`: heading 「发起悬赏核实」,
  「关联说法：…」, 验收标准, 谁来核实 as two cards (真人核实 / UTrust AI with the prototype's hints), 悬赏积分 and
  截止时间 side by side, the optional threshold, the cost line, the pledge checkbox 「不涉及人肉搜索或他人隐私，遵守社区规则」
  (client only, never sent; publishing is refused until it is ticked), the button 「冻结 N 积分并发布（另收 F 积分发布费）」
  (N = reward + hold for 真人核实, the reward for UTrust AI; 「冻结积分并发布」 until the reward and the wallet are known),
  and the column 「发布之后」 in the PRD's words. Not built (CI-C-012): 「你想查清什么」, the prototype's sentences on a
  share for investigating takers and on publishing the conclusion at once. The claim from `?claim_id=` (the claim page's 「发悬赏」, shown when
  `allowed_actions` has `create_bounty`; a guest gets the prompt, trigger `bounty`) or picked by keyword search.
  Acceptance criteria 10 to 500, reward 10 to 10000 (E45), deadline 24 h to 30 days ahead, default 72 h (E46,
  `datetime-local` filled in Beijing time whatever the browser's time zone, as every time on the pages, CI-C-004 (3);
  sent as UTC), mode human (default) or UTrust AI, optional threshold
  0 to 100 (empty → the server's tier). The cost line shows reward + fee + floor(reward × percent / 100) hold
  (human only, CI-022) against `available` (read fresh), with the fee and the percent from `Wallet.bounty_fees`
  (CI-C-004 (4); 1 and 20 while a server does not send the field). A cost above the balance is only a warning,
  because the balance can change before the request arrives: the server alone decides E1. The server's
  409 `INSUFFICIENT_BALANCE` (E1, E48) shows its `required` and `available` with a top-up link; 429
  `DAILY_PUBLISH_LIMIT` (E47) its message. One `Idempotency-Key` per content. Records `bounty_form_opened` with
  `entry` from `?from=` (`claim_page`, `hall`, `wallet`, else `direct`). On success it opens the new bounty.

## Bounty page (FR-BT-3, FR-BT-4, FR-BT-6, FR-BT-7)

`/bounties/:id` (login only) reads `getBounty` and shows the card, the acceptance criteria, the poster and taker,
the compensation hold and its state (to the two parties), the submissions with their AI precheck result and
reasons, the reject reason and the timeline. All user and AI text is plain text. Components in
`src/components/bounty/`, rules in `src/lib/bountyRules.ts`.

- Laid out as the owner's prototype `docs/prototype/Detail.dc.html` (poster) and `DetailTaker.dc.html` (taker):
  the role banner 「你正在以【发起人】视角查看，只能执行发起人自己的动作」 (poster and taker only), a header (the
  claim title as the `h1`, 「悬赏 N 积分（已冻结 / 已处理）· 关联说法：…」, 验收标准, 「你是发起人 / 接单人」, then the
  card facts: domain, mode, poster, taker, deadline, threshold, publish time, the hold), the progress bar (待接单 →
  进行中 → AI 初审 → 待验收 → 已完成; 验收不通过 and 仲裁中 inserted once reached, the last step then 「结束」 since
  it can still end as 已完成 or 已退款; an ended bounty shows the states its timeline went through, in flow order and
  once each, then the end state), one panel for the current state (its name, one sentence for the viewer's side,
  the submitted evidence or 「还没有提交」, 「发起人不通过的原因：…」, the viewer's actions, or
  「现在轮到接单人 / 发起人 / 系统，你暂时没有可执行的动作」 when the server allows nothing and it is not the
  viewer's turn; 「去仲裁页陈述或查看调解方案」 in arbitration, 「查看仲裁」 after it), then 操作记录 from the timeline. The per-state rules
  are in `src/components/bounty/bountyProgress.ts`; numbers come from the contract only (the hold's split is
  decided at payout and not computed here). The contract wins over the prototype (no separate 「已退回」 state, a
  reopen after the third failed precheck, the state names of `bountyLabels.ts`); what the prototype shows and the
  contract lacks is not built (CI-D-007). Tests: `src/pages/bountyDetailPrototype.test.tsx`.
- The poster's and the taker's views (FR-BT-10): the page offers only what `allowed_actions` lists, so each side
  sees its own actions and never the other's. `src/pages/bountyRoleViews.test.tsx` (`describe('FR-BT-10 …')`) renders
  every state × role (9 × 3) with what the GET sends today (`AllowedActions` narrowed by `viewerActions`), plus cases
  the server narrowed (after the deadline, after `due_at`, an excluded taker), checks the exact set of controls, the banner, and
  that a third user gets no party data; a guest gets the login prompt and no control at all.
- 「接单条件：<领域>信誉 N，门槛 M，满足 / 不满足」 (CI-D-007 (4)) under the header, before taking: a signed-in reader
  who is neither poster nor taker, an `open` `mode=human` bounty, `min_reputation` above 0. N is the reader's score
  in the claim's domain from the session's `UserMe.reputation` (read at sign-in, no extra request; a missing domain
  is 0); 满足 means N ≥ M, as E50. It is a hint: the server still decides on 接单 (E50). Rule: `takeCondition` in
  `src/components/bounty/bountyProgress.ts`.

- `allowed_actions` means "would succeed if called now" (CI-A-012 (2)): the server applies the state, the role,
  the deadline and `due_at`, and leaves out actions without an endpoint, so the page adds no guesses of its own.
- Only the actions in `allowed_actions` are shown, so each side sees only its own buttons (the server still
  answers 403 for the other side's call). Take, cancel, accept, accept result and request arbitration ask first
  (Popconfirm).
- `useBountyAction`: one request at a time, an `Idempotency-Key` per intent. The key is kept for a retry only when
  no definitive answer came (network error, 5xx, `REQUEST_IN_PROGRESS`); after a success or a 4xx the next click
  gets a new key, so the server never replays an old refusal. A success re-reads `['bounties']` and the wallet; a
  404 or any 409 re-reads the bounty, so E49 「已被接走」, E53 and E55 (the 48-hour job came first) end on the
  state that won.
- Take (FR-BT-3): the server message for E49, E51, E59, E60, `TAKER_EXCLUDED` (E61) and
  `BOUNTY_DEADLINE_PASSED`; E50 shows how many points are missing from `details {required, current, missing}`.
- Submit (FR-BT-4, FR-BT-5): 1 to 10 items (the add button stops at 10), each with stance, explanation and a
  http(s) link or up to 5 materials, at least one (E52, checked on submit from the submitted values), and an
  optional note up to 1000. Materials are uploaded like claim evidence (`src/lib/upload.ts`), with the same
  failed-file rule (「重试」, 「移除」, no submit while one has failed; a 400 on `evidence[i].material_keys` marks
  that item's files failed with the server's message). Server field errors
  such as `evidence[1].source_url` go next to that item. The deadline is the server's (E53). After a failed
  precheck the taker sees the reasons, and 「还可提交 n 次」 only when `allowed_actions` has `submit`.
  Submitted materials are download links for the poster and the taker (`SubmissionEvidence.materials`, links
  valid 15 minutes, CI-C-005 (1)); a server that sends only `material_keys` gets 「材料 n 个」.
- Accept / reject (FR-BT-6): the reject reason needs 10 to 500 characters; under 10 the button is disabled and
  「已输入 n 字」 shows. The due time says that 48 hours without action counts as accepted.
- Accept result / request arbitration (FR-BT-7): the due time says that 48 hours without a reply counts as
  accepting; after an arbitration request the page links to `/arbitrations/:id` (its page comes in a later PR).
- Anyone else sees the card only outside 待接单 (spec 13.4). 404 → 「悬赏不存在」.
- 「AI 核实过程」 (FR-BT-11, `AiProcessPanel`): a submission with `ai_process` shows 「搜索 N 次 · 阅读 N 个来源 ·
  采用 N 个 · 放弃 N 个」 (放弃 = the length of `sources_dropped`; 「至少 20 个」 at the contract's maximum of 20,
  CI-C-018), each dropped source with its reason in words
  (无法打开、与问题无关、内容对不上、重复、质量低), how the run ended and how long it took. Every URL is plain text,
  never a link (CI-D-015 (6): a dropped source can be an attacker's address). No `ai_process`: no panel.

## Profile page (FR-AC-7, CI-O-004)

`/users/:userId` (guests may read it) is laid out as `docs/prototype/Profile.dc.html`: the nickname, 「认证：……」
and the tab row in the prototype's order. The own page (signed-in user = `:userId`) has all seven tabs; another
user's page and a guest see only 「公开主页」, and `?tab=` is ignored there. Tab and pages live in the address
(`?tab=created|records|favs|notice|mine|shop|arb`, `?page=`, `?cpage=` for 我发起的说法, `?apage=` for 我参与的仲裁).
Helpers in `src/lib/profileLabels.ts` and `src/lib/myLists.ts`; lists in `src/components/profile/ProfileLists.tsx`.
The own page also has 「设置」 and 「仲裁」 right of the name (real links: a plain click stays in the app, a ctrl- or
middle-click is left to the browser).

- 「认证：……」 comes from `certification_details` (「实名认证 · 领域认证：健康」); the deprecated `certifications` only
  when a server does not send the details (CI-B-025 (2)).
- 「仲裁」 (FR-AC-7): clickable only when `listMyArbitrations?role=arbitrator&page_size=1` has a row; it opens the view
  `?tab=arb`, 我担任仲裁员的案件 (not in the tab row: the prototype's target screen is not in the repository,
  CI-C-017 (4)). Otherwise greyed but focusable (`aria-disabled`, the reason 「没有被指派给你的仲裁案件」 as its title
  and description; a press does nothing). Red dots from `getMe` (`arbitrationDots` in `src/lib/myLists.ts`,
  CI-C-017 (5)): `pending_as_arbitrator` > 0 on 「仲裁」, `pending_as_party` > 0 on 「我的记录」 (absent = 0); while
  a server sends neither field, `pending_arbitrations` > 0 puts the dot on 「仲裁」 only. No list is read for the
  dots; the one-row `role=arbitrator` probe stays, because only it says whether the entry is clickable. Another
  user's page and a guest ask nothing for it.
- 公开主页 (`getUserProfile`): 分领域核实信誉, one bar per domain with a score above 0, highest first; the counts
  `claims_count`, `evidences_count`. A 404 is the 404 page.
- 我发起的 → 「我发起的说法」 (`listMyClaims`: title link, the verdict chip or 「已折叠」, 「证据 N 条 · 观点 N 条」) and
  「我发起的悬赏」 (`listBounties?mine=posted`); 我的记录 → 「我参与的仲裁（当事人）」 (`listMyArbitrations?role=party`:
  the claim title links to `/arbitrations/{id}`, 「待你处理」 when `pending`, the state, kind, own role and the
  deadline) and 「我的悬赏接单」 (`mine=taken`). A bounty row is the claim title (link to the bounty), a 5-step bar,
  the flow line (posted only) and 「当前：<state>　N 积分」. 20 per page; every query key carries the user id.
  `ArbitrationPage` has `total` and no `has_more`, so its 下一页 uses `page × page_size < total`.
- 我的账户 (`getWallet`): available, 冻结中, 去充值 and the rule line; the entries stay on `/wallet`.
- 我的收藏: the favourite lists below.
- 积分商城: the shop panel below.
- 服务评价 on 公开主页 and 验收后评价回访 on 我发起的: the ratings below.
- Everything else (历史贡献, 我的评论) shows its heading and 「即将开放」; what each needs is in CI-D-010.
- Tests: `src/pages/profilePrototype.test.tsx`, `src/pages/profileData.test.tsx` (`describe('FR-AC-7'`); screenshot
  cases `web-profile-*` in `screens/cases.ts`.

### Ratings (FR-BT-8, CI-O-008)

- `RatingCard` (`src/components/bounty/RatingCard.tsx`, rules and words in `src/lib/ratingRules.ts`), the card
  验收后评价回访 of `Profile.dc.html`, on the bounty page of a party and in the profile. State from `BountyDetail`
  only (`ratingState`): `rating_closes_at` in the future and `my_rating` null → the form (five star buttons
  `N 星` with `aria-pressed`, 「补充评价（选填）」 up to 500 characters, 「提交评价」, 「评价截止 <time>」; no star →
  「请先打分」); `my_rating` → 「已评价 N 星，谢谢反馈。」 and the own comment; window over without one → 「评价期已于
  <time> 结束，你没有评价。」 and no form. `their_rating` is shown when sent; until then 「对方的评价在双方都评价后，
  或评价期结束后显示。」, after the window 「对方没有在评价期内评价。」; the poster of a `mode=ai` bounty reads 「UTrust AI
  不评价发起人。」. Not a party, not completed, or the three fields absent (older server): no card.
- `rateBounty` runs through `useBountyAction` (kind `rate`): one request at a time, an `Idempotency-Key` per
  intent; any 404/409 reads the bounty again and the server's message stays under the card. The prototype's tag
  chips and 「回访：证据解决了你的问题吗」 are not in the contract (CI-C-019 (1)).
- Profile, 我发起的: `PendingRatings` (`src/components/profile/PendingRatings.tsx`) reads
  `listBounties?mine=posted&status=completed` (3 rows) and `getBounty` for each (`BountySummary` has no rating
  fields, CI-C-019 (2)); one card per open window (to rate, or rated and waiting), else 「没有待评价的悬赏。」.
- 公开主页: 「服务评价　4.6 / 5（12 单）」 from `PublicProfile.service_rating` when `count` > 0, else 「还没有服务评价」,
  and 「服务评价与核实信誉分开计算。」.
- Tests: `src/pages/rating.test.tsx` (`describe('FR-BT-8'`; fixtures may rate, has rated, both rated, window
  closed, not a party); screenshot cases `web-bounty-rating-*`, `web-profile-created`, `web-profile-public`.
  `screens/cases.test.tsx` fixes `Date` at the screenshot run's `NOW`, so jsdom draws the same state as Playwright.

### Public result (FR-BT-9, page half; CI-A-031)

- A reader who is not a party (`my_role=other`) gets `BountyDetail.submissions` empty until `result_public_at`, then
  the accepted submission in full. The page decides only from that array (the contract has no public-date field):
  empty → the card and 「提交记录和验收结果只有发起人和接单人能看到。」, no preview of any kind (CI-A-031 (1)); not
  empty → section `public-result` 「公开的核实结果」 with each submission as 「被验收的提交」: evidence, sources,
  materials, note and the AI summary as a party sees them, without the pre-check tag and reasons. Parties: unchanged.
- The last note of the publish page follows `Bounty.dc.html` v1.12: 「完整报告在悬赏完成 30 天后公开，在那之前只有你和
  接单人能看。」
- Tests: `src/pages/bountyPublicResult.test.tsx` (`describe('FR-BT-9'`; non-party before, non-party after, party);
  screenshot cases `web-bounty-visitor-completed-private`, `web-bounty-visitor-public-result`.

### Shop (FR-AC-4)

- `ShopPanel` (`src/components/shop/ShopPanel.tsx`, words and helpers in `src/lib/shop.ts`) on `/shop` (login
  only) and in the profile tab 积分商城, laid out as that tab of `docs/prototype/Profile.dc.html`: on the left 可用积分
  (`getWallet`), the rule line 「兑换只花积分。核实信誉分不能兑换，也不能购买。」 and the answer of the last press; on
  the right the items of `listShop`, two per row, each with its description, 「不限量」, the price and 「兑换」; below,
  兑换记录 (`listShopOrders`, 20 per page, `?page=` in the address): 「<time>　兑换「name」　−price」, the name from
  `item_name`, else from the item list, else 「商品」.
- `createShopOrder`: one request at a time (every 「兑换」 is disabled while one is in flight, so a double click is
  one order) with an `Idempotency-Key` per item and intent: a 5xx, `REQUEST_IN_PROGRESS` or a lost connection
  keeps that item's key (also across a press on another item), says the result is unknown and reads the balance
  and 兑换记录 again, so pressing again cannot order twice; every other answer ends the intent. 兑换记录 pages by
  `has_more`, or by `total` when a server leaves `has_more` out (it is optional in `ShopOrderPage`). Success: 「已兑换「name」，扣除 N 积分」, the balance and 兑换记录 are read again and the list
  goes to page 1. E1 `INSUFFICIENT_BALANCE`: the server's message with 「去充值」 (`/wallet/topup`) and the balance
  read again. The page never checks the balance itself.
- Tests: `src/pages/shop.test.tsx` (`describe('FR-AC-4'`); screenshot cases `web-profile-shop`, `web-shop-ordered`,
  `web-shop-insufficient`.

### Favourites (FR-CL-7)

- `FavouriteButton` (`src/components/FavouriteButton.tsx`): 「收藏 / 已收藏」 right of the verdict on the claim page
  and right of the title on the bounty page, filled and `aria-pressed` when saved, with 「已收藏，可在个人主页查看进展
  （进度）」 after a save. The claim page starts from `ClaimDetail.my_favourite_id`, the bounty page from
  `BountyDetail.my_favourite_id` (CI-C-017 (1)); either page is read again after a change. Where a server does not
  send the field yet, the button starts at 「收藏」 and a save of a saved target returns the existing row
  (CI-B-023 (2)). `addFavourite` carries an `Idempotency-Key` kept until a definitive answer; a 404 on
  `removeFavourite` counts as removed; one request at a time; an answer for another user is dropped. A guest gets
  the login prompt (trigger `favourite`, CI-C-017 (2)).
- `FavouriteLists` (`src/components/FavouriteLists.tsx`) on `/favourites` (login only) and in the profile tab
  我的收藏: one `listFavourites` page (20) split into 收藏的说法 and 收藏的悬赏, a row is the `title` as a link, 收藏于
  and 取消收藏; no request per row, so the prototype's state chip and progress bar are not shown (CI-C-017 (3)).
- Tests: `src/pages/favourites.test.tsx` (`describe('FR-CL-7'`); screenshot cases `web-profile-favourites*`,
  `web-claim-favourite`.

## Review page (FR-RV-1, FR-RV-2; CI-B-018 (3))

`/reviews` 我的评审 (login only; the user menu links it) is laid out as `docs/prototype/Review.dc.html`. Two views,
kept in the address with the page: 待评审 (default, `listAssignedReviews?status=open`; the tab shows the server
`total`) and 最近结束 (`?tab=closed`, `status=closed`: panels I voted on that closed in the last 7 days, each with my
decision, the claim's state now and a link to its 评审记录). Code: `pages/ReviewsPage.tsx`,
`components/review/ReviewTaskView.tsx`, `lib/reviewRules.ts`.

- Several open tasks are buttons above the workspace (`?task=` picks one; the first by default). The workspace:
  「待评审说法 · 领域 · 请在 … 前提交」 (`due_at`), the claim title (link), the panel rule, then 证据 (`listEvidences`,
  first 50, not numbered: the claim page's [n] are the AI summary's references; more → a link to the claim page) and
  你的结论 on the left, 评审进度 on the right. A later page that became empty keeps 上一页.
- 你的结论: the criterion line 「评审标准：有权威一手来源，且至少 2 条独立证据指向同一结论时，选「属实」或「不实」；否则选
  「证据不足」。」 (CI-B-018 (3)) above the three choices 属实, 不实, 证据不足; the signed reason (10 to 500 characters
  after trimming, code points, with a count line) and 「提交评审」 → `voteReview` with an `Idempotency-Key`.
  Page checks: 「请选择结论」, 「请写明评审理由」, 「评审理由须为 10 到 500 个字」. The key is kept for a retry after a 5xx or a
  network error (「结果未知，请再次提交确认（同一评审任务只记一票）」) and ends at a 4xx; a second click in flight sends
  nothing; 403, 404, 409 show the server message at the top of the page (「评审没有提交：…」, kept there because the
  tasks are read again and the task may leave the list); a server field error goes under its field. Drafts and keys
  are kept per task by the page (`ReviewDrafts`), so switching tasks and back keeps both.
  An answer after a sign-out or an account switch is dropped. After a vote the page says what was submitted and that
  the result and every signed reason go public on the claim page once the panel closes; the next task shows.
- 评审进度 shows only my own state (「你：未提交」 or 「你：已选择，未提交」); the other two reviewers are
  「评审结束前对你不可见」: the contract tells nobody whether or how the others voted before the panel closes.
- Not built from the prototype: the AI 定论条件检查 box and the other reviewers' progress (no contract), the five-way
  choice (the contract has three).
- 申请异议仲裁 (FR-RV-8, E63; `components/review/DissentRequest.tsx`): a 最近结束 row with `can_request_arbitration`
  says 「这次评审是 2:1，你是唯一持不同结论的评审员，可以在 … 前申请异议仲裁。」 (`dissent_until`) and has the button; a
  confirm states the rules (3 arbitrators without the panel and the author, the observation pauses, a statement within
  48 hours or the dissent is dismissed, once per panel, no points). `requestReviewArbitration` with an
  `Idempotency-Key`; 201 opens `/arbitrations/:id`. A 4xx (E63 `DISSENT_WINDOW_CLOSED`,
  `ARBITRATION_ALREADY_REQUESTED`, `FORBIDDEN`) shows the server message, which stays after the re-read list drops
  the button; the key is kept only after a 5xx, a network error or `REQUEST_IN_PROGRESS`
  (「结果未知，请再按一次确认（同一个申请只会受理一次）」). A row with `arbitration_id` links 「查看异议仲裁」 instead. An answer
  after a sign-out or an account switch is dropped. The claim page has the same box above 评审记录 when its
  `allowed_actions` has `request_review_arbitration` (no deadline there: `ClaimDetail` has no `dissent_until`; and
  no case link: after `ARBITRATION_ALREADY_REQUESTED` the claim page shows only the server's message, CI-C-015). A
  201 opens the case only if the reader is still on the page where they pressed.
- Tests: `src/pages/reviewsPage.test.tsx`, `src/pages/claimReviews.test.tsx` (`FR-RV-8`); screenshot cases
  `web-reviews`, `web-reviews-filled`, `web-reviews-closed`, `web-reviews-dissent`, `web-reviews-empty`,
  `web-claim-dissent`.

## Arbitration page (FR-AR-2…6, FR-RV-8)

`/arbitrations/:id` (login only; linked from the bounty page by `BountyDetail.arbitration_id`) shows one case to its
parties and its active arbitrators (`getArbitration`), laid out as `docs/prototype/Arbitration.dc.html`. Code:
`pages/ArbitrationPage.tsx`, `lib/arbitrationRules.ts`.

- Head: 「悬赏仲裁」 or 「评审异议仲裁」, 「你的身份：…」, the hold of a bounty case (「补偿金 N 积分（发布悬赏时已冻结）」), the
  bounty's claim title (link to the bounty) or the claim title (link to the claim), the rules of the kind, the steps
  (已受理 → 双方陈述 → 调解 → 仲裁组裁决 → 已结案; kind `review` has no 调解), and 「当前：… · 截止 …」 with what passing
  the deadline means (E7, E8, E64).
- 陈述: both statements (kind `review`: the applicant's only), plain text. Until the statement step is over a reader
  sees only their own: 「你还没有提交陈述」 / 「陈述期结束后可见」; afterwards 「没有在期限内提交，视为败诉」 for a defaulted
  side. 「我的陈述」 (10 to 2000 characters) → `submitStatement` when `allowed_actions` has `statement`.
- 调解 (kind `bounty`, `mediating`): 「第 n / 3 次调解方案」, the ratio (「接单人分得赏金的 60%，发起人取回 40%」), both
  answers for a party; 「接受调解」 / 「拒绝，继续仲裁」 → `respondMediation` when allowed.
- 仲裁组: each member with 已投票 / 未投票 / 已回避 before the close; after the close each vote and signed reason with
  the nickname (`ArbMember.vote`, `reason`; never `ruling`). An arbitrator: 「你的裁决」 (支持接单人 / 支持发起人, or
  支持异议 / 驳回异议; reason 10 to 1000) → `voteArbitration`, and 「申请回避」 (reason 5 to 500, confirm first) →
  `recuseArbitrator`, after which the page says the case is closed to them instead of reading it again.
- 裁决结果 from `outcome`, `closed_by`, the default flags and `compensation`.
- Every action carries an `Idempotency-Key` kept for a retry after a 5xx or a network error (「结果未知，请再次提交确认
  （同一操作只会生效一次）」) and ended by a 4xx; a 403, 404 or 409 also reads the case again; a second click in flight
  sends nothing; an answer after a sign-out or an account switch is dropped. The answer replaces the case on the page.
- Not built (no contract): the prototype's list of my cases, the AI 证据要点整理 box, the extra evidence link of a
  statement, the 仲裁记录 log, and points in the mediation line.
- Tests: `src/pages/arbitration.test.tsx`; screenshot cases `web-arbitration-statement`, `-mediation`, `-vote`,
  `-closed`.

## Account pages (FR-AC-2, FR-AC-5, FR-AC-6)

- `/notifications` (`NotificationsPage`, also the profile tab 通知): each row shows the server's `title` (else the
  category label, 「悬赏通知」, for a row written before CI-C-016) and `body` as plain text, and the time. With a
  `link` the title leads to the claim, the bounty, `/arbitrations/{id}`, `/reviews` or `/certifications/new`
  (`notificationHref`; an id that is not a ULID gives no link); following an unread row marks it read. 「未读」
  sends `unread_only=true`. The count on the page and the header's red dot come from `UserMe.unread_notifications`
  (`src/lib/me.ts`, `getMe` read again once a minute and after every mark); a server without the field shows no
  dot, and the page counts the loaded unread rows instead.
- `/certifications/new` (`CertificationPage`): the form, 已有认证 (`UserMe.certifications`), and 我的申请 from
  `listMyCertifications` (every status, newest first, 「加载更多」 by `total`), read again after a submit.
  CI-B-030: materials are uploaded with `purpose: "certification"` (evidence uploads send no `purpose`); `domain`
  is sent for 领域专业认证 only; 409 `CERTIFICATION_EXISTS` shows the server's message beside the form, keeps what
  was typed and reads 我的申请 again; a 400 marks the field it names (`domain` only while that field is shown,
  else the alert).
- `/settings` (`SettingsPage`): the role conditions come from `getRoleEligibility` (CI-O-005) with ✓ or ✗ and the
  numbers (`conditionText` in `src/lib/roleEligibility.ts`: 「领域信誉 ≥ 60，目前最高 70（健康）」, 「完成 5 次评审，
  目前 2 次」); `eligible=false` disables 「申请开通」 and lists the gaps under it. The reviewer card adds the two
  postponed conditions in grey with 「认证功能上线后生效」 and no mark. While that read is pending or failed the PRD
  wording stays and the button works; the server decides on the request either way (403 message shown). A switch
  reads the conditions again.
- Tests: `notifications.test.tsx` (`describe('FR-AC-5'`), `certification.test.tsx` (`describe('FR-AC-2'`),
  `settings.test.tsx` (`describe('FR-AC-6'`); screenshot cases `web-notifications*`, `web-certification*`,
  `web-settings-*`.

## Reports and the moderation centre (FR-MD-1, FR-MD-3, FR-MD-5, FR-MD-6; B's features, C supporting)

These are agent B's features; the pages are built against the contract and the mock server, and C flips nothing.
Labels, limits and the stage list are in `src/lib/moderation.ts`; CI-C-021 lists where the prototype and the contract
differ.

- FR-MD-1, 举报入口: `ReportLink` (`src/components/moderation/ReportLink.tsx`) on the claim page — 「举报这条说法」 in the
  header beside 收藏 (shown when `ClaimDetail.allowed_actions` has `report`), 「举报」 on every evidence item and
  opinion except the reader's own (CI-C-021 (9)); a guest gets the login prompt (`trigger: other`). It opens
  `/reports/new?type=…&id=…` with the item's text in the router state.
- FR-MD-1, `/reports/new` (`ReportPage`, prototype `Report.dc.html`): the target box, 「违反了什么规章」 (the seven
  `category` values, required), 「具体说明」 (optional, at most 1000), 「提交举报」 with an `Idempotency-Key` per intent
  (`createReport`). On 201 the page shows 「举报已提交，编号 …」, the ticket's progress and 「去审核中心查看进度」; a
  report on a target that already has one is merged by the server (E16) and the page shows the ticket it answers
  with. 「返回」 goes back in the site, or home when the page was opened directly. Without a valid `type` and `id` the page shows the way to the entries instead of a form.
- FR-MD-6, `/tickets` (`TicketsPage`, 审核中心, in the user menu): 我的工单 on the left; on the right 联系审核团队
  (`contactModerators`: subject 2–100, message 10–1000, checked before sending, `Idempotency-Key` per intent; the
  new ticket's number and due time, then the list is read again), 提交申诉 (where the appeal button is, the rule of
  7 days) and 申请仲裁 (on the bounty page; the centre only points there, PRD FR-MD-6). No prototype screen exists
  for this page (CI-C-021 (5)).
- FR-MD-3, 我的工单 (`listMyTickets`, 「加载更多」 while `has_more`): each row is `TicketProgress` — kind, the server's
  summary, status, the steps 已提交 → AI 初筛 → 人工审核 → 处理结果 → 结案 with `stage` as the current one (all done
  at `closed`), 「提交于」 and, while open, 「处理时限」 (`due_at`), and 「处理结果：…」 when `result` is set.
- FR-MD-5, 申诉 (`AppealBox`, in each row of 我的工单): 「申诉」 only while the server says `can_appeal` (it applies the
  7 days and the one appeal); the form says the rule and takes a reason of 10–1000 characters, sent with
  `createAppeal` and an `Idempotency-Key` per intent. After 201 the list is read again (the appeal is a ticket of its
  own; 「申诉」 leaves the decided one, the message stays). `APPEAL_NOT_ALLOWED` (E21) shows the server's message,
  reads the list again; when the list says `can_appeal=false` while the form is open, the form gives way to the
  notice 「此处理已不能再申诉…」 (with the server's message, if any) instead of vanishing. `/tickets?appeal=<ticket id>` opens that ticket's form (for a link
  in a notification). The reviewer of an appeal is not the original handler (E22): the server's rule, the page only
  says it.
- Tests: `src/pages/report.test.tsx` (`describe('FR-MD-1 …')`, E16 in the test name), `src/pages/tickets.test.tsx`
  (`describe('FR-MD-3 …')`, `describe('FR-MD-6 …')`), `src/pages/appeal.test.tsx` (`describe('FR-MD-5 …')`, E21 in the
  test name).

## Admin console: sign-in and navigation (CI-A-035 (2), (3); CI-A-038; NFR-SEC, a1's feature)

- Session: `src/admin/adminSession.ts`, separate from the website's. The admin access token (aud=admin) is in memory
  only; every call under `/admin/api/v1/auth/` sends `X-YT-Client: web` with same-origin credentials, so the refresh
  token (`yt_admin_rt`) and the trusted-device token (`yt_admin_device`) stay `HttpOnly` cookies the page never sees.
  Local storage keeps only `yt.admin_session` (the admin id): a reload refreshes only when it is there, other tabs
  follow a logout. A 401 `UNAUTHENTICATED` refreshes once (single-flight) and retries once; a refused refresh (the 8
  hours are over: 401; no admin role left: 403 `FORBIDDEN`; banned: 403 `ACCOUNT_BANNED`) signs out and the login
  page says why. The admin client is `adminApi` in `src/admin/client.ts`; admin pages never use `api`.
- `/admin/login` (`src/pages/admin/AdminLoginPage.tsx`): step 1 `adminLogin` (account, password), step 2
  `adminVerify2fa` (6-digit code, and on a device that is not trusted 「信任这台设备」, sent as `trust_device`). 403
  `UNTRUSTED_DEVICE` is explained next to the code field; a wrong code shows the server's message; an ended challenge
  (401 `UNAUTHENTICATED`) goes back to step 1. `?redirect=` accepts console paths only (`safeAdminRedirect`).
- Every other `/admin/*` route is inside `src/admin/AdminLayout.tsx`: the default Ant Design admin layout (no
  prototype, CI-A-038): a sider with the menu from `AdminMe.menus`, a header with the nickname, the role tags and
  退出登录. A guest goes to `/admin/login?redirect=…`; `adminMe` is read on entry, so the menu follows role changes;
  a page outside the menus shows 403 (hiding is cosmetic, the server checks every call); `/admin` opens the first
  page of the menu. **The values of `menus` are not in the contract (CI-C-022)**: the console reads each value as a
  page key, the first path segment after `/admin/` (`tickets`, `content`, `approvals`, `arbitrations`, `users`,
  `ledger`, `config`, `ai`, `audit-logs`). The pages behind the menu are still placeholders; they come after a1's
  PR 2 and the owner's decisions.
- Tests: `src/admin/adminSession.test.ts`, `src/pages/adminAuth.test.tsx` (`describe('NFR-SEC …')`).

## Community rules (社区规则)

`/rules` (`src/pages/RulesPage.tsx`), linked in the header right after 热点, readable by guests, laid out as
`docs/prototype/Rules.dc.html`: the table of contents on the left (「共 13 章 52 条」, counted from the data, and one
anchor link per chapter, `#ch1` … `#ch13`), the text on the right (13 chapters, items numbered 1 to 52 across them,
the table of chapter 10). The text is in `src/lib/rules.ts`, copied word for word from the prototype; when the
owner changes the prototype (item 33 on ratings, `docs/deferred.md` row 50) that file follows; a test compares it
with `docs/prototype/Rules.dc.html` item by item, so a prototype change fails CI until it is copied. Exception (owner brief 2027-01-02 (4) item 4): items
31 and 34 (a) to (e) of prototype v1.14 describe the review of an AI bounty's result (FR-BT-12), which is not built;
the page keeps today's text and the test only checks that the prototype's item starts with it. No request. Tests:
`src/pages/rules.test.tsx`; screenshot cases `web-rules`, `web-rules-chapter`.

## Guest gate (FR-AC-8)

A guest reads `/`, `/search`, `/rules`, `/claims/:id`, `/bounties`, `/users/:id` (`/claims/new` is login only). Every other site page shows the login prompt
instead of its content and sends nothing but `login_prompted`. Write buttons in later PRs use
`useRequireLogin()(trigger, action)`. The personal entry shows 「访客」 and the first 6 characters of `anon_id`, never
points, reputation or a red dot.

```bash
npm ci
npm run lint && npm run typecheck && npm test && npm run build
make mock   # Prism on :4010; `npm run dev` proxies /api, /admin/api and /mock-gateway/ to it (src/devProxy.ts)
VITE_PROXY_TARGET=http://localhost:8080 npm run dev   # proxy to another backend instead (or set it in web/.env.local)
```

`/mock-gateway/` is the dev-only payment page behind a top-up's `pay_url` (CI-A-011 (3)): only the real backend
serves it (Prism answers 404).

## Screenshots (owner, integration 2)

`make screens` (or `npm run screens` here) builds the website and the side panel, serves both with `vite preview`
(`127.0.0.1`, ports 4183 and 4184), opens every case of `screens/cases.ts` in Chromium and writes `docs/screens/<case>.png`:
`web-*` at 1280 px wide, `ext-*` (side panel) at 400 px, full page, clock fixed at 2026-12-24 10:00 Beijing time,
guest id 「fedcba」. The API is answered in the browser by `page.route` from the case's routes (`screens/router.ts`);
the side panel gets a `chrome.*` stub (`screens/chromeStub.ts`: storage in memory, one fixed tab and page). A call
without a fixture fails the case (before its picture is written) and is named. Needs
`npx playwright install --with-deps chromium` once (on Linux `--with-deps` also installs the CJK fonts; without them
Chinese shows as boxes); not in CI yet. Fonts render differently per OS: take the committed pictures on one kind of
host, so a diff shows a page change and not a font change.

Checked without a browser (`npm test`): the router and the stub (`screens/screens.test.ts`), every website case drawn
in jsdom from its own routes with its ready text and no missing fixture (`screens/cases.test.tsx`), and the stub
against the panel's real `localStore` and `readActiveTab` (`extension/src/test/screensChromeStub.test.ts`).

A PR that changes a page adds a case here when the page or state is new, runs `make screens` and commits the PNGs
of the changed pages.

## Browser tests against the whole system (owner, CI-O-011 (4))

Nine specs in `e2e/` walk fixed user paths (the first five below; arbitration, telemetry, the extension and reports
after them) through the pages against the system of `make up`:
`account` (register, 我的主页, log out, log in, a login-only page asks for the login), `claim` (发起核实 with a URL,
vote, comment, back from 我发起的), `search` (find a new claim by a token of the run once it is indexed; the empty
state), `bounty` (two browsers: top-up through the mock gateway, publish, take from the hall, submit, AI pre-check,
accept, both rate) and `shop-certification` (redeem an item; a certification with an uploaded image, then the 409
of an identical one). Run them on the host in the official Playwright image of the version in `package.json`:

```
E2E_BASE_URL=https://<nginx address> npm run e2e
```

Without `E2E_BASE_URL` they are skipped and `npm run e2e` runs the smoke spec against `vite preview` as before; with
it, the smoke spec is skipped (it expects the page without a backend). Rate limit: login and register share the
Nginx zone `yt_login` (10 requests a minute per address, burst 5), refresh is under the guest zone (CI-O-013), all
test users come from one address, and every load of a signed-in page calls refresh. So these runs use one worker and a 10 minute test timeout
(`playwright.config.ts`); `registerByApi` waits on a 429 for its `Retry-After` (Nginx always sends 60 s; 7 s when
absent) and tries again, at most 4 times;
and every reload of a signed-in page goes through `reloadSignedIn`, which loads again after 7 s, at most 4 times,
while the header still shows the guest, and waits before each load until the page's refreshes have answered. A
load that cuts a refresh off no longer signs the user out: the server accepts the spent token again for 10 s
(CI-O-014). **No helper calls `page.route` or `context.route`**: any route turns Chromium's HTTP cache off for the
whole page, and every reload then fetched the site's 30 script chunks again against the per-address Nginx zone
`yt_ip`, until a chunk got 429 (host run of 2027-01-01 14:10); the refresh log is collected with `page.on` events.
`signIn` writes `yt.session_user` with an init script before the site's first script runs, instead of writing it
into a page loaded as a guest and reloading (likely cause of the host run failure of 2026-12-31). Every failure of
`reloadSignedIn` (also a load where neither header appears) lists, in order, each load's document status
(`page 200`) and every refresh (status, `aborted(…)`), then the refreshes still in flight, the marker, the cookie,
whether the app shell rendered, and the page origin. That text comes from `describePage`, which also gives the page
path (ids replaced, no query), which header shows (user, guest or neither), whether the error box `query-error` is
visible and its text, and the page's failed requests: API calls and everything else it loads, such as a script chunk
(status >= 400 or no answer, but not an asset that a load cancelled; method, path shape, status, resource type and
API error code only, recorded by
`watchPage`, which `signIn` and `reloadSignedIn` start), and the requests still open when the wait failed, the
longest-running first (method, path shape, how many seconds, and the status if the answer's head has come). The first
assertion after a reload or a write in the specs runs inside `expectOnPage(page, …)`, which adds that description to
its message, so a missing element says what the page showed instead; so does the submit loop of
`createClaimThroughPage`. **A busy button keeps its name in the specs:** an Ant Design `Button` with `loading` puts its
spinner's label in front of its accessible name (「loading 喜 欢」), so `buttonName` (and the 发起 locator) allow that
prefix (`BUSY_PREFIX`, `e2e/busy.test.ts`); an exact name used to miss the button for as long as the click's requests
ran (host run of 2027-01-01 23:44). No token, cookie value or password is ever in it. The search spec polls the index from a visitor's page, which calls no
refresh. Waiting a minute between two runs still helps. Each run registers its own users (14 in all, 3 of them in the report spec; 13 while that spec skips after its second registration) and makes its
own data, with a token from the time and a random part; nothing but the arbitration spec (below) depends on seed data, and nothing on another spec. Helpers
(`e2e/support.ts`) register through the public `register` route and restore the session from local storage, as a
reload does; the account spec uses the forms. No `/internal/` route, no database or Redis. Each user action is one
`test.step` titled in Chinese, and a failure keeps its trace (`trace: 'retain-on-failure'`): open it with
`npx playwright show-trace test-results/<test>/trace.zip`. Not in CI yet (`docs/deferred.md` row 60).

**Arbitration** (`e2e/arbitration.spec.ts`, FR-AR-1, -2, -3, -5): the poster rejects a bounty whose evidence passed
the pre-check, the taker requests arbitration, the worker assigns 3 arbitrators (once a minute; the spec reloads up
to 150 s), both parties submit a statement and reject the three mediation proposals (70 %, 60 %, 50 %), two
arbitrators vote 支持接单人 with a reason, and both parties see the result with each signed reason; the bounty is
已完成. It needs users who may arbitrate: those of `make seed-reviewers`, whose passwords nobody copies. Before the
spec, at the root of the clone on the host (the output goes into a git-ignored file, not the terminal):

```
mkdir -p web/e2e/.data && (umask 077; make -s seed-reviewers > web/e2e/.data/seed-reviewers.txt)
```

`e2e/seedFile.ts` reads that file (the claim is made in its domain, `technology` by default) and the spec logs two
of the assigned arbitrators in through the public `login` route (`loginByApi`). Without the file the spec fails and
names the command; no error message quotes the file. Run the seed again before each run of this spec if anything
else may have changed those users' passwords. **A trace kept on failure holds the seeded passwords** (Playwright
records the `login` request body): do not pass that `trace.zip` on, and run the seed command again after sharing
anything from such a run, which gives the users new passwords. `e2e/*.test.ts` are Vitest unit tests of such helpers (`npm test`);
Playwright runs only `e2e/*.spec.ts`.

**Telemetry** (`e2e/telemetry.spec.ts`, NFR-EVT): a visitor searches from the home page for a word that matches
nothing; the spec catches the `postEvents` batch with `search_submitted` (props `keyword_length` and
`result_count`, a guest `anon_id`, never the keyword) and expects 202 with `dropped: 0`. Whether the row reaches
`telemetry_events` is for the owner to check on the host; the test's annotation `event_id` names the row.

**Extension side panel** (`e2e/extension.spec.ts`, FR-PL-1, FR-PL-2): a user starts a verification on the site
whose source is a page of the site (`https://localhost:8443/rules?e2e=<token>`); Chromium starts with the unpacked
build of `extension/` (persistent context, `channel: 'chromium'`, the new headless mode that loads extensions); the
panel reads that page and shows the claim under 「已匹配说法」. Playwright cannot click the toolbar icon and
`chrome.sidePanel.open` needs that click, so the panel's page `chrome-extension://<id>/sidepanel.html` opens in a
second tab (first load: no lookup, it is the active tab itself), the spec checks with `chrome.tabs` that both tabs share a window, the site's tab comes to the front and
the panel page loads again. The panel has no `activeTab` grant this way, so the page it reads must be on its one host
permission, the Nginx of `make up` at `https://localhost:8443`, and the browser must reach that address. Build the
extension for that address before the spec, at the root of the clone:

```
(cd extension && VITE_API_BASE_URL=https://localhost:8443 VITE_WEB_BASE_URL=https://localhost:8443 npm run build)
```

**Reports** (`e2e/report.spec.ts`, FR-MD-1, FR-MD-3; B's features, C's pages): a creator starts a claim; a first
reader opens it, presses 「举报这条说法」, picks 虚假或伪造证据, writes a detail, submits, reads the ticket id in
「举报已提交，编号 …」 and finds exactly one row of that ticket under 「我的工单」; a second reader reports the same claim
and gets the same ticket id (E16: one open ticket per target), also one row in their list; the first reader reloads
and still has one row. Three registrations, no seed data. **The entry follows `ClaimDetail.allowed_actions`
`report`, which today's server does not list (`server/internal/claim/detail.go`; owner decision CI-C-021 (9): a2
makes it do so)**: until it does, the
entry is hidden for signed-in readers and the spec is **skipped** with that reason (Playwright lists it as skipped,
not failed); it runs by itself once the server lists `report`.

### Host steps for the report spec (for the owner's script)

After the other specs or alone; one worker; wait a minute after the previous run (the Nginx zone `yt_login`).

1. **The system is up and current**: `make up` with the build of the commit under test; a2's FR-MD-1 and FR-MD-3
   (#311) are on main, so `createReport` and `listMyTickets` answer. No seed, no worker or AI service needed.
2. **Run the spec** in the Playwright image, as step 4 below (same mounts and network):

   ```
   docker run --rm --network host --ipc=host -v "$PWD":/work -w /work/web \
     -e E2E_BASE_URL=https://localhost:8443 mcr.microsoft.com/playwright:v1.49.1-noble \
     npx playwright test report.spec.ts
   ```

   Expect one test, about a minute (three registrations; up to 4 × 60 s each if Nginx answers 429; at most 10
   minutes, its timeout). Today: **1 skipped**, with the reason `CI-C-021 (9): the server does not list report …`
   (it skips after the creator and the first reader have registered). That is the expected result until a2 adds
   `report` to `allowed_actions`; after that, expect 1 passed.

3. **On a failure** pass on the test's output (the `describePage` text). Its trace holds only the throwaway users the
   run registered itself.

### Host steps for the three later specs (for the owner's script)

In this order, at the root of the clone on the host, after the five original specs (or instead of them). The times
are the spec timeouts and the waits written in the specs, not measurements: nobody has run these three on the host
yet. One worker, as for the other specs; wait a minute after the previous run (the Nginx zone `yt_login`).

1. **The system is up and current.** `make up` with the build of the commit under test (it builds, migrates through
   its `migrate` service and waits until healthy, at most 180 s). The worker must run (the arbitration spec needs its
   assignment scan) and the AI service must answer (the pre-check).
2. **Seed users for arbitration** (only for `arbitration.spec.ts`; a few seconds). The output goes into a
   git-ignored file, never into the terminal or a log:
   `mkdir -p web/e2e/.data && (umask 077; make -s seed-reviewers > web/e2e/.data/seed-reviewers.txt)`.
   Expect a non-empty file and no login lines in the terminal (without `YT_PG_DSN` the target uses
   `docker compose run`, whose progress lines go to stderr and may show). Run it again before each run of this spec, and after sharing anything
   from a failed run of it (its trace holds the seeded passwords). Optional `DOMAIN=<domain>`; the default
   `technology` is what the spec was written against.
3. **Build the extension for the Nginx of `make up`** (only for `extension.spec.ts`; `npm ci` in `extension/` once,
   then about a minute): `(cd extension && npm ci && VITE_API_BASE_URL=https://localhost:8443 VITE_WEB_BASE_URL=https://localhost:8443 npm run build)`.
   Expect `extension/dist/manifest.json` with `https://localhost:8443/*` as its host permission. Rebuild whenever
   `extension/` changes.
4. **Run the specs in the official Playwright image** of the version in `web/package.json`
   (`mcr.microsoft.com/playwright:v1.49.1-noble`), with the whole clone mounted (the extension spec reads
   `../extension/dist`, the arbitration spec `e2e/.data/`), `web/` as the working directory and the container on
   the host network, so that `https://localhost:8443` in the browser is the Nginx of `make up` (on Docker Desktop,
   WSL2 included, host networking must be turned on in its settings first; otherwise `localhost` in the container is
   the container). `web/node_modules` must exist (`npm ci` in `web/`, on the host or in the same image), so that
   `npx` uses Playwright 1.49.1 and does not fetch another. From the root of the clone:

   ```
   docker run --rm --network host --ipc=host -v "$PWD":/work -w /work/web \
     -e E2E_BASE_URL=https://localhost:8443 mcr.microsoft.com/playwright:v1.49.1-noble \
     npx playwright test arbitration.spec.ts telemetry.spec.ts extension.spec.ts
   ```

   - `telemetry.spec.ts`: a guest, no login; under a minute. On success its annotation `event_id` names the row to
     look for in `telemetry_events`.
   - `extension.spec.ts`: one registration (up to 4 × 60 s if Nginx answers 429), then the panel; a few minutes, at
     most 10 (its timeout). A failure that says the extension did not start within 15 s means this Chromium did not
     load the extension headless: report it, do not retry.
   - `arbitration.spec.ts`: two registrations, two logins, the AI pre-check (up to 120 s), the assignment (the worker
     runs once a minute; the spec reloads up to 150 s) and about 20 signed-in loads; expect 10 to 15 minutes, at most
     25 (its timeout). Without the seed file it fails at once and names the command of step 2.

5. **On a failure** pass on the test's output (the `describePage` text: path, header, error box, failed requests),
   not the `trace.zip` of the arbitration spec (it holds the seeded passwords; run step 2 again afterwards). The other
   two traces hold no seeded password, only those of the throwaway users the run registered itself.

## Against the real backend (status 2026-12-23)

Each page and the operations it calls. **Missing** = not registered in `server/` today; the server answers 404
`NOT_FOUND` for it. The shell row lists the calls that can happen on any page: `refreshToken` (a stored token on
load, before expiry, and once after a 401), `logout` (when the user clicks it) and `postEvents` (only on events:
login prompt, search submit, publish form opened).

| Page                                                                                           | Operations                                                                                                                                                                                    | Missing on the server                                                                                                 |
| ---------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------- |
| shell (any page)                                                                               | `refreshToken`, `logout`, `postEvents`                                                                                                                                                        | `postEvents` (fire and forget: nothing visible)                                                                       |
| `/login`, `/register`                                                                          | `login`, `register`                                                                                                                                                                           | –                                                                                                                     |
| `/`                                                                                            | `getHotClaims`, `searchClaims` (latest and keyword), `lookupClaims`, `listBounties`                                                                                                           | –                                                                                                                     |
| `/search`                                                                                      | – (redirects to `/` with the same query)                                                                                                                                                      | –                                                                                                                     |
| `/rules`                                                                                       | – (static text)                                                                                                                                                                               | –                                                                                                                     |
| `/claims/new`                                                                                  | `searchClaims` (similar titles), `createClaim`                                                                                                                                                | –                                                                                                                     |
| `/claims/:id`                                                                                  | `getClaim`, `listEvidences`, `listComments`, `castVote`, `removeLike`, `createEvidence`, `presignUpload` (+ PUT to the object store), `createComment`, `getAiSummary`, `listClaimReviews`     | `getAiSummary` (a signed-in user who voted, or sees `ai_summary_available`, gets 「AI 暂不可用」; others see no card) |
| `/bounties`                                                                                    | `listBounties`                                                                                                                                                                                | –                                                                                                                     |
| `/bounties/new`                                                                                | `searchClaims`, `getClaim`, `getWallet`, `createBounty`                                                                                                                                       | –                                                                                                                     |
| `/bounties/:id`                                                                                | `getBounty`, `takeBounty`, `cancelBounty`, `submitBountyEvidence`, `presignUpload` (+ PUT), `acceptBountyResult`, `rejectBountyResult`, `rateBounty`, `acceptRejection`, `requestArbitration` | `requestArbitration` (「申请仲裁」 gets 404 `NOT_FOUND`), `rateBounty` (a1, FR-BT-8)                                  |
| `/wallet`                                                                                      | `getWallet`, `listLedger`                                                                                                                                                                     | –                                                                                                                     |
| `/wallet/topup`                                                                                | `createTopup`, `getTopup`, then `pay_url` (`/mock-gateway/…`)                                                                                                                                 | –                                                                                                                     |
| `/reviews`                                                                                     | `listAssignedReviews` (open, closed), `listEvidences`, `voteReview`                                                                                                                           | –                                                                                                                     |
| `/arbitrations/:id`                                                                            | `getArbitration`, `getBounty` or `getClaim` (title), `submitStatement`, `respondMediation`, `voteArbitration`, `recuseArbitrator`                                                             | `submitStatement`, `respondMediation`, `recuseArbitrator` (404 `NOT_FOUND` until a1 builds them)                      |
| `/shop`, profile tab 积分商城                                                                  | `getWallet`, `listShop`, `listShopOrders`, `createShopOrder`                                                                                                                                  | `listShop`, `listShopOrders`, `createShopOrder` (a1, FR-AC-4)                                                         |
| `/tickets`                                                                                     | `listMyTickets`, `contactModerators`, `createAppeal`                                                                                                                                          | `contactModerators`, `createAppeal` (a2, FR-MD-5, FR-MD-6; `listMyTickets` is on main since #311)                     |
| `/reports/new`                                                                                 | `createReport`                                                                                                                                                                                | –                                                                                                                     |
| `/admin/login`, the console shell (every `/admin/*`)                                           | `adminLogin`, `adminVerify2fa`, `adminRefresh`, `adminLogout`, `adminMe`                                                                                                                      | all five (a1, PR 2)                                                                                                   |
| placeholders: `/notifications`, `/favourites`, `/settings`, `/users/:id`, the `/admin/*` pages | none yet                                                                                                                                                                                      | –                                                                                                                     |

Tests are named by feature: `describe('FR-AC-1 …')`, `describe('FR-CL-2 …')`; error cases carry the E-number in the
test name.

Test speed: `src/test/setup.ts` gives jsdom's selector engine (nwsapi) an unbounded cache. Its own 1000-entry LRU is
smaller than the ~1700 rules Ant Design injects, so without this every `getComputedStyle` (role queries, TextArea
autosize) recompiles every selector, and the page tests are ~6× slower. Tests of polling use fake timers
(`vi.useFakeTimers({ shouldAdvanceTime: true })` + `vi.advanceTimersByTimeAsync`) instead of sleeping. Keep every
test under 5 s locally (`npx vitest run --reporter=verbose`); raising a timeout is not a fix.

The production image (`Dockerfile`, built from the repository root) serves `dist/` with a static Nginx; the edge
Nginx in `infra/nginx` proxies `/` to it.
