package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
)

// perfDir is the repository's perf/ directory, seen from this package.
var perfDir = filepath.Join("..", "..", "..", "perf")

// perfConfig is perf/config.json, as far as the tests and the baseline driver read it.
type perfConfig struct {
	Targets struct {
		ReadP99Ms        float64 `json:"read_p99_ms"`
		WriteP99Ms       float64 `json:"write_p99_ms"`
		WriteP99ReportMs float64 `json:"write_p99_report_ms"` // report only (CI-D-014 (2)), never asserted on a run
		ReadPeakQPS      float64 `json:"read_peak_qps"`
		WritePeakQPS     float64 `json:"write_peak_qps"`
		MaxErrorRate     float64 `json:"max_error_rate"`
	} `json:"targets"`
	Routes map[string]struct {
		Method string `json:"method"`
		Path   string `json:"path"`
		Kind   string `json:"kind"`
		Guest  bool   `json:"guest"`
	} `json:"routes"`
	Scenarios map[string]perfScenario `json:"scenarios"`
	Seed      perfSeedConfig          `json:"seed"`
}

type perfScenario struct {
	Kind string `json:"kind"`
	Mix  []struct {
		Route   string  `json:"route"`
		Variant string  `json:"variant"`
		Weight  float64 `json:"weight"`
	} `json:"mix"`
	Profiles map[string]perfProfile `json:"profiles"`
}

type perfProfile struct {
	Stages []struct {
		DurationS float64 `json:"duration_s"`
		QPS       float64 `json:"qps"`
	} `json:"stages"`
	MaxVUs          int `json:"max_vus"`
	ConcurrentUsers int `json:"concurrent_users"`
}

// seconds is the length of an arrival-rate profile (perf/lib.js arrivalRate).
func (p perfProfile) seconds() float64 {
	var s float64
	for _, st := range p.Stages {
		s += st.DurationS
	}
	return s
}

// peak is the highest rate of an arrival-rate profile.
func (p perfProfile) peak() float64 {
	var q float64
	for _, st := range p.Stages {
		q = math.Max(q, st.QPS)
	}
	return q
}

func loadPerfConfig(t *testing.T) perfConfig {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(perfDir, "config.json"))
	require.NoError(t, err)
	var c perfConfig
	require.NoError(t, json.Unmarshal(raw, &c))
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

// perfVariants are the request variants the Go baseline driver builds (perf_baseline_integration_test.go); they
// must be exactly those of perf/lib.js request().
var perfVariants = []string{
	"lookupClaims/hit", "lookupClaims/miss", "getClaim/guest", "getClaim/user", "getHotClaims/guest",
	"searchClaims/guest", "castVote/like", "castVote/credibility", "createComment/user",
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

// TestNfrPerf_RunsFitTheTokenLife: the seed's tokens live account.MaxAccessTTL (15 min); every profile plus the
// minute of margin perf/lib.js checkSeed keeps ends before that (make perf signs new tokens per scenario).
func TestNfrPerf_RunsFitTheTokenLife(t *testing.T) {
	c := loadPerfConfig(t)
	for name, sc := range c.Scenarios {
		for pname, p := range sc.Profiles {
			secs := p.seconds()
			if p.ConcurrentUsers > 0 {
				secs = 240 // s3_hot_vote.js checkSeed(240, N)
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

// TestNfrPerf_SeedRefusedInProduction: the command refuses to run unless YT_ENV is dev or ci (fail closed).
func TestNfrPerf_SeedRefusedInProduction(t *testing.T) {
	err := runSeedPerf(context.Background(), Deps{Cfg: config.Config{Env: "prod", Production: true}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refused")
}
