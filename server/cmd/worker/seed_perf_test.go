package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
)

// perfDir is the repository's perf/ directory, seen from this package.
var perfDir = filepath.Join("..", "..", "..", "perf")

func loadPerfConfig(t *testing.T) perfConfig {
	t.Helper()
	c, err := readPerfConfig(filepath.Join(perfDir, "config.json"))
	require.NoError(t, err)
	return c
}

// TestNfrPerf_TargetsAreThePRD: the numbers the scenarios enforce are PRD ch. 9 (read P99 ≤ 200 ms, write P99 ≤
// 500 ms, read peak 2 000 QPS) and architecture 13.3 (write peak 200 QPS, S1 held 10 minutes, error rate < 0.1 %,
// S3 1 000 concurrent votes), and the full profiles reach them.
func TestNfrPerf_TargetsAreThePRD(t *testing.T) {
	c := loadPerfConfig(t)
	assert.Equal(t, 200.0, c.Targets.ReadP99Ms)
	assert.Equal(t, 500.0, c.Targets.WriteP99Ms)
	assert.Equal(t, 300.0, c.Targets.WriteP99ReportMs, "CI-D-014 (2): the 300 ms write line, report only")
	assert.Equal(t, 2000.0, c.Targets.ReadPeakQPS)
	assert.Equal(t, 200.0, c.Targets.WritePeakQPS)
	assert.Equal(t, 0.001, c.Targets.MaxErrorRate)

	s1 := c.Scenarios["s1_read"].Profiles["full"]
	assert.Equal(t, c.Targets.ReadPeakQPS, s1.peak(), "S1 full reaches the read peak")
	var held float64
	for _, st := range s1.Stages {
		if st.QPS == c.Targets.ReadPeakQPS {
			held += st.DurationS
		}
	}
	assert.GreaterOrEqual(t, held, 600.0+120.0, "S1: ramp (2 min) and 10 min at the peak, both stages target the peak")
	assert.Equal(t, c.Targets.WritePeakQPS, c.Scenarios["s2_write"].Profiles["full"].peak(), "S2 full reaches the write peak")
	assert.Equal(t, 1000, c.Scenarios["s3_hot_vote"].Profiles["full"].ConcurrentUsers, "S3: 1000 concurrent votes")
	for name, sc := range c.Scenarios {
		for pname, p := range sc.Profiles {
			if len(p.Stages) > 0 {
				assert.GreaterOrEqual(t, float64(p.MaxVUs), p.peak()/10, "%s/%s: enough VUs for the peak at up to 100 ms each", name, pname)
			}
		}
	}
}

// TestNfrPerf_RoutesAreInTheContract: every route the scenarios call is an operation of api/openapi.yaml with that
// operationId, method and path; a route used as a guest is guest-callable (security includes {}); a write route
// takes an Idempotency-Key. The scripts take every path from config.json (no /api/v1 literal in them).
func TestNfrPerf_RoutesAreInTheContract(t *testing.T) {
	c := loadPerfConfig(t)
	doc, err := openapi3.NewLoader().LoadFromFile(filepath.Join("..", "..", "..", "api", "openapi.yaml"))
	require.NoError(t, err)
	require.NotEmpty(t, c.Routes)
	for id, r := range c.Routes {
		item := doc.Paths.Find(r.Path)
		require.NotNil(t, item, "%s: path %s is not in the contract", id, r.Path)
		op := item.GetOperation(r.Method)
		require.NotNil(t, op, "%s: %s %s is not in the contract", id, r.Method, r.Path)
		assert.Equal(t, id, op.OperationID, "%s %s", r.Method, r.Path)
		guestOK := false
		if op.Security != nil {
			for _, req := range *op.Security {
				if len(req) == 0 {
					guestOK = true
				}
			}
		}
		assert.Equal(t, r.Guest, guestOK, "%s: config guest=%v, contract guest-callable=%v", id, r.Guest, guestOK)
		idem := false
		for _, p := range op.Parameters {
			if p.Value != nil && p.Value.Name == "Idempotency-Key" {
				idem = true
			}
		}
		assert.Equal(t, r.Kind == "write", idem, "%s: kind %s, Idempotency-Key in the contract %v", id, r.Kind, idem)
	}
	scripts, err := filepath.Glob(filepath.Join(perfDir, "*.js"))
	require.NoError(t, err)
	require.NotEmpty(t, scripts)
	for _, f := range scripts {
		raw, err := os.ReadFile(f)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "/api/v1", "%s: paths come from config.json routes", filepath.Base(f))
	}
}

// TestNfrPerf_MixesAreConsistent: each scenario's mix uses only routes of its own kind, with positive weights and
// variants that perf/lib.js and the Go driver both build; every profile of every scenario exists in both sizes.
func TestNfrPerf_MixesAreConsistent(t *testing.T) {
	c := loadPerfConfig(t)
	raw, err := os.ReadFile(filepath.Join(perfDir, "lib.js"))
	require.NoError(t, err)
	var js []string
	for _, m := range regexp.MustCompile(`case '([A-Za-z]+/[a-z]+)'`).FindAllStringSubmatch(string(raw), -1) {
		js = append(js, m[1])
	}
	assert.ElementsMatch(t, perfVariants, js, "variants of perf/lib.js request() and of the Go driver")
	for _, name := range []string{"s1_read", "s2_write", "s3_hot_vote"} {
		sc, ok := c.Scenarios[name]
		require.True(t, ok, name)
		_, err := os.Stat(filepath.Join(perfDir, name+".js"))
		assert.NoError(t, err, "a script per scenario")
		require.NotEmpty(t, sc.Mix, name)
		for _, e := range sc.Mix {
			r, ok := c.Routes[e.Route]
			require.True(t, ok, "%s: route %s", name, e.Route)
			assert.Equal(t, sc.Kind, r.Kind, "%s: %s is a %s route", name, e.Route, r.Kind)
			assert.Positive(t, e.Weight, "%s: %s", name, e.Route)
			assert.Contains(t, perfVariants, e.Route+"/"+e.Variant, name)
		}
		assert.Contains(t, sc.Profiles, "full", name)
		assert.Contains(t, sc.Profiles, "smoke", name)
	}
}

// TestNfrPerf_ReportScenariosAreConsistent: S6, S7 and S8 (architecture 13.3; CI-O-016) are report only, use the
// mixed load of architecture S6 (70 % reads, 20 % votes, 10 % other: comments) built from variants both tools know,
// stay well inside the per-user limits at their peak, name only compose services for S7, declare no threshold of
// their own (observe.js keeps submetrics with always-true ones) and never stop a container from k6. The thresholds
// the shared observed.js passes are checked by perf/observe_check.mjs (every one is `>=0`), which
// TestNfrPerf_K6HelpersWithoutK6 runs; this test only keeps the three scripts from adding any of their own.
func TestNfrPerf_ReportScenariosAreConsistent(t *testing.T) {
	c := loadPerfConfig(t)
	compose, err := os.ReadFile(filepath.Join("..", "..", "..", "docker-compose.yml"))
	require.NoError(t, err)
	voters := float64(c.Seed.Users - c.Seed.Authors)
	for _, name := range []string{"s6_steady", "s7_fault", "s8_spike"} {
		sc, ok := c.Scenarios[name]
		require.True(t, ok, name)
		assert.True(t, sc.ReportOnly, "%s is report only", name)
		assert.Equal(t, "mixed", sc.Kind, name)
		raw, err := os.ReadFile(filepath.Join(perfDir, name+".js"))
		require.NoError(t, err, "a script per scenario")
		script := string(raw)
		assert.Contains(t, script, "reportOnly: true", "%s: the summary says REPORT, not NFR-PERF", name)
		assert.NotContains(t, script, "thresholds:", "%s: no threshold of its own", name)
		assert.NotContains(t, script, "k6/x/", "%s: no k6 extension (it could run a command)", name)
		mix := c.mix(name)
		require.NotEmpty(t, mix, name)
		var reads, votes, comments, auth, total float64
		for _, e := range mix {
			r, ok := c.Routes[e.Route]
			require.True(t, ok, "%s: route %s", name, e.Route)
			assert.Contains(t, perfVariants, e.name(), name)
			assert.Positive(t, e.Weight, name)
			total += e.Weight
			switch {
			case r.Kind == "read":
				reads += e.Weight
			case e.Route == "castVote":
				votes += e.Weight
			default:
				comments += e.Weight
			}
			if !r.Guest || e.Variant == "user" {
				auth += e.Weight
			}
		}
		assert.Equal(t, []float64{0.7, 0.2, 0.1}, []float64{reads / total, votes / total, comments / total}, "%s: architecture S6's mix", name)
		for _, pname := range []string{"full", "smoke"} {
			p, ok := sc.Profiles[pname]
			require.True(t, ok, "%s/%s", name, pname)
			assert.Positive(t, p.ProbeS, "%s/%s probe_s", name, pname)
			perVoter := p.peak() * 60 / voters // requests per voter per minute at the peak, all of the mix
			assert.LessOrEqual(t, perVoter*votes/total, 15.0, "%s/%s: votes per voter per minute, half of the limit 30", name, pname)
			assert.LessOrEqual(t, perVoter*comments/total, 5.0, "%s/%s: comments per voter per minute, half of the limit 10", name, pname)
			assert.LessOrEqual(t, perVoter*auth/total, 300.0, "%s/%s: user requests per voter per minute, half of 600", name, pname)
		}
	}
	// S6: windows of 5 minutes, and a segment of whole windows; the 30 minutes come from make perf-steady SEGMENTS=3
	s6 := c.Scenarios["s6_steady"].Profiles["full"]
	assert.Equal(t, 300.0, s6.WindowS)
	assert.Zero(t, int(s6.seconds())%int(s6.WindowS))
	mk, err := os.ReadFile(filepath.Join("..", "..", "..", "Makefile"))
	require.NoError(t, err)
	m := regexp.MustCompile(`(?m)^SEGMENTS\s+\?=\s*(\d+)$`).FindSubmatch(mk)
	require.NotNil(t, m, "Makefile: SEGMENTS ?= N")
	segments, _ := strconv.Atoi(string(m[1]))
	assert.Equal(t, 1800.0, float64(segments)*s6.seconds(), "make perf-steady: 30 minutes by default")
	// S7: each MIDDLEWARE value is a compose service; the cues stop, then start
	s7 := c.Scenarios["s7_fault"]
	assert.ElementsMatch(t, []string{"redis", "elasticsearch", "kafka"}, slices.Collect(maps.Keys(s7.Services)), "owner brief 2027-01-02 (3): Redis, Elasticsearch, Kafka")
	for k, svc := range s7.Services {
		assert.Regexp(t, regexp.MustCompile(`(?m)^  `+regexp.QuoteMeta(svc)+`:$`), string(compose), "%s: compose service %s", k, svc)
	}
	for pname, p := range s7.Profiles {
		require.Len(t, p.Cues, 2, pname)
		assert.Equal(t, "stop", p.Cues[0].Action, pname)
		assert.Equal(t, "start", p.Cues[1].Action, pname)
		assert.Less(t, p.Cues[0].AtS, p.Cues[1].AtS, pname)
	}
}

// TestNfrPerf_RunsFitTheTokenLife: the seed's tokens live account.MaxAccessTTL (15 min); every profile plus the
// minute of margin perf/lib.js checkSeed keeps ends before that (make perf signs new tokens per scenario).
func TestNfrPerf_RunsFitTheTokenLife(t *testing.T) {
	c := loadPerfConfig(t)
	// S3 has no stages: its longest run is the sum of the four limits s3_hot_vote.js declares, which it also passes
	// to checkSeed and uses in its options (read from the script, so changing one there is checked here)
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "perf", "s3_hot_vote.js"))
	require.NoError(t, err)
	script := string(raw)
	s3 := 0
	for _, name := range []string{"SETUP_S", "RUN_S", "GRACEFUL_S", "TEARDOWN_S"} {
		m := regexp.MustCompile(`(?m)^const ` + name + ` = (\d+);`).FindStringSubmatch(script)
		require.NotNil(t, m, "s3_hot_vote.js declares %s", name)
		v, _ := strconv.Atoi(m[1])
		s3 += v
	}
	assert.Contains(t, script, "checkSeed(SETUP_S + RUN_S + GRACEFUL_S + TEARDOWN_S, N)")
	for _, use := range []string{"setupTimeout: `${SETUP_S}s`", "maxDuration: `${RUN_S}s`", "gracefulStop: `${GRACEFUL_S}s`", "teardownTimeout: `${TEARDOWN_S}s`"} {
		assert.Contains(t, script, use)
	}
	for name, sc := range c.Scenarios {
		for pname, p := range sc.Profiles {
			secs := p.seconds()
			if p.ConcurrentUsers > 0 {
				secs = float64(s3)
			}
			assert.Less(t, time.Duration(secs+60)*time.Second, account.MaxAccessTTL, "%s/%s", name, pname)
		}
	}
}

// TestNfrPerf_SeedIsLargeEnough: the seed has enough voters that S2 at its peak averages ≤ 10 writes per voter per
// minute (ratelimit.vote_per_user_per_minute is 30: random bursts must not reach it), that S1's user reads stay far
// under ratelimit.user_per_minute (600), and that S3 has one different voter per concurrent vote.
func TestNfrPerf_SeedIsLargeEnough(t *testing.T) {
	c := loadPerfConfig(t)
	require.NoError(t, c.Seed.validate())
	voters := float64(c.Seed.Users - c.Seed.Authors)
	assert.LessOrEqual(t, c.Scenarios["s2_write"].Profiles["full"].peak()*60/voters, 10.0, "S2 writes per voter per minute")
	var userShare, total float64
	for _, e := range c.Scenarios["s1_read"].Mix {
		total += e.Weight
		if e.Variant == "user" {
			userShare += e.Weight
		}
	}
	assert.LessOrEqual(t, c.Scenarios["s1_read"].Profiles["full"].peak()*userShare/total*60/voters, 60.0, "S1 user reads per voter per minute")
	assert.GreaterOrEqual(t, voters, float64(c.Scenarios["s3_hot_vote"].Profiles["full"].ConcurrentUsers), "S3 voters")
	// the seed likes stay far under the vote limit too
	assert.LessOrEqual(t, float64(c.Seed.Claims*c.Seed.LikesPerClaim)/voters, 10.0, "seed likes per voter")
}

// TestNfrPerf_SeedClaimsAreValid: the seeded claims satisfy CreateClaimRequest (title 5..120 characters, a Domain
// of the contract), have distinct titles and URLs on the seed host, each title contains a search term, and the
// lookup domain_hash is SHA-256 of the host cut to 16 hex characters.
func TestNfrPerf_SeedClaimsAreValid(t *testing.T) {
	c := loadPerfConfig(t)
	doc, err := openapi3.NewLoader().LoadFromFile(filepath.Join("..", "..", "..", "api", "openapi.yaml"))
	require.NoError(t, err)
	var enum []string
	for _, v := range doc.Components.Schemas["Domain"].Value.Enum {
		enum = append(enum, v.(string))
	}
	titles, urls := map[string]bool{}, map[string]bool{}
	for n := range c.Seed.Claims {
		title, topic, url, domain, author := perfClaimSpec(c.Seed, n)
		assert.True(t, utf8.RuneCountInString(title) >= 5 && utf8.RuneCountInString(title) <= 120, title)
		assert.Contains(t, enum, domain)
		assert.True(t, strings.HasPrefix(title, perfTitlePrefix) && strings.HasSuffix(title, topic), title)
		assert.True(t, strings.HasPrefix(url, "https://"+c.Seed.Host+"/news/"), url)
		assert.Less(t, author, c.Seed.Authors)
		assert.True(t, slices.ContainsFunc(c.Seed.SearchTerms, func(s string) bool { return strings.Contains(title, s) }), title)
		assert.False(t, titles[title] || urls[url], "claim %d repeats a title or URL", n)
		titles[title], urls[url] = true, true
	}
	sum := sha256.Sum256([]byte(c.Seed.Host))
	assert.Equal(t, hex.EncodeToString(sum[:8]), perfDomainHash(c.Seed.Host))
	assert.Regexp(t, `^[0-9a-f]{16}$`, perfDomainHash(c.Seed.Host), "LookupRequest.domain_hash pattern")
	assert.Error(t, perfSeedConfig{Users: 10, Authors: 10, Claims: 1, Host: "h", SearchTerms: []string{"x"}}.validate(), "authors < users")
	assert.Error(t, perfSeedConfig{Users: 10, Authors: 1, Claims: 1, Host: "Perf.Host", SearchTerms: []string{"x"}}.validate(), "host lower-case")
}

// TestNfrPerf_SeedLargeClaimsAreValid (CI-O-009 (3)): the large size is 100 000 claims; each large claim satisfies
// CreateClaimRequest like the default ones, has a distinct URL on the seed host that normalises to itself (the
// lookup hit finds its source), its number reads back from its title, and its title never looks like a default
// claim's (so neither seed reads the other's claims). The topics of the miss variant vary (400 at this config).
func TestNfrPerf_SeedLargeClaimsAreValid(t *testing.T) {
	c := loadPerfConfig(t)
	require.NoError(t, c.Seed.validateLarge())
	assert.Equal(t, 100000, c.Seed.Large.Claims, "CI-O-009 (3): 100 000 claims")
	assert.GreaterOrEqual(t, c.Seed.Users-c.Seed.Authors, c.Seed.Large.LikesPerClaim)
	urls, topics := map[string]bool{}, map[string]bool{}
	for _, n := range []int{0, 1, 7, 8, 79, 80, 399, 400, 12345, c.Seed.Large.Claims - 1} {
		title, topic, url, domain, author := perfLargeClaimSpec(c.Seed, n)
		assert.True(t, utf8.RuneCountInString(title) >= 5 && utf8.RuneCountInString(title) <= 120, title)
		assert.True(t, strings.HasSuffix(title, topic), title)
		assert.Contains(t, perfDomains, domain)
		assert.Less(t, author, c.Seed.Large.Authors)
		assert.Equal(t, n, perfLargeIndex(title), title)
		norm, err := lookup.NormalizeURL(url, nil)
		require.NoError(t, err)
		assert.Equal(t, url, norm.URL, "the URL is already normal")
		assert.False(t, urls[url], "claim %d repeats a URL", n)
		urls[url] = true
	}
	for n := range c.Seed.Large.Claims {
		_, topic, _, _, _ := perfLargeClaimSpec(c.Seed, n)
		topics[topic] = true
	}
	assert.Len(t, topics, len(c.Seed.SearchTerms)*len(perfPlaces)*len(perfSuffixes), "distinct topics of the miss variant")
	for n := range c.Seed.Claims {
		title, _, _, _, _ := perfClaimSpec(c.Seed, n)
		assert.Equal(t, -1, perfLargeIndex(title), "a default claim is not a large one: %s", title)
	}
	for _, bad := range []string{"[压测] L12x 号：", "[压测] 0001 号：x", "L000001 号：x", "[压测] L-1 号：x"} {
		assert.Equal(t, -1, perfLargeIndex(bad), bad)
	}
	bad := c.Seed
	bad.Large.Batch = 0
	assert.Error(t, bad.validateLarge())
	bad = c.Seed
	bad.Large.LikesPerClaim = c.Seed.Users
	assert.Error(t, bad.validateLarge(), "more likes per claim than voters")
	bad = c.Seed
	bad.Large.EvidencePerClaim = c.Seed.Large.Authors
	assert.Error(t, bad.validateLarge(), "as many evidence items as authors: one would be the claim's creator")
}

// TestNfrPerf_SeedLargeEvidenceIsValid (CI-B-029 (1)): the large size seeds 3 evidence items per claim; each passes
// the evidences table's checks (stance, body length, an http(s) source), carries the mark perf-clean looks for, and
// the items of one claim have different authors, none of them the claim's creator; both stances occur.
func TestNfrPerf_SeedLargeEvidenceIsValid(t *testing.T) {
	c := loadPerfConfig(t)
	assert.Equal(t, 3, c.Seed.Large.EvidencePerClaim, "CI-B-029 (1): 3 evidence items per large claim")
	stances := map[string]int{}
	for _, n := range []int{0, 1, 49, 50, 12345, c.Seed.Large.Claims - 1} {
		_, _, claimURL, _, creator := perfLargeClaimSpec(c.Seed, n)
		authors := map[int]bool{}
		for j := range c.Seed.Large.EvidencePerClaim {
			author, stance, body, url := perfLargeEvidenceSpec(c.Seed, n, j)
			assert.Contains(t, []string{"support", "refute"}, stance)
			stances[stance]++
			assert.True(t, strings.HasPrefix(body, perfLargeEvidenceMark), body)
			assert.LessOrEqual(t, utf8.RuneCountInString(body), 1000, body)
			assert.True(t, strings.HasPrefix(url, claimURL+"/"), url)
			assert.Less(t, author, c.Seed.Large.Authors)
			assert.NotEqual(t, creator, author, "claim %d item %d is by the claim's creator", n, j)
			assert.False(t, authors[author], "claim %d repeats author %d", n, author)
			authors[author] = true
		}
	}
	assert.Positive(t, stances["support"])
	assert.Positive(t, stances["refute"])
}

// TestNfrPerf_CleanDropsLargeFromSeedFile: after make perf-clean the seed file lists only the default claims (the
// large ones carry Author -1), so the next run sends no request for a deleted claim; users, tokens and the rest stay.
func TestNfrPerf_CleanDropsLargeFromSeedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seed.json")
	require.NoError(t, dropLargeFromSeedFile(path), "no seed file: nothing to do")
	file := perfSeedFile{Version: perfSeedVersion, Authors: 1, Users: []perfUser{{ID: "U1", Token: "t1"}},
		Claims: []perfClaim{{ID: "A", Author: 0}, {ID: "B", Author: 3}, {ID: "L0", Author: -1}, {ID: "L1", Author: -1}}}
	require.NoError(t, writePerfSeedFile(path, file))
	require.NoError(t, dropLargeFromSeedFile(path))
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var got perfSeedFile
	require.NoError(t, json.Unmarshal(raw, &got))
	assert.Equal(t, []perfClaim{{ID: "A", Author: 0}, {ID: "B", Author: 3}}, got.Claims)
	assert.Equal(t, file.Users, got.Users)
	require.NoError(t, os.WriteFile(path, []byte(`{"version": 9}`), 0o600))
	assert.Error(t, dropLargeFromSeedFile(path), "not a seed file of this version")
}

// TestNfrPerf_SeedRefusedInProduction: the command refuses to run unless YT_ENV is dev or ci (fail closed).
func TestNfrPerf_SeedRefusedInProduction(t *testing.T) {
	err := runSeedPerf(context.Background(), Deps{Cfg: config.Config{Env: "prod", Production: true}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refused")
}
