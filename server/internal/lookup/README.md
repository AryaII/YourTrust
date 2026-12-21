# internal/lookup — URL lookup and page binding (agent B)

Contracts: PRD 3.1 / 13.1 (FR-PL-1 to FR-PL-5), `docs/conventions.md` §9 (URL normalisation),
`testdata/url_normalize.json` (CI-035: the rules and 70 cases shared with the extension and the web site).

## What exists

- `api.go`: `NormalizeURL(raw, strip)` → `NormalizedURL{URL, Host, URLHash, DomainHash}`, errors `ErrInvalidURL`,
  `ErrUnsupportedScheme`, `ErrTooLong` (their texts are the `error` values of the shared file). `strip` is
  `config_params lookup.strip_params` (nil = `DefaultStripParams`); keys starting with `utm_` are always removed.
  Used by `claim.createClaim` for `source_url` (FR-CL-2).
- `urlnorm.go` does **not** use Go's `net/url`: the extension and the web site parse with the browser's WHATWG parser,
  and `url_hash` must be byte-identical on all three. It follows the WHATWG state machine for special schemes
  (any `/` or `\` before the host, `\` as a path separator, `.`/`..` segments, path and special-query percent-encode
  sets, host percent-decoded, numeric hosts as IPv4, IPv6 compressed) and `golang.org/x/net/idna` with the WHATWG
  "domain to ASCII" options (CI-B-002).
- No routes yet: `lookupClaims` (FR-PL-1) and `bindClaimSource` (FR-PL-5) come in their own PRs.

## Tests

`TestFR_PL_1_URLNormalizeSharedCases` runs every case of `testdata/url_normalize.json` and checks that normalising
twice changes nothing; `TestFR_PL_1_URLNormalizeWHATWG` has 35 inputs with the browser's result; 34 of them are now
in the shared file too (CI-B-002), the 35th (`https://\xff.com`, invalid UTF-8) cannot be written in JSON; `TestFR_PL_1_URLNormalizeStripList` a custom strip list.
