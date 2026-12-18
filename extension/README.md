# extension/ — Chrome MV3 side panel (owner: agent C)

TypeScript · Vite · React 18 · Ant Design 5 (same theme as `web/`).

| Path                               | What                                                                                                                                          |
| ---------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------- |
| `public/manifest.json`             | MV3 manifest: side panel, module service worker, permissions `sidePanel activeTab scripting storage`, no host permissions                     |
| `src/background/service-worker.ts` | stub: opens the side panel on toolbar click                                                                                                   |
| `src/content/content-script.ts`    | **not** in the manifest; injected by the side panel only when the user presses 读取当前页面, answers one message with `{url, title, snippet}` |
| `src/content/readPage.ts`          | reads `location.href`, `document.title`, the first 500 characters of the page text (never logged)                                             |
| `src/shared/normalizeUrl.ts`       | URL normaliser + `url_hash` / `domain_hash` (`docs/conventions.md` §9, §1) — real code                                                        |
| `../testdata/url_normalize.json`   | shared table of cases (rules + expected output + hashes); the Go server must pass the same file                                               |
| `scripts/check-build.mjs`          | post-build: manifest files exist, content script has no `import`/`export`, theme equals `web/src/theme.ts`                                    |

```bash
npm ci
npm run lint && npm run typecheck && npm test && npm run build   # load dist/ as an unpacked extension
```
