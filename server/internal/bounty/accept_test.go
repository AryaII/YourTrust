package bounty

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// testTiming is the seeded config (db/migrations/0002_seed_config.up.sql): 48 h, 48 h, 30 days.
var testTiming = Timing{AcceptanceTimeout: 48 * time.Hour, ResponseTimeout: 48 * time.Hour, ResultPublicAfter: 30 * 24 * time.Hour}

func TestFR_BT_6_ParseReject(t *testing.T) {
	ten := strings.Repeat("证", 10)
	cases := []struct {
		name, body, want string
		field            string // "" = valid
	}{
		{"ten characters", `{"reason":"` + ten + `"}`, ten, ""},
		{"trimmed to ten", `{"reason":"  ` + ten + "\\n" + `"}`, ten, ""},
		{"500 characters", `{"reason":"` + strings.Repeat("a", 500) + `"}`, strings.Repeat("a", 500), ""},
		{"line breaks and tabs inside", `{"reason":"第一行原因说明\n\t第二行"}`, "第一行原因说明\n\t第二行", ""},
		{"nine characters", `{"reason":"` + strings.Repeat("证", 9) + `"}`, "", "reason"},
		{"ten with spaces only after trim nine", `{"reason":"   ` + strings.Repeat("证", 9) + `   "}`, "", "reason"},
		{"501 characters", `{"reason":"` + strings.Repeat("a", 501) + `"}`, "", "reason"},
		{"missing", `{}`, "", "reason"},
		{"null", `{"reason":null}`, "", "reason"},
		{"number", `{"reason":1234567890}`, "", "reason"},
		{"control character", `{"reason":"原因说明很充分\u0000的内容"}`, "", "reason"},
		{"not an object", `["证据不足证据不足证据不足"]`, "", "body"},
		{"not json", `reason`, "", "body"},
		{"empty body", ``, "", "body"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ParseReject([]byte(c.body))
			if c.field == "" {
				require.NoError(t, err)
				assert.Equal(t, c.want, got)
				return
			}
			var e *yterr.Error
			require.ErrorAs(t, err, &e)
			assert.Equal(t, 400, e.Status)
			fields := e.Details.(map[string]any)["fields"].([]yterr.FieldError)
			require.NotEmpty(t, fields)
			assert.Equal(t, c.field, fields[0].Field)
		})
	}
}

// ruleColumns: B9 and B9b start the 48 h acceptance timer, B11 the 48 h response timer and stores the reason, B10
// stamps result_public_at (B14 and B16 too: TestFR_BT_9_RuleColumnsArbitration); leaving pending_acceptance or rejected clears due_at; everything else passes through.
func TestFR_BT_6_RuleColumns(t *testing.T) {
	now := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	old := now.Add(-time.Hour)
	reason := "旧的不通过原因写在这里"
	b := bountydb.Bounty{ID: ids.NewULID(), DueAt: &old, RejectReason: &reason}

	col := func(tr Trigger, eff Effects) columns {
		t.Helper()
		var rule Rule
		for _, r := range Rules {
			if r.Trigger == tr {
				rule = r
				break
			}
		}
		c, err := ruleColumns(b, rule, now, eff)
		require.NoError(t, err, tr)
		return c
	}

	c := col(TrigPrecheckPassed, Effects{Timing: testTiming})
	assert.Equal(t, now.Add(48*time.Hour), *c.dueAt)
	assert.False(t, c.precheckSkipped)

	c = col(TrigPrecheckSkipped, Effects{Timing: testTiming})
	assert.Equal(t, now.Add(48*time.Hour), *c.dueAt)
	assert.True(t, c.precheckSkipped, "B9b: ai_precheck_skipped")

	c = col(TrigReject, Effects{Timing: Timing{AcceptanceTimeout: time.Hour, ResponseTimeout: 5 * time.Hour, ResultPublicAfter: time.Hour}, RejectReason: "新的原因新的原因新的原因"})
	assert.Equal(t, now.Add(5*time.Hour), *c.dueAt, "B11 uses the taker response timeout")
	assert.Equal(t, "新的原因新的原因新的原因", *c.rejectReason)

	for _, tr := range []Trigger{TrigAccept, TrigAutoAccept} {
		c = col(tr, Effects{Timing: testTiming})
		assert.Nil(t, c.dueAt, "%s clears the timer", tr)
		assert.Equal(t, now.Add(30*24*time.Hour), *c.resultPublicAt, tr)
		assert.Equal(t, reason, *c.rejectReason, "%s keeps the reason", tr)
	}
	for _, tr := range []Trigger{TrigAcceptResult, TrigAutoAcceptResult, TrigRequestArbitration, TrigForceRefund, TrigCancel} {
		c = col(tr, Effects{})
		assert.Nil(t, c.dueAt, "%s clears the timer", tr)
		assert.Nil(t, c.resultPublicAt, tr)
		assert.Equal(t, reason, *c.rejectReason, tr)
	}
}

// CI-A-031 (2): B14 and B16 reach completed and set result_public_at = now + result_public_days, as B10 does; without
// that timer they are an error (nothing is written). B15 ends refunded and passes the column through.
func TestFR_BT_9_RuleColumnsArbitration(t *testing.T) {
	now := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	b := bountydb.Bounty{ID: ids.NewULID()}
	rule := func(tr Trigger) Rule {
		t.Helper()
		r, ok := Lookup(StatusArbitrating, tr)
		require.True(t, ok, tr)
		return r
	}
	for _, tr := range []Trigger{TrigArbitratedTaker, TrigMediated} {
		c, err := ruleColumns(b, rule(tr), now, Effects{Timing: Timing{ResultPublicAfter: 30 * 24 * time.Hour}})
		require.NoError(t, err, tr)
		require.NotNil(t, c.resultPublicAt, tr)
		assert.Equal(t, now.Add(30*24*time.Hour), *c.resultPublicAt, tr)
		assert.Nil(t, c.dueAt, tr)

		_, err = ruleColumns(b, rule(tr), now, Effects{})
		require.Error(t, err, "%s without result_public_days", tr)
	}
	c, err := ruleColumns(b, rule(TrigArbitratedPoster), now, Effects{})
	require.NoError(t, err)
	assert.Nil(t, c.resultPublicAt, "B15 ends refunded: no public time")
}

// A rule that needs timing (B9, B9b, B10, B11) or a reason (B11) refuses to run without it, before anything touches
// the transaction (tx is nil here).
func TestFR_BT_6_ApplyNeedsTimingAndReason(t *testing.T) {
	s := &Service{}
	taker := ids.NewULID()
	mk := func(st Status) bountydb.Bounty {
		return bountydb.Bounty{ID: ids.NewULID(), PosterID: ids.NewULID(), TakerID: &taker, Status: string(st),
			Mode: ModeHuman, Reward: 10, CompensationHold: 2, HoldState: HoldHeld, Version: 1}
	}
	for _, c := range []struct {
		from Status
		tr   Trigger
		eff  Effects
		msg  string
	}{
		{StatusAIPrecheck, TrigPrecheckPassed, Effects{}, "timing not given"},
		{StatusAIPrecheck, TrigPrecheckSkipped, Effects{}, "timing not given"},
		{StatusPendingAcceptance, TrigAccept, Effects{}, "timing not given"},
		{StatusPendingAcceptance, TrigAutoAccept, Effects{}, "timing not given"},
		{StatusPendingAcceptance, TrigReject, Effects{RejectReason: "原因原因原因原因原因"}, "timing not given"},
		{StatusPendingAcceptance, TrigReject, Effects{Timing: testTiming}, "reject without a reason"},
	} {
		_, err := s.apply(context.Background(), nil, mk(c.from), c.tr, nil, time.Now(), c.eff)
		require.Error(t, err, c.tr)
		assert.Contains(t, err.Error(), c.msg, c.tr)
	}
}
