# extension/ — Chrome MV3 side panel (owner: agent C)

TypeScript · Vite · React 18 · Ant Design 5 (same theme as `web/`).

| Path                               | What                                                                                                                                                                          |
| ---------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `public/manifest.json`             | MV3 manifest: side panel, module service worker, permissions `sidePanel activeTab scripting storage`, no host permissions                                                     |
| `src/background/service-worker.ts` | stub: opens the side panel on toolbar click                                                                                                                                   |
| `src/content/content-script.ts`    | **not** in the manifest; injected by the side panel when it opens (or on 重新查询), answers one message with `{url, title, snippet}`                                          |
| `src/content/readPage.ts`          | reads `location.href`, `document.title`, the first 500 characters of the page text (never logged)                                                                             |
| `src/shared/normalizeUrl.ts`       | URL normaliser + `url_hash` / `domain_hash` (`docs/conventions.md` §9, §1) — real code                                                                                        |
| `src/shared/config.ts`             | `VITE_API_BASE_URL` (default `http://localhost:4010`, the Prism mock) and `VITE_WEB_BASE_URL` (default `http://localhost:5173`), read at build time                           |
| `src/api/types.ts`                 | type-only import of `web/src/api/schema.d.ts` (one generated file for both clients)                                                                                           |
| `src/api/http.ts`                  | thin typed fetch client over the generated `paths`; error texts by `ErrorCode` (CI-C-006: `openapi-fetch` is not in this lock file)                                           |
| `src/auth/session.ts`              | login, rotating refresh (token in `chrome.storage.local`, access token in memory), logout, 401 handling                                                                       |
| `src/lookup/lookup.ts`             | FR-PL-1 request building (E23, E24, E25), 3 s limit (E13), 5 s reuse per tab in `chrome.storage.session`                                                                      |
| `src/lib/telemetry.ts`             | plugin events `panel_opened`, `lookup_result`, `lookup_bind_confirmed`, `login_prompted`; `anon_id` only for guests; never URL, title or snippet                              |
| `src/sidepanel/`                   | `App` (result states), `ClaimList` (cards, 「就是这条」), `EvidenceList` (3 items, no vote numbers), `LoginDialog` (FR-AC-8 prompt + login), `deps` (wiring, `readActiveTab`) |
| `../testdata/url_normalize.json`   | shared table of cases (rules + expected output + hashes); the Go server must pass the same file                                                                               |
| `scripts/check-build.mjs`          | post-build: manifest files exist, content script has no `import`/`export`, theme equals `web/src/theme.ts`                                                                    |

## What the side panel does (FR-PL-1, FR-PL-2, FR-PL-5)

Opening the panel from the toolbar icon is the user's action: the panel injects the content script into the active
tab (activeTab), reads URL, title and a 500-character snippet, and calls `POST /api/v1/claims/lookup` once.

| Result                      | Panel                                                                                                     |
| --------------------------- | --------------------------------------------------------------------------------------------------------- |
| `exact`                     | 「当前网址已关联的说法」, at most 3 cards, the first one open with its evidence                           |
| `related`                   | up to 5 candidates in rank order with 「标题相似」/「片段相似」 and 「就是这条」; 「发起核实」 if allowed |
| `none`                      | 「暂无说法」 and 「发起核实」                                                                             |
| `unverifiable` (E56)        | 「暂不核实」, no entry to start a verification                                                            |
| not http(s) (E23)           | 「当前页面不支持查询」, nothing is sent                                                                   |
| error or > 3 s (E13)        | 「暂时无法查询，请稍后重试」 and 重新查询                                                                 |
| URL > 2048 characters (E24) | no `url` in the request, only `domain_hash`, title, snippet; 「就是这条」 disabled                        |

Each card shows title (cut at 40 characters), domain and state, and when opened 3 evidence items (newest first) as
plain text. No vote count, no like count, no percentage and no AI summary (FR-PL-2). 「就是这条」 needs a signed-in
user (a guest gets 「完整功能请登录」, E14); it is disabled while the request runs and then reads 「已确认」; a
repeat (E27) shows the same, a refusal (E28 `BIND_RATE_LIMITED`, `CLAIM_FOLDED`) shows the server message on the
card. 「发起核实」 opens the website form `/claims/new?title=…&source_url=…`.

```bash
npm run lint && npm run typecheck && npm test && npm run build   # load dist/ as an unpacked extension
VITE_API_BASE_URL=http://localhost:4010 VITE_WEB_BASE_URL=http://localhost:5173 npm run build
```

The API is cross-origin for an extension page. Without `host_permissions` it is reachable only when the server
sends CORS headers for the extension origin; the Prism mock (`make mock`) does, the Go server behind Nginx does not
yet (CI-C-006).
