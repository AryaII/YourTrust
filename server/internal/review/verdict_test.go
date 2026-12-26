package review

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestFR_RV_3_Decide_EveryCombination walks all 27 ordered triples of supported, refuted and insufficient. The
// expectation is computed here, not taken from Decide: a verdict exists only when two reviewers agree on the same
// pole (supported or refuted, CI-001); every other triple, including any with two or three insufficient votes, leaves
// the claim without a verdict (PRD FR-RV-3 「不满足时保持「尚无定论」」, §3 C3).
func TestFR_RV_3_Decide_EveryCombination(t *testing.T) {
	all := []string{DecisionSupported, DecisionRefuted, DecisionInsufficient}
	verdicts, none := 0, 0
	for _, a := range all {
		for _, b := range all {
			for _, c := range all {
				votes := []string{a, b, c}
				t.Run(strings.Join(votes, "-"), func(t *testing.T) {
					want := "no_verdict"
					for _, pole := range []string{DecisionSupported, DecisionRefuted} {
						n := 0
						for _, v := range votes {
							if v == pole {
								n++
							}
						}
						if n >= 2 {
							want = pole
						}
					}
					out := Decide(map[string]string{"r1": a, "r2": b, "r3": c})
					assert.Equal(t, want, out.Result)
					if want == "no_verdict" {
						assert.Nil(t, out.DissentReviewer, "no verdict, no dissenter")
						assert.Nil(t, out.DissentDecision)
						none++
					} else {
						verdicts++
					}
				})
			}
		}
	}
	// 7 triples per pole have at least two of it (3 with exactly two plus another value, times 2 values, plus 1 with
	// three): 14 verdicts, 13 without one.
	assert.Equal(t, 14, verdicts)
	assert.Equal(t, 13, none)
}
