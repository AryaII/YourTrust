# internal/lookup — URL lookup and page binding (agent B)

Contracts: PRD 3.1 / 13.1 (FR-PL-1 to FR-PL-5), architecture 9.6, `docs/conventions.md` §9 (URL normalisation),
`testdata/url_normalize.json` (CI-035: the rules and 70 cases shared with the extension and the web site).

## What exists

- `api.go`: `NormalizeURL(raw, strip)` → `NormalizedURL{URL, Host, URLHash, DomainHash}`, errors `ErrInvalidURL`,
  `ErrUnsupportedScheme`, `ErrTooLong` (their texts are the `error` values of the shared file). `strip` is
  `config_params lookup.strip_params` (nil = `DefaultStripParams`); keys starting with `utm_` are always removed.
  Used by `claim.createClaim` for `source_url` (FR-CL-2). Also the `Claims` interface lookupClaims needs from module
  claim (implemented by `claim.LookupReader`, wired in `cmd/api`), and `CacheKey` / `ForgetURL` for the cache below.
- `urlnorm.go` does **not** use Go's `net/url`: the extension and the web site parse with the browser's WHATWG parser,
  and `url_hash` must be byte-identical on all three. It follows the WHATWG state machine for special schemes
  (any `/` or `\` before the host, `\` as a path separator, `.`/`..` segments, path and special-query percent-encode
  sets, host percent-decoded, numeric hosts as IPv4, IPv6 compressed) and `golang.org/x/net/idna` with the WHATWG
  "domain to ASCII" options (CI-B-002).
- **`lookupClaims`** (FR-PL-1, `POST /claims/lookup`, guests allowed through `auth.Optional`), in this order:
  1. `lookup.unverifiable_domains` (E56): the domain hash of the page (the server's own hash of `url` when sent, else
     `domain_hash`) on the list → `unverifiable`, `can_create` false, no database read. List entries are normalised
     like a page host; a subdomain is not covered (CI-B-008 (2)).
  2. Exact match (only with `url`): the claim ids bound to `url_hash` come from Redis `yt:lookup:<url_hash>` or from
     `claim_sources`, then the not-folded claims among them from PostgreSQL, hottest 3 first (E26). All folded → miss.
  3. Similar claims: the title and snippet are cut into chunks (`chunks.go`) and every chunk is matched against claim
     titles with pg_trgm `%` (index `idx_claims_title_trgm`), threshold `lookup.similarity_threshold`, at most
     `lookup.max_candidates` (≤ 5), best similarity first, ranks 1..n, each with `basis` (`title` or `snippet`: the
     part the best similarity came from, the title on a tie; CI-B-008 (1)) → `related`. Nothing at or over the threshold
     (E29), or no title and no snippet (E25) → `none`. This step goes through the similar cache, one query per key
     and the gate below (`similar.go`).
- **The similar step cannot fill the pool** (S1 rerun 2027-01-01: at 100 000 claims one `SimilarClaims` costs about
  80 ms of PostgreSQL CPU, 600 misses a second were offered, the pool of 24 was full and every route waited for a
  connection). Three parts, in `similar.go`:
  1. **Cache of the answer** (architecture 9.6 "Redis 缓存查询结果"): `yt:lookup:sim:<sha256>`, the key a hash of
     threshold, limit and the chunks (no title or snippet text in Redis, spec 13.1), the value the generation and the
     candidates' ids, scores and bases; 60 s ±10 %; an empty answer too. A hit reads the claims again by id
     (`Summaries`): a claim folded since is left out (E26), counters are fresh, the cached order is kept. **No cached
     answer hides a new claim:** `createClaim` calls `ForgetSimilar` after its commit, which sets
     `yt:lookup:sim:gen` to a fresh ULID (TTL 1 h), and an entry of another generation is a miss; the write-back uses
     the same compare-and-set as the bindings (`TestFR_PL_1_SimilarCacheRaceKeepsNewClaim_Integration`). Two
     exceptions: a failed `ForgetSimilar` (logged; the entries end with their TTL), and a lookup that joins a query
     started before the commit (part 2: at most one query's time, and that answer is not stored). What can be older
     than PostgreSQL for at most 66 s is the ranking among candidates of the same score, which breaks ties by
     hot_score (the worker recomputes it once a minute): their order and, at the cut, which of them is last. A
     candidate folded since is dropped and nothing takes its place until the entry ends; no fold exists yet, and when
     it is built (moderation), fold and unfold call `ForgetSimilar`. **One generation for all:** every `createClaim`
     empties the whole similar cache, so with claims created every N seconds an entry lives about N seconds (at most
     60 s); S1 creates none.
  2. **One query per key in a process** (`flightGroup`, architecture 9.6 "回源用 singleflight"): lookups of the same
     page that miss together wait for the first one's answer; a waiter leaves at its own deadline (200 with
     `similar_unavailable`, part 3). The first
     one's query keeps its request's deadline but not its cancellation (a closed side panel does not fail the
     waiters), and a panic in it gives the waiters a 503, never an empty answer.
  3. **A gate**: at most `MaxSimilarQueries` (4) similar queries per process in PostgreSQL; a lookup that finds it
     full never queues for a connection. The exact match is answered before the gate and never refused by it.
  **Without the similar step (CI-B-036 (1)).** A full gate, or a similar step that runs out of the 2 s lookup time
  (its query with the pool wait, the wait for another lookup's query, or the read of cached candidates), answers
  **200**: `exact` as usual (empty: an exact match has answered before this step), `candidates` empty,
  `similar_unavailable: true`, `result_type` `none`, `can_create` unchanged, `url_hash` as usual. The side panel
  then says that related claims are not available now, not "nothing found". The full gate logs nothing, a timeout
  one WARN line. Such an answer is never cached as an empty similar answer (only a finished query is stored). Any
  other failure of the step (a database error, a panic in the query) and a failed read of the bound claims stay 503
  `SERVICE_UNAVAILABLE` (E13). Before 2027-01-02 the full gate answered 503 with `Retry-After: 1`.
  Measured: `docs/perf/entries/20270101-b-content-similar-large-seed.md` (the statement) and
  `20270101-b-content-lookup-miss-gate-cache-route.md` (the route mix before and after);
  `20270102-b-content-lookup-similar-unavailable-route.md` (the status counts before and after CI-B-036 (1)). What the contract would have
  to say for a lookup answered without its similar step, and the options not built: `docs/contract-issues.md`
  CI-B-036.
- **Why chunks.** `similarity(title, snippet)` of a 20-character claim title and a 500-character snippet is far under
  any threshold even when the snippet contains the title. `word_similarity` finds it, but `title <% text` cannot use
  the trigram index (the indexed column is the short side): 1.5 s per lookup on 100 000 claims, measured. One `%`
  per sentence-sized chunk uses the index: about 90 ms on the same data in the worst case. At most 4 title chunks
  (the whole title and its parts between ` - `, `|`, `_`) and 12 snippet chunks (sentences; long sentences cut at
  commas, then into 40-character windows).
- **Cache.** Only the list of bound claim ids is cached (10 min, an empty list 60 s, ±10% jitter; at most 100 ids,
  unfolded and hottest first): it changes only when a binding is written. Every writer of `claim_sources` calls
  `ForgetURL` after its commit and before it answers (`createClaim` and `bindClaimSource`).
  `ForgetURL` sets the generation to a fresh ULID (not INCR, which restarts at 1 after expiry: ABA) `yt:lookup:gen:<url_hash>` (TTL 1 h) and deletes the entry in one MULTI; a
  lookup reads entry and generation in one `MGET` and writes its PostgreSQL result back with a Lua compare-and-set
  that stores it only if the generation has not moved. So a lookup that read the bindings just before a commit
  cannot put the old list back (`TestFR_PL_1_CacheRaceKeepsNewBinding_Integration`). Folded state, counters and hot
  score are read from PostgreSQL on every lookup. Redis down or slow → PostgreSQL only: each cache call is bounded by
  `boundedRedis` (200 ms; `ForgetURL` 500 ms), because the platform client ignores context deadlines on the socket
  (before NFR-CACHE a hanging Redis held a lookup for the client's 3 s read timeout, then 503). No single flight here:
  a miss costs one index read (`BoundClaimIDs`) next to the uncached `Summaries`, so sharing it would save little.
- **Cache counters** (`cache_requests_total{cache,result}`, `platform/metrics`, CI-O-010). Two names, `CacheName` in
  `api.go` and `SimilarCacheName` in `similar.go`:

  | `cache` | What one hit or miss is |
  |---|---|
  | `lookup_bindings` | one read of `yt:lookup:<url_hash>` per lookup with a URL whose domain is not unverifiable: hit = the cached list answered; miss = not cached, unreadable, Redis down or not configured (PostgreSQL `BoundClaimIDs` answers) |
  | `lookup_similar` | one read of `yt:lookup:sim:<sha256>` per lookup that reaches the similar step with Redis configured: hit = an entry of the current generation answered; miss = none, another generation, unreadable, or Redis down |

  A lookup without a URL, or of an unverifiable domain (answered before the bindings), reads no cache and counts nothing (`TestNfrCache_MetricsLookupBindings_Integration`).
- **Errors.** 400 `VALIDATION_FAILED` per field (`domain_hash` pattern, `url` over 2048 characters or not http(s),
  `title` over 200, `snippet` over 500 characters). A URL whose normalised form grows past 2048 characters is treated
  as not sent (E24). A database or config error, or the 2 s lookup timeout before the similar step, is 503
  `SERVICE_UNAVAILABLE` (E13); a full similar gate or a similar step out of time is 200 with `similar_unavailable`
  (above).
- **Privacy.** The snippet and title are used for this query only: never stored, never logged, never echoed in an
  error (`TestFR_PL_1_SnippetNeverLogged`).
- **Binding** (`bindClaimSource`, FR-PL-5) is served by module `claim`, which owns `claim_sources`; see
  `internal/claim/README.md`. It normalises with `NormalizeURL` and calls `ForgetURL` after every successful confirm.
- **`judgeSameClaim`** (FR-PL-6, E15, `POST /claims/lookup/judge`, `judge.go`; server half, the AI is ai-service's):
  `auth.RequireActive` (guest 401 `LOGIN_REQUIRED`, banned 403, per-user request limit). The first 3 distinct
  `candidate_ids` in the order sent (PRD: 前 3 条) minus those that do not exist or are folded; no later id moves up.
  None left → 400 on `candidate_ids`. Their titles go with the page title (`""` when absent, ai-service requires it)
  and snippet to ai-service `/v1/judge-same-claim` (`api/ai-service.openapi.yaml`) with `X-Internal-Token`, 3 s
  limit (CI-D-004 (1)), no retry, no redirect followed (the token and page text never go to another address), `url_hash` as the client sent it (optional, `^[0-9a-f]{64}$`, anything else is 400 on `url_hash`; `null` when absent, and ai-service then does not cache; CI-B-022), no
  `evidence_digest` (architecture §9 step 6 sends titles only). The answer is advice: nothing is bound, written or
  cached here (the cache is ai-service's, CI-D-004 (2)).
  **Answer.** `verdict` is passed through (CI-D-011 (1)); the server trusts only that `same_claim_id` is one of the
  candidates it sent: `same` with any other id or none, `different`/`unsure` with an id, `ok` without a verdict, an
  unknown value, or a reason over 200 characters → `unavailable`. ai-service's own `timeout` and `unavailable` are
  passed on; our 3 s limit → `timeout`; ai-service not configured, unreachable, 401, 503 `BUDGET_EXHAUSTED` or
  `MODEL_UNAVAILABLE`, 5xx, a body that is not JSON or over 64 KiB → `unavailable`, all as 200 (the ai-service
  contract: "the server treats any error as unavailable"), so the panel shows 暂不可用 and manual confirmation is
  untouched. Only a failed candidate read (2 s lookup timeout) is 503 `SERVICE_UNAVAILABLE`.
  **Configuration.** `YT_AI_SERVICE_URL` (compose sets `http://ai-service:8000`; read by `cmd/api/judge.go` like the
  MinIO variables) and `AI_SERVICE_TOKEN`; either empty or the address not http(s) → every judgement is `unavailable`
  without a call (a warning at startup).
  **Log.** One line per call: result, verdict, candidates, latency, model, tokens, and why an answer was refused
  (`refused`); never the title, the snippet or the AI's reason.

## Tests

- Unit (`lookup_test.go`, fake `Claims`): `TestFR_PL_1_ExactMatch`, `_E26_FoldedExactOmitted`, `_Related`,
  `_E29_BelowThresholdIsNone`, `_E24_NoURL`, `_E25_NoTitleNoSnippet`, `_E56_Unverifiable`, `_E13_DatabaseFails503`,
  `_RedisDownFallsBackToPostgreSQL`, `_GuestAndToken`, `_Validation`, `_SnippetNeverLogged`, `_Chunks`;
  `bounded_test.go`: `TestNfrCache_LookupBoundedRedisNeverTimesOutAFinishedCall`, `TestNfrCache_E35_LookupSlowRedisFallsBack`.
- Integration (`cmd/api/lookup_integration_test.go`, production wiring): `TestFR_PL_1_ExactMatch_Integration`,
  `_E26_AllFoldedIsMiss_`, `_RelatedByTitleAndSnippet_`, `_E29_BelowThresholdIsNone_`, `_E25_URLOnly_`,
  `_E26_ManyFoldedBindings_`, `_CacheAndNewBinding_`, `_E13_RedisDown_`, `_E13_DatabaseDown_`,
  `_PoolOfTwo_Integration` (the similar lookups there may meet the gate: 200 with candidates or with
  `similar_unavailable`), `_SimilarCacheNewClaim_Integration`
  (createClaim makes the cached similar answer a miss); `internal/lookup/cache_integration_test.go`:
  `TestFR_PL_1_CacheRaceKeepsNewBinding_Integration`.
- The similar step (`similar_test.go`, `similar_cache_integration_test.go`): `TestFR_PL_1_SimilarUnavailable_GateFull` (a full
  gate answers 200 with `similar_unavailable` at once, the exact match still answers without it, a freed place is
  used again), `_GateFullOverHTTP` (no Retry-After, no ERROR line), `_Timeout` (also a bound URL whose claims are all
  folded; WARN), `_OtherErrorsStay503`, `_SimilarUnavailableNotCached_Integration`;
  `TestNfrPerf_LookupSimilarOneQueryPerKey`, `_LookupSimilarWaiterLeaves`,
  `_LookupSimilarLeaderGoneWaitersAnswer`, `_LookupSimilarPanicIsNotEmpty`;
  `TestFR_PL_1_SimilarCache_Integration` (hit without the query, cached order, fresh counters, folded left out, no page
  text in Redis, TTL, `ForgetSimilar`, another threshold, an empty answer), `_SimilarCacheRaceKeepsNewClaim_Integration`,
  `_SimilarCacheRedisDown_Integration`. The measurement `TestNfrPerf_LookupMissLoad_Integration`
  (`cmd/api/lookup_load_integration_test.go`) runs only with `YT_PERF_LOOKUP_LOAD=1`.
- Judge (`judge_test.go`, fake `Claims`, fake `Judge` or an httptest ai-service): `TestFR_PL_6_SameNamesSentCandidate`, `_RedirectNotFollowed`,
  `_DifferentAndUnsurePassThrough`, `_OnlyFirstThreeSent`, `_SameMustNameSentCandidate`, `_InvalidAnswersAreUnavailable`,
  `_AIJudgeRequest`, `_E15_Timeout`, `_E15_AIServiceAnswers`, `_E15_NotConfigured`, `_NoLiveCandidate`,
  `_E13_DatabaseFails503`, `_GuestBannedAndBadToken`, `_Validation`, `_PageTextNeverLogged`; integration
  (`cmd/api/judge_integration_test.go`): `TestFR_PL_6_ProductionWiring_Integration` (body checked against
  `JudgeResponse`), `_E15_AIServiceDown_Integration`, `_PoolOfTwo_Integration`; `judgeSameClaim` is also in
  `TestCI_B_001_BannedWritesRefused_Integration`.
- URL normalisation: `TestFR_PL_1_URLNormalizeSharedCases` runs every case of `testdata/url_normalize.json` and checks
  that normalising twice changes nothing; `TestFR_PL_1_URLNormalizeWHATWG` has 35 inputs with the browser's result;
  34 of them are in the shared file too (CI-B-002), the 35th (`https://\xff.com`, invalid UTF-8) cannot be written in
  JSON; `TestFR_PL_1_URLNormalizeStripList` a custom strip list.
