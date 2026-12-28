package bounty

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	"github.com/AryaII/yourtrust/server/internal/ledger"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// B3b and B8b (docs/state-machines.md §1): system rules into refunded with reason ai_failed; on an AI bounty they
// build P-REFUND only (no hold to release) and keep hold_state 'none'.
func TestFR_BT_11_AIFailedRules(t *testing.T) {
	for _, c := range []struct {
		from Status
		id   string
	}{{StatusOpen, "B3b"}, {StatusInProgress, "B3b"}, {StatusAIPrecheck, "B8b"}} {
		r, ok := Lookup(c.from, TrigAIFailed)
		require.True(t, ok, c.from)
		assert.Equal(t, c.id, r.ID)
		assert.Equal(t, StatusRefunded, r.To)
		assert.Equal(t, ActorSystem, r.Actor)
		assert.Equal(t, "ai_failed", r.Reason)

		taker := ids.NewULID()
		b := bountydb.Bounty{ID: ids.NewULID(), PosterID: ids.NewULID(), TakerID: &taker, Status: string(c.from),
			Mode: ModeAI, Reward: 100, Fee: 1, HoldState: HoldNone}
		ps, hold, err := rulePostings(b, r)
		require.NoError(t, err)
		require.Len(t, ps, 1, "P-REFUND only")
		assert.Equal(t, ledger.RefundPosting(b.ID, b.PosterID, 100), ps[0])
		assert.Equal(t, HoldNone, hold)
	}
	for _, st := range []Status{StatusPendingAcceptance, StatusRejected, StatusArbitrating, StatusCompleted, StatusRefunded, StatusCancelled} {
		_, ok := Lookup(st, TrigAIFailed)
		assert.False(t, ok, st)
	}
}

// Guards in apply (tx nil: refused before anything touches the transaction): ai_failed only on mode=ai, B8b only on
// the third failure, B8 never on mode=ai.
func TestFR_BT_11_AIFailedGuards(t *testing.T) {
	s := &Service{}
	taker := ids.NewULID()
	mk := func(st Status, mode string, count int16) bountydb.Bounty {
		hold, held := int64(0), HoldNone
		if mode == ModeHuman {
			hold, held = 20, HoldHeld
		}
		return bountydb.Bounty{ID: ids.NewULID(), PosterID: ids.NewULID(), TakerID: &taker, Status: string(st), Mode: mode,
			Reward: 100, CompensationHold: hold, HoldState: held, Version: 2, PreCheckCount: count}
	}
	for _, c := range []struct {
		b    bountydb.Bounty
		trig Trigger
	}{
		{mk(StatusOpen, ModeHuman, 0), TrigAIFailed},
		{mk(StatusInProgress, ModeHuman, 0), TrigAIFailed},
		{mk(StatusAIPrecheck, ModeHuman, 2), TrigAIFailed},
		{mk(StatusAIPrecheck, ModeAI, 0), TrigAIFailed},
		{mk(StatusAIPrecheck, ModeAI, 1), TrigAIFailed},
		{mk(StatusAIPrecheck, ModeAI, 2), TrigPrecheckFailedFinal},
	} {
		_, err := s.apply(context.Background(), nil, c.b, c.trig, nil, time.Now(), Effects{})
		require.ErrorIs(t, err, yterr.ErrIllegalState, "%s on %s %s count %d", c.trig, c.b.Mode, c.b.Status, c.b.PreCheckCount)
	}
}

func TestFR_BT_11_VerifyEvidenceRefs(t *testing.T) {
	ok := VerifyEvidence{Stance: "support", Body: "  公告原文。 ", SourceURL: "https://a.example/n"}
	refs, err := verifyEvidenceRefs([]VerifyEvidence{ok})
	require.NoError(t, err)
	var stored []map[string]any
	require.NoError(t, json.Unmarshal(refs, &stored))
	assert.Equal(t, []map[string]any{{"stance": "support", "body": "公告原文。", "source_url": "https://a.example/n"}}, stored)

	_, err = verifyEvidenceRefs(nil)
	assert.ErrorIs(t, err, ErrVerifyInvalid)
	bad := ok
	bad.SourceURL = "javascript:alert(1)"
	_, err = verifyEvidenceRefs([]VerifyEvidence{ok, bad})
	require.ErrorIs(t, err, ErrVerifyInvalid)
	assert.Contains(t, err.Error(), "evidence[1].source_url")
	assert.NotContains(t, err.Error(), "javascript", "the error names the field, never the content")
}

func TestFR_BT_11_VerifyProcess(t *testing.T) {
	out, err := verifyProcess(json.RawMessage(`{"steps":0,"searches":0,"sources_read":0,"sources_used":0,"sources_dropped":[],"stopped_by":"budget","duration_ms":0}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{"steps":0,"searches":0,"sources_read":0,"sources_used":0,"sources_dropped":[],"stopped_by":"budget","duration_ms":0}`, string(out))
	for _, raw := range []string{"", "null", " "} {
		out, err := verifyProcess(json.RawMessage(raw))
		require.NoError(t, err)
		assert.Nil(t, out, "absent process → ai_process NULL")
	}
	_, err = verifyProcess(json.RawMessage(`{"steps":1}`))
	assert.ErrorIs(t, err, ErrVerifyInvalid)
}

// CI-C-018: sources_dropped_total is optional; when present an integer ≥ the length of sources_dropped.
func TestFR_BT_11_VerifyProcessDroppedTotal(t *testing.T) {
	const head = `{"steps":1,"searches":1,"sources_read":1,"sources_used":1,"stopped_by":"finished","duration_ms":1,` +
		`"sources_dropped":[{"url":"https://a.example/x","reason":"duplicate"}]`
	for total, ok := range map[string]bool{`1`: true, `25`: true, `0`: false, `-1`: false, `1.5`: false, `null`: false,
		`"1"`: false, `true`: false} {
		out, err := verifyProcess(json.RawMessage(head + `,"sources_dropped_total":` + total + `}`))
		if !ok {
			assert.ErrorIs(t, err, ErrVerifyInvalid, total)
			assert.Contains(t, err.Error(), "sources_dropped_total", total)
			continue
		}
		require.NoError(t, err, total)
		var got map[string]any
		require.NoError(t, json.Unmarshal(out, &got))
		assert.Equal(t, total, fmt.Sprint(got["sources_dropped_total"]), "stored as sent")
	}
	out, err := verifyProcess(json.RawMessage(head + `}`))
	require.NoError(t, err)
	assert.NotContains(t, string(out), "sources_dropped_total", "absent stays absent")
}
