package main

// Agent D (a3): perf/config.json as the NFR-PERF tools read it (the k6 scripts read the same file): the tests of
// seed_perf_test.go, the Go baseline driver (perf_driver.go) and `worker perf-compare` (perf_compare.go).

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
)

// perfConfig is perf/config.json, as far as the tests, the baseline driver and perf-compare read it.
type perfConfig struct {
	Targets struct {
		ReadP99Ms        float64 `json:"read_p99_ms"`
		WriteP99Ms       float64 `json:"write_p99_ms"`
		WriteP99ReportMs float64 `json:"write_p99_report_ms"` // report only (CI-D-014 (2)), never asserted on a run
		ReadPeakQPS      float64 `json:"read_peak_qps"`
		WritePeakQPS     float64 `json:"write_peak_qps"`
		MaxErrorRate     float64 `json:"max_error_rate"`
	} `json:"targets"`
	Routes    map[string]perfRoute    `json:"routes"`
	Scenarios map[string]perfScenario `json:"scenarios"`
	Seed      perfSeedConfig          `json:"seed"`
}

type perfRoute struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	Guest  bool   `json:"guest"`
}

type perfScenario struct {
	Kind     string                 `json:"kind"`
	Mix      []perfMixEntry         `json:"mix"`
	Profiles map[string]perfProfile `json:"profiles"`
	// The report-only scenarios S6, S7, S8 (CI-O-016; perf/observe.js): never part of NFR-PERF's judgement. MixFrom
	// takes another scenario's mix; Services maps S7's MIDDLEWARE values to compose services.
	ReportOnly bool              `json:"report_only"`
	MixFrom    string            `json:"mix_from"`
	Services   map[string]string `json:"services"`
}

// mix is the scenario's own mix, or the one of MixFrom.
func (c perfConfig) mix(name string) []perfMixEntry {
	sc := c.Scenarios[name]
	if len(sc.Mix) == 0 && sc.MixFrom != "" {
		return c.Scenarios[sc.MixFrom].Mix
	}
	return sc.Mix
}

type perfMixEntry struct {
	Route   string  `json:"route"`
	Variant string  `json:"variant"`
	Weight  float64 `json:"weight"`
}

// name is the "route/variant" key the driver builds requests by.
func (e perfMixEntry) name() string { return e.Route + "/" + e.Variant }

type perfProfile struct {
	Stages []struct {
		DurationS float64 `json:"duration_s"`
		QPS       float64 `json:"qps"`
	} `json:"stages"`
	MaxVUs          int `json:"max_vus"`
	ConcurrentUsers int `json:"concurrent_users"`
	// report-only scenarios (perf/observe.js checks the timeline itself; the Go test the rest)
	WindowS float64 `json:"window_s"`
	BucketS float64 `json:"bucket_s"`
	ProbeS  float64 `json:"probe_s"`
	Cues    []struct {
		AtS    float64 `json:"at_s"`
		Action string  `json:"action"`
	} `json:"cues"`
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

// readPerfConfig reads perf/config.json from path.
func readPerfConfig(path string) (perfConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return perfConfig{}, err
	}
	var c perfConfig
	if err := json.Unmarshal(raw, &c); err != nil {
		return perfConfig{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}
