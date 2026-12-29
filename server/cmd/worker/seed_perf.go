package main

// Agent D (a3): `worker seed-perf` (`make perf-seed`), development only (NFR-PERF). It prepares the data the k6
// scenarios in perf/ and the Go baseline driver read, and writes it to one seed file (perf/.data/seed.json, never
// committed):
//
//  1. Users: perf/config.json seed.users accounts (nickname perf_uNNNN, e-mail perf.uNNNN@yourtrust.test) inserted
//     directly, without a password: nobody can log in as them; they act only through the tokens below. A second run
//     reuses them (by e-mail). Users 0..authors-1 create the claims; the others vote and comment, so no load request
//     is a credibility vote on the voter's own claim (403 by design, CI-B-003 (1)).
//  2. Tokens: one access token per user, signed here with YT_JWT_SECRET, as the account module signs them
//     (account.Tokens, at most account.MaxAccessTTL = 15 min). Every scenario fits in that window; `make perf` signs
//     fresh tokens before each one (-tokens-only). The load never logs in: login is limited to 10 per address per
//     minute (auth.ip_per_minute), which a load generator on one address cannot get past, and it should not.
//  3. Claims and their first votes go through the real API (-api, the server directly, not the edge), with
//     deterministic Idempotency-Keys, so outbox, Elasticsearch, the hot list and the page bindings fill the way
//     production fills them, and a repeated or interrupted run replays instead of duplicating. Each claim is bound
//     to https://<seed.host>/news/NNNN (source_url) for the exact-match lookups.
//
// Refused unless YT_ENV is exactly "dev" or "ci" (config.Production, fail closed), like seed-reviewers. Only the
// users are fixtures written directly (no event rows, nothing consumes them, as CI-B-016 (6) allows for
// seed-reviewers); everything else is written by the modules themselves through their routes.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

const (
	cmdSeedPerf = "seed-perf"
	// perfTitlePrefix marks every seeded claim; seedPerfClaims finds the claims of an earlier run by it.
	perfTitlePrefix = "[压测] "
	// perfSeedWorkers is the number of API requests the seed has in flight at once.
	perfSeedWorkers = 16
	// perfSeedVersion is the version of the seed file layout read by perf/lib.js and the Go baseline driver.
	perfSeedVersion = 1
)

func init() {
	registerCommand(cmdSeedPerf, runSeedPerf)
}

// perfSeedConfig is the `seed` object of perf/config.json.
type perfSeedConfig struct {
	Users         int      `json:"users"`
	Authors       int      `json:"authors"`
	Claims        int      `json:"claims"`
	LikesPerClaim int      `json:"likes_per_claim"`
	Host          string   `json:"host"`
	SearchTerms   []string `json:"search_terms"`
	// Large is the large size (seed-perf -size large, seed_perf_large.go); the default size does not read it.
	Large perfLargeConfig `json:"large"`
}

func (c perfSeedConfig) validate() error {
	switch {
	case c.Users < 2 || c.Users > 9999:
		return fmt.Errorf("seed.users %d: must be 2..9999", c.Users)
	case c.Authors < 1 || c.Authors >= c.Users:
		return fmt.Errorf("seed.authors %d: must be 1..users-1", c.Authors)
	case c.Claims < 1 || c.Claims > 9999:
		return fmt.Errorf("seed.claims %d: must be 1..9999", c.Claims)
	case c.LikesPerClaim < 0 || c.LikesPerClaim > c.Users-c.Authors:
		return fmt.Errorf("seed.likes_per_claim %d: must be 0..users-authors", c.LikesPerClaim)
	case c.Host == "" || strings.ContainsAny(c.Host, "/:@ ") || c.Host != strings.ToLower(c.Host):
		return fmt.Errorf("seed.host %q: a lower-case host name", c.Host)
	case len(c.SearchTerms) == 0:
		return errors.New("seed.search_terms: at least one")
	}
	return nil
}

// perfSeedFile is what the command writes (perf/.data/seed.json). Users [0, Authors) are the claims' authors.
type perfSeedFile struct {
	Version     int         `json:"version"`
	BaseURL     string      `json:"base_url"`
	IssuedAt    time.Time   `json:"issued_at"`
	ExpiresAt   time.Time   `json:"expires_at"`
	Authors     int         `json:"authors"`
	Host        string      `json:"host"`
	DomainHash  string      `json:"domain_hash"`
	SearchTerms []string    `json:"search_terms"`
	Users       []perfUser  `json:"users"`
	Claims      []perfClaim `json:"claims"`
}

type perfUser struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

type perfClaim struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Topic  string `json:"topic"` // the title without the prefix and number: the page title of a lookup that misses
	URL    string `json:"url"`
	Author int    `json:"author"`
}

// perfDomains are the Domain enum values the claims rotate through.
var perfDomains = []string{"livelihood", "health", "technology", "finance", "education", "culture_sports", "politics", "rule_of_law", "other"}

var perfSuffixes = []string{"价格明天起上涨三成", "被检出含有有害物质", "将在下个月全面停运", "相关政策今年起全部取消", "统计数据被人为修改过"}

// perfClaimSpec is claim n (0-based) as the seed creates it.
func perfClaimSpec(cfg perfSeedConfig, n int) (title, topic, url, domain string, author int) {
	term := cfg.SearchTerms[n%len(cfg.SearchTerms)]
	topic = "网传" + term + perfSuffixes[(n/len(cfg.SearchTerms))%len(perfSuffixes)]
	title = fmt.Sprintf("%s%04d 号：%s", perfTitlePrefix, n, topic)
	url = fmt.Sprintf("https://%s/news/%04d", cfg.Host, n)
	return title, topic, url, perfDomains[n%len(perfDomains)], n % cfg.Authors
}

// perfClaimKey is the Idempotency-Key of the createClaim of title. It depends on the content, not on the index, so
// a seed config changed after a run sends new keys instead of a reused key with another body (422
// IDEMPOTENCY_KEY_REUSED for the 7 days the server keeps keys).
func perfClaimKey(title string) string {
	sum := sha256.Sum256([]byte(title))
	return "perf-claim-" + hex.EncodeToString(sum[:8])
}

// perfDomainHash is the lookup domain_hash of host: the first 16 hex characters of SHA-256 of the normalised host
// (extension/src/shared/normalizeUrl.ts domainHash). seed.host is validated as already normalised.
func perfDomainHash(host string) string {
	sum := sha256.Sum256([]byte(host))
	return hex.EncodeToString(sum[:])[:16]
}

func runSeedPerf(ctx context.Context, d Deps) error {
	if d.Cfg.Production {
		return fmt.Errorf("%s: refused: YT_ENV must be dev or ci, this is production (got %q)", cmdSeedPerf, d.Cfg.Env)
	}
	fs := flag.NewFlagSet(cmdSeedPerf, flag.ContinueOnError)
	configPath := fs.String("config", "../perf/config.json", "perf/config.json")
	out := fs.String("out", "../perf/.data/seed.json", "seed file to write")
	api := fs.String("api", "http://localhost:8080", "API server base URL (the server itself, not the edge)")
	tokensOnly := fs.Bool("tokens-only", false, "re-sign the tokens of an existing seed file; no API call")
	size := fs.String("size", perfSizeDefault, "default (seed.claims through the API) or large (plus seed.large.claims inserted directly)")
	cleanLarge := fs.Bool("clean-large", false, "delete the large set (make perf-clean); nothing else")
	if err := fs.Parse(os.Args[2:]); err != nil {
		return err
	}
	if *size != perfSizeDefault && *size != perfSizeLarge {
		return fmt.Errorf("%s: -size %q: default or large", cmdSeedPerf, *size)
	}
	tokens := &account.Tokens{Secret: []byte(d.Cfg.JWTSecret), Clock: clock.Real{}}
	if *tokensOnly {
		return resignPerfTokens(ctx, d.Pool, tokens, *out)
	}
	raw, err := os.ReadFile(*configPath)
	if err != nil {
		return fmt.Errorf("%s: %w", cmdSeedPerf, err)
	}
	var conf struct {
		Seed perfSeedConfig `json:"seed"`
	}
	if err := json.Unmarshal(raw, &conf); err != nil {
		return fmt.Errorf("%s: %s: %w", cmdSeedPerf, *configPath, err)
	}
	s := &perfSeeder{Pool: d.Pool, Tokens: tokens, API: strings.TrimRight(*api, "/"), HTTP: &http.Client{
		Timeout:   15 * time.Second,
		Transport: &http.Transport{MaxIdleConnsPerHost: perfSeedWorkers}, // reuse one connection per worker
	}}
	if *cleanLarge {
		return runPerfCleanLarge(ctx, d, s, conf.Seed, *out)
	}
	t0 := time.Now()
	file, err := s.Seed(ctx, conf.Seed, "")
	if err != nil {
		return fmt.Errorf("%s: %w", cmdSeedPerf, err)
	}
	if *size == perfSizeLarge {
		if err := runPerfSeedLarge(ctx, d, s, conf.Seed, &file); err != nil {
			return fmt.Errorf("%s: %w", cmdSeedPerf, err)
		}
	}
	if err := writePerfSeedFile(*out, file); err != nil {
		return fmt.Errorf("%s: %w", cmdSeedPerf, err)
	}
	fmt.Printf("%s: %d users (%d authors), %d claims, tokens valid until %s, written to %s (%s)\n",
		cmdSeedPerf, len(file.Users), file.Authors, len(file.Claims), file.ExpiresAt.Format(time.RFC3339), *out,
		time.Since(t0).Round(time.Second))
	return nil
}

// runPerfSeedLarge adds the large set to file (after the default seed) and rebuilds the search index so it holds
// the bulk too, printing how long each step took.
func runPerfSeedLarge(ctx context.Context, d Deps, s *perfSeeder, cfg perfSeedConfig, file *perfSeedFile) error {
	voterIDs := make([]string, 0, len(file.Users)-file.Authors)
	for _, u := range file.Users[file.Authors:] {
		voterIDs = append(voterIDs, u.ID)
	}
	t0 := time.Now()
	large, inserted, err := s.SeedLarge(ctx, cfg, voterIDs, "", time.Now().UTC())
	if err != nil {
		return err
	}
	fmt.Printf("%s: large set: %d claims (%d inserted now, with %d likes, %d comments and %d evidence items each) in %s\n", cmdSeedPerf,
		len(large), inserted, cfg.Large.LikesPerClaim, cfg.Large.CommentsPerClaim, cfg.Large.EvidencePerClaim, time.Since(t0).Round(time.Second))
	file.Claims = append(file.Claims, large...)
	return rebuildPerfSearchIndex(ctx, d)
}

// runPerfCleanLarge is seed-perf -clean-large (make perf-clean). It also removes the large claims from the seed file
// at path, when there is one, so that the next make perf does not send requests for deleted claims.
func runPerfCleanLarge(ctx context.Context, d Deps, s *perfSeeder, cfg perfSeedConfig, path string) error {
	batch := cfg.Large.Batch
	if batch < 1 {
		batch = 5000
	}
	t0 := time.Now()
	n, err := s.CleanLarge(ctx, "", batch)
	fmt.Printf("%s -clean-large: %d large claims deleted with their likes, comments, seeded evidence and sources in %s\n", cmdSeedPerf, n, time.Since(t0).Round(time.Second))
	if err != nil && n == 0 {
		return fmt.Errorf("%s -clean-large: %w", cmdSeedPerf, err)
	}
	// Also after a clean stopped part way (a reference added during it): the deleted claims must leave the seed
	// file and the index. The rest of the set stays until the next make perf-clean.
	if ferr := dropLargeFromSeedFile(path); ferr != nil {
		return fmt.Errorf("%s -clean-large: %w", cmdSeedPerf, errors.Join(err, ferr))
	}
	if ierr := rebuildPerfSearchIndex(ctx, d); ierr != nil {
		return fmt.Errorf("%s -clean-large: %w", cmdSeedPerf, errors.Join(err, ierr))
	}
	if err != nil {
		return fmt.Errorf("%s -clean-large: stopped after %d claims (seed file and index updated): %w", cmdSeedPerf, n, err)
	}
	return nil
}

// dropLargeFromSeedFile rewrites the seed file at path without the large claims (Author -1). A missing file is fine.
func dropLargeFromSeedFile(path string) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var file perfSeedFile
	if err := json.Unmarshal(raw, &file); err != nil || file.Version != perfSeedVersion {
		return fmt.Errorf("%s is not a version %d seed file (run make perf-seed)", path, perfSeedVersion)
	}
	kept := file.Claims[:0]
	for _, c := range file.Claims {
		if c.Author >= 0 {
			kept = append(kept, c)
		}
	}
	if len(kept) == len(file.Claims) {
		return nil
	}
	file.Claims = kept
	if err := writePerfSeedFile(path, file); err != nil {
		return err
	}
	fmt.Printf("%s -clean-large: %s now lists the %d claims of the default size\n", cmdSeedPerf, path, len(kept))
	return nil
}

// rebuildPerfSearchIndex rebuilds the claims index from PostgreSQL (the same rebuild as make es-reindex), so the
// bulk inserted or deleted without events is in the index or gone from it.
func rebuildPerfSearchIndex(ctx context.Context, d Deps) error {
	if d.Cfg.ESURL == "" {
		fmt.Printf("%s: YT_ES_URL is empty: the search index was not rebuilt (make es-reindex)\n", cmdSeedPerf)
		return nil
	}
	t0 := time.Now()
	if err := runReindexClaims(ctx, d); err != nil {
		return err
	}
	fmt.Printf("%s: search index rebuilt from PostgreSQL in %s\n", cmdSeedPerf, time.Since(t0).Round(time.Second))
	return nil
}

// perfSeeder does the work of seed-perf; the test drives it with a fake API.
type perfSeeder struct {
	Pool   *pgxpool.Pool
	Tokens *account.Tokens
	API    string
	HTTP   *http.Client
}

// Seed makes the users (tag goes into their nicknames and e-mails: "" for the command, a random one in tests),
// signs their tokens, creates the missing claims and casts the first likes through the API, and returns the file.
func (s *perfSeeder) Seed(ctx context.Context, cfg perfSeedConfig, tag string) (perfSeedFile, error) {
	if err := cfg.validate(); err != nil {
		return perfSeedFile{}, err
	}
	userIDs, err := upsertPerfUsers(ctx, s.Pool, cfg.Users, tag)
	if err != nil {
		return perfSeedFile{}, err
	}
	file := perfSeedFile{Version: perfSeedVersion, BaseURL: s.API, Authors: cfg.Authors, Host: cfg.Host,
		DomainHash: perfDomainHash(cfg.Host), SearchTerms: cfg.SearchTerms}
	if err := signPerfTokens(s.Tokens, userIDs, &file); err != nil {
		return perfSeedFile{}, err
	}
	existing, err := existingPerfClaims(ctx, s.Pool, userIDs[:cfg.Authors])
	if err != nil {
		return perfSeedFile{}, err
	}
	file.Claims = make([]perfClaim, cfg.Claims)
	var calls []func(context.Context) error
	for n := range file.Claims {
		title, topic, url, domain, author := perfClaimSpec(cfg, n)
		file.Claims[n] = perfClaim{ID: existing[title], Title: title, Topic: topic, URL: url, Author: author}
		if file.Claims[n].ID != "" {
			continue
		}
		c := &file.Claims[n]
		key := perfClaimKey(title)
		body := map[string]any{"title": title, "domain": domain, "source_url": url, "via": "web"}
		calls = append(calls, func(ctx context.Context) error {
			var created struct { // ClaimDetail
				Claim struct {
					ID string `json:"id"`
				} `json:"claim"`
			}
			if err := s.post(ctx, file.Users[author].Token, "/api/v1/claims", key, body, http.StatusCreated, &created); err != nil {
				return fmt.Errorf("claim %d: %w", n, err)
			}
			if !ids.ValidULID(created.Claim.ID) {
				return fmt.Errorf("claim %d: answer without claim.id", n)
			}
			c.ID = created.Claim.ID
			return nil
		})
	}
	if err := runPerfCalls(ctx, calls); err != nil {
		return perfSeedFile{}, err
	}
	// Likes of every claim, also of claims an earlier run created: a replay returns the first answer, so an
	// interrupted run is completed and a complete one costs only replays.
	calls = calls[:0]
	voters := cfg.Users - cfg.Authors
	for n, c := range file.Claims {
		for j := 0; j < cfg.LikesPerClaim; j++ {
			voter := cfg.Authors + (n*cfg.LikesPerClaim+j)%voters
			key := fmt.Sprintf("perf-like-%s-%d", c.ID, j) // per claim id: a changed seed config never reuses a key
			path := "/api/v1/claims/" + c.ID + "/votes"
			calls = append(calls, func(ctx context.Context) error {
				if err := s.post(ctx, file.Users[voter].Token, path, key, map[string]any{"kind": "like", "value": "like"}, http.StatusOK, nil); err != nil {
					return fmt.Errorf("like %d of claim %d: %w", j, n, err)
				}
				return nil
			})
		}
	}
	if err := runPerfCalls(ctx, calls); err != nil {
		return perfSeedFile{}, err
	}
	return file, nil
}

// upsertPerfUsers returns the ids of the n perf users of tag in order, creating the missing ones. One statement each
// way: no transaction is held while anything else runs.
func upsertPerfUsers(ctx context.Context, pool *pgxpool.Pool, n int, tag string) ([]string, error) {
	newIDs, nicks, emails := make([]string, n), make([]string, n), make([]string, n)
	for i := range n {
		newIDs[i] = ids.NewULID()
		nicks[i] = fmt.Sprintf("perf%s_u%04d", tag, i)
		emails[i] = fmt.Sprintf("perf%s.u%04d@yourtrust.test", strings.ToLower(tag), i)
	}
	// ON CONFLICT DO NOTHING covers the e-mail of an earlier run; a nickname taken by somebody else leaves the user
	// missing, which the read below reports.
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, nickname, email, kind)
		SELECT id, nickname, email, 'human' FROM unnest($1::text[], $2::text[], $3::text[]) AS u(id, nickname, email)
		ON CONFLICT DO NOTHING`, newIDs, nicks, emails); err != nil {
		return nil, fmt.Errorf("perf users: %w", err)
	}
	rows, err := pool.Query(ctx, `SELECT id, email, status FROM users WHERE email = ANY($1::text[])`, emails)
	if err != nil {
		return nil, fmt.Errorf("perf users: %w", err)
	}
	defer rows.Close()
	byEmail := make(map[string]string, n)
	for rows.Next() {
		var id, email, status string
		if err := rows.Scan(&id, &email, &status); err != nil {
			return nil, fmt.Errorf("perf users: %w", err)
		}
		if status != "normal" {
			return nil, fmt.Errorf("perf user %s is %s, not normal: the load would measure refusals", email, status)
		}
		byEmail[email] = strings.TrimSpace(id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("perf users: %w", err)
	}
	out := make([]string, n)
	for i, e := range emails {
		if out[i] = byEmail[e]; out[i] == "" {
			return nil, fmt.Errorf("perf user %s was not created (nickname %s taken by another account?)", e, nicks[i])
		}
	}
	return out, nil
}

// existingPerfClaims maps the title of every perf claim the authors already created to its id. A folded one is an
// error: a guest gets 404 on it and a vote 409 CLAIM_FOLDED, so every load request on it would count as a failure,
// and recreating it under the same key would only replay the folded claim.
func existingPerfClaims(ctx context.Context, pool *pgxpool.Pool, authorIDs []string) (map[string]string, error) {
	rows, err := pool.Query(ctx, `SELECT id, title, status FROM claims WHERE creator_id = ANY($1::bpchar[]) AND starts_with(title, $2)`,
		authorIDs, perfTitlePrefix)
	if err != nil {
		return nil, fmt.Errorf("perf claims: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, title, status string
		if err := rows.Scan(&id, &title, &status); err != nil {
			return nil, fmt.Errorf("perf claims: %w", err)
		}
		if status == "folded" {
			return nil, fmt.Errorf("perf claim %s (%s) is folded: it would fail every load request; reset the dev database (make infra-reset) and seed again", strings.TrimSpace(id), title)
		}
		out[title] = strings.TrimSpace(id)
	}
	return out, rows.Err()
}

// signPerfTokens signs one access token per user (kind human, the longest life the issuer allows) into file.
func signPerfTokens(t *account.Tokens, userIDs []string, file *perfSeedFile) error {
	file.IssuedAt = t.Clock.Now().Truncate(time.Second)
	file.Users = make([]perfUser, len(userIDs))
	for i, id := range userIDs {
		p, err := t.Issue(id, "human", account.MaxAccessTTL, time.Minute)
		if err != nil {
			return fmt.Errorf("token of perf user %d: %w", i, err)
		}
		file.Users[i] = perfUser{ID: id, Token: p.Access}
		file.ExpiresAt = file.IssuedAt.Add(p.AccessTTL)
	}
	return nil
}

// resignPerfTokens replaces the tokens of the seed file at path with fresh ones, after checking that its users
// still exist (a reset database needs a full seed, not new tokens for users that are gone).
func resignPerfTokens(ctx context.Context, pool *pgxpool.Pool, t *account.Tokens, path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("%s -tokens-only: %w (run the full seed first: make perf-seed)", cmdSeedPerf, err)
	}
	var file perfSeedFile
	if err := json.Unmarshal(raw, &file); err != nil || file.Version != perfSeedVersion {
		return fmt.Errorf("%s -tokens-only: %s is not a version %d seed file (run make perf-seed)", cmdSeedPerf, path, perfSeedVersion)
	}
	userIDs := make([]string, len(file.Users))
	for i, u := range file.Users {
		userIDs[i] = u.ID
	}
	var found int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE id = ANY($1::bpchar[]) AND status = 'normal'`, userIDs).Scan(&found); err != nil {
		return fmt.Errorf("%s -tokens-only: %w", cmdSeedPerf, err)
	}
	if found != len(userIDs) {
		return fmt.Errorf("%s -tokens-only: %d of %d seeded users are gone or not normal (run make perf-seed)", cmdSeedPerf, len(userIDs)-found, len(userIDs))
	}
	if err := signPerfTokens(t, userIDs, &file); err != nil {
		return err
	}
	if err := writePerfSeedFile(path, file); err != nil {
		return fmt.Errorf("%s -tokens-only: %w", cmdSeedPerf, err)
	}
	fmt.Printf("%s: %d tokens valid until %s, written to %s\n", cmdSeedPerf, len(file.Users), file.ExpiresAt.Format(time.RFC3339), path)
	return nil
}

// writePerfSeedFile writes file to path (mode 0600: it holds live tokens) through a temporary file and a rename.
func writePerfSeedFile(path string, file perfSeedFile) error {
	raw, err := json.MarshalIndent(file, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// runPerfCalls runs calls on perfSeedWorkers goroutines and returns the first error; the rest stop early.
func runPerfCalls(ctx context.Context, calls []func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	work := make(chan func(context.Context) error)
	var (
		wg    sync.WaitGroup
		once  sync.Once
		first error
	)
	for range min(perfSeedWorkers, len(calls)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for call := range work {
				if err := call(ctx); err != nil {
					once.Do(func() { first = err; cancel() })
				}
			}
		}()
	}
feed:
	for _, call := range calls {
		select {
		case work <- call:
		case <-ctx.Done():
			break feed
		}
	}
	close(work)
	wg.Wait()
	if first == nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return first
}

// post sends one idempotent POST as the owner of token and decodes the answer into out (when not nil). A 429 is
// waited out (Retry-After, at most 3 times): the seed stays under the per-user limits by design, but a limit shared
// with other traffic must not fail it. Any other status than want is an error with the answer's code.
func (s *perfSeeder) post(ctx context.Context, token, path, key string, body any, want int, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.API+path, bytes.NewReader(raw))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Idempotency-Key", key)
		resp, err := s.HTTP.Do(req)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if err != nil {
			return err
		}
		if resp.StatusCode == http.StatusTooManyRequests && attempt < 3 {
			wait, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
			select {
			case <-time.After(time.Duration(max(wait, 1)) * time.Second):
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if resp.StatusCode != want {
			var e struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(data, &e)
			return fmt.Errorf("POST %s: status %d %s", path, resp.StatusCode, e.Code)
		}
		if out != nil {
			return json.Unmarshal(data, out)
		}
		return nil
	}
}
