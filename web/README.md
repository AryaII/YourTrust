# web/ — website and admin console (owner: agent C)

React 18 · TypeScript · Vite · Ant Design 5 · react-router · TanStack Query · `openapi-fetch` client generated from
`api/openapi.yaml` · Vitest + Testing Library · Playwright.

| Path                  | What                                                                                                  |
| --------------------- | ----------------------------------------------------------------------------------------------------- |
| `src/routes.tsx`      | every page with its stable route name (website + `/admin/*`); pages are empty placeholders in Phase 0 |
| `src/pages/`          | one component per route                                                                               |
| `src/api/schema.d.ts` | **generated** by `npm run gen:api` (`make gen`); do not edit                                          |
| `src/api/client.ts`   | typed client (`api.GET('/api/v1/claims/hot')` …), error-body guard                                    |
| `src/lib/anonId.ts`   | guest id (UUID v4 in localStorage, reset function); telemetry only, never auth                        |
| `src/theme.ts`        | Ant Design theme shared with the extension                                                            |
| `e2e/`                | Playwright tests (`npx playwright install chromium` once, then `npm run e2e`)                         |

```bash
npm ci
npm run lint && npm run typecheck && npm test && npm run build
make mock   # Prism on :4010; `npm run dev` proxies /api and /admin/api to it
```

The production image (`Dockerfile`, built from the repository root) serves `dist/` with a static Nginx; the edge
Nginx in `infra/nginx` proxies `/` to it.
