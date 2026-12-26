package main

import (
	"context"
	"os"
	"testing"
	"unicode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/config"
)

// TestFR_RV_6_SeedReviewers_RefusedInProduction: the command stops before it touches the database (Pool is nil).
func TestFR_RV_6_SeedReviewers_RefusedInProduction(t *testing.T) {
	err := runSeedReviewers(context.Background(), Deps{Cfg: config.Config{Env: "prod", Production: true}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refused")
}

func TestFR_RV_6_SeedReviewers_UnknownDomain(t *testing.T) {
	old := os.Args
	t.Cleanup(func() { os.Args = old })
	os.Args = []string{"worker", cmdSeedReviewers, "astrology"}
	err := runSeedReviewers(context.Background(), Deps{Cfg: config.Config{Env: "dev"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "usage")
}

func TestFR_RV_6_SeedReviewers_ExtraArgumentsRefused(t *testing.T) {
	old := os.Args
	t.Cleanup(func() { os.Args = old })
	os.Args = []string{"worker", cmdSeedReviewers, "health", "finance"}
	err := runSeedReviewers(context.Background(), Deps{Cfg: config.Config{Env: "dev"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "usage")
}

func TestFR_RV_6_SeedReviewers_PasswordIsValid(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		p, err := seedPassword()
		require.NoError(t, err)
		var letter, digit bool
		for _, r := range p {
			letter = letter || unicode.IsLetter(r)
			digit = digit || unicode.IsDigit(r)
		}
		assert.True(t, letter && digit && len(p) >= 8 && len(p) <= 64, p)
		assert.False(t, seen[p])
		seen[p] = true
	}
}
