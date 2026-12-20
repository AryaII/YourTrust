# internal/lookup — URL lookup and page binding (agent B)

Contracts: PRD 3.1 / 13.1 (FR-PL-1 to FR-PL-5), `docs/conventions.md` §9 (URL normalisation),
`testdata/url_normalize.json` (CI-035: the rules and 36 cases shared with the extension and the web site).

## What exists

- `api.go`: `NormalizeURL(raw, strip)` → `NormalizedURL{URL, Host, URLHash, DomainHash}`, errors `ErrInvalidURL`,
  `ErrUnsupportedScheme`, `ErrTooLong` (their texts are the `error` values of the shared file). `strip` is
  `config_params lookup.strip_params` (nil = `DefaultStripParams`); keys starting with `utm_` are always removed.
  Used by `claim.createClaim` for `source_url` (FR-CL-2).
- No routes yet: `lookupClaims` (FR-PL-1) and `bindClaimSource` (FR-PL-5) come in their own PRs.

## Tests

`TestFR_PL_1_URLNormalizeSharedCases` runs every case of `testdata/url_normalize.json` and checks that normalising
twice changes nothing; `TestFR_PL_1_URLNormalizeEdges` covers IPv6, invalid hosts and a custom strip list.
