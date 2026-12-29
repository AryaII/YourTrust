package notification

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

var longTitle = strings.Repeat("长", 300)

// TestFR_AC_5_BountyTemplates: every reason of the table names its parties and writes a Chinese title and a body of at
// most 200 characters (a 300-character claim title is cut to 40), linking to the bounty; a party that is absent (no
// taker) gets nothing; a reason not in the table makes no note.
func TestFR_AC_5_BountyTemplates(t *testing.T) {
	f := BountyFacts{ClaimID: ids.NewULID(), PosterID: ids.NewULID(), TakerID: ids.NewULID()}
	b := ids.NewULID()
	for reason, texts := range bountyTexts {
		notes := bountyNotes(b, reason, longTitle, f)
		require.Len(t, notes, len(texts), reason)
		for i, n := range notes {
			want := f.PosterID
			if texts[i].to == toTaker {
				want = f.TakerID
			}
			require.Equal(t, want, n.UserID, reason)
			require.Equal(t, TypeBountyStatus, n.Type)
			require.NotEmpty(t, n.Title)
			require.LessOrEqual(t, utf8.RuneCountInString(n.Body), maxBodyRunes, reason)
			require.Contains(t, n.Body, strings.Repeat("长", maxTitleInBodyRunes-1)+"…", reason)
			require.Equal(t, &link{linkBounty, b}, n.Link)
			require.Equal(t, reason, n.Facts["reason"])
		}
	}
	require.Equal(t, "你的核实结果被驳回", bountyNotes(b, "rejected", "某路段将封闭一周", f)[0].Title)
	require.Equal(t, "悬赏「某路段将封闭一周」的发起人驳回了你的提交。你可以在 48 小时内接受结果或申请仲裁。",
		bountyNotes(b, "rejected", "某路段将封闭一周", f)[0].Body)
	require.Empty(t, bountyNotes(b, "rejected", "x", BountyFacts{PosterID: f.PosterID}), "no taker: nobody to tell")
	for _, r := range []string{"published", "submitted", "cancelled", "arbitration_requested", "forced"} {
		require.Empty(t, bountyNotes(b, r, "x", f), r)
	}
}

// TestFR_AC_5_BountyWithoutTakerTemplates (CI-B-028 (3)): no_taker, reopened and ai_failed tell the poster only (a
// bounty with no taker included); precheck_failed tells the taker only.
func TestFR_AC_5_BountyWithoutTakerTemplates(t *testing.T) {
	poster, taker, b := ids.NewULID(), ids.NewULID(), ids.NewULID()
	for reason, title := range map[string]string{"no_taker": "悬赏无人接单", "reopened": "悬赏已重新开放", "ai_failed": "AI 核实未完成"} {
		for _, f := range []BountyFacts{{PosterID: poster}, {PosterID: poster, TakerID: taker}} {
			notes := bountyNotes(b, reason, "某路段将封闭一周", f)
			require.Len(t, notes, 1, reason)
			require.Equal(t, poster, notes[0].UserID, reason)
			require.Equal(t, title, notes[0].Title)
			require.Contains(t, notes[0].Body, "「某路段将封闭一周」")
		}
	}
	notes := bountyNotes(b, "precheck_failed", "某路段将封闭一周", BountyFacts{PosterID: poster, TakerID: taker})
	require.Len(t, notes, 1)
	require.Equal(t, taker, notes[0].UserID)
	require.Equal(t, "核实结果未通过 AI 初审", notes[0].Title)
	require.Empty(t, bountyNotes(b, "precheck_failed", "x", BountyFacts{PosterID: poster}), "no taker named: nobody")
}

// TestFR_AC_5_EventTaker (CI-B-028 (3)): the event's taker_id wins over the taker read at consume time; without it,
// precheck_failed tells nobody and a reason with a fixed taker falls back to the current one.
func TestFR_AC_5_EventTaker(t *testing.T) {
	old, next := ids.NewULID(), ids.NewULID()
	require.Equal(t, old, eventTaker("precheck_failed", &old, next), "replayed after B8 + B2: the taker it was about")
	require.Equal(t, "", eventTaker("precheck_failed", nil, next), "no taker_id: never the consume-time taker")
	require.Equal(t, old, eventTaker("rejected", &old, next))
	require.Equal(t, next, eventTaker("rejected", nil, next), "an event written before taker_id existed")
	require.Equal(t, "", eventTaker("no_taker", nil, ""))
}

// TestFR_AC_5_ArbitrationAndReviewTemplates: 「你被指派为仲裁员」 for each arbitrator and 「你的案件请你陈述」 for both
// parties, linking to the case; 「你被抽选为评审员」 for each reviewer, linking to the panel.
func TestFR_AC_5_ArbitrationAndReviewTemplates(t *testing.T) {
	arb, b := ids.NewULID(), ids.NewULID()
	members := []string{ids.NewULID(), ids.NewULID(), ids.NewULID()}
	f := BountyFacts{PosterID: ids.NewULID(), TakerID: ids.NewULID()}
	notes := arbitrationNotes(arb, b, "停水的具体范围和时间是什么？", members, f)
	require.Len(t, notes, 5)
	for i, n := range notes {
		require.Equal(t, &link{linkArbitration, arb}, n.Link)
		if i < 3 {
			require.Equal(t, members[i], n.UserID)
			require.Equal(t, TypeArbitrationAssigned, n.Type)
			require.Equal(t, "你被指派为仲裁员", n.Title)
		} else {
			require.Equal(t, []string{f.PosterID, f.TakerID}[i-3], n.UserID)
			require.Equal(t, TypeArbitrationStatement, n.Type)
			require.Equal(t, "你的案件请你陈述", n.Title)
			require.Contains(t, n.Body, "「停水的具体范围和时间是什么？」")
		}
	}
	require.Len(t, arbitrationNotes(arb, b, "x", members, BountyFacts{}), 3, "parties unknown: the arbitrators are still told")

	// review-dissent arbitration (CI-B-028 (2)): the arbitrators, then the dissenter; the long title is cut
	claimID, dissenter := ids.NewULID(), ids.NewULID()
	rv := reviewArbitrationNotes(arb, claimID, longTitle, members, dissenter)
	require.Len(t, rv, 4)
	for i, n := range rv {
		require.Equal(t, &link{linkArbitration, arb}, n.Link)
		require.Equal(t, map[string]string{"arbitration_id": arb, "claim_id": claimID}, n.Facts)
		require.LessOrEqual(t, utf8.RuneCountInString(n.Body), maxBodyRunes)
		if i < 3 {
			require.Equal(t, members[i], n.UserID)
			require.Equal(t, TypeArbitrationAssigned, n.Type)
		} else {
			require.Equal(t, dissenter, n.UserID)
			require.Equal(t, TypeArbitrationStatement, n.Type)
			require.Equal(t, "你的案件请你陈述", n.Title)
		}
	}
	require.Len(t, reviewArbitrationNotes(arb, claimID, "x", members, ""), 3, "dissenter unknown: the arbitrators are still told")

	panel, c := ids.NewULID(), ids.NewULID()
	rn := reviewNotes(panel, c, longTitle, members)
	require.Len(t, rn, 3)
	for i, n := range rn {
		require.Equal(t, members[i], n.UserID)
		require.Equal(t, TypeReviewAssigned, n.Type)
		require.Equal(t, &link{linkPanel, panel}, n.Link)
		require.LessOrEqual(t, utf8.RuneCountInString(n.Body), maxBodyRunes)
	}
}

// TestFR_AC_5_ClaimTemplates: the creator hears of a provisional and a final verdict and of a round without one; other
// changes and a claim without a creator make no note.
func TestFR_AC_5_ClaimTemplates(t *testing.T) {
	c := ids.NewULID()
	h := ClaimHead{Title: "某路段将封闭一周", CreatorID: ids.NewULID()}
	refuted, supported := "refuted", "supported"
	n, ok := claimNote(c, "provisional", "final", &refuted, h)
	require.True(t, ok)
	require.Equal(t, "你发起的说法有了定论", n.Title)
	require.Equal(t, "「某路段将封闭一周」观察期结束，定论为「不实」。", n.Body)
	require.Equal(t, h.CreatorID, n.UserID)
	require.Equal(t, &link{linkClaim, c}, n.Link)
	require.Equal(t, "refuted", n.Facts["verdict"])
	n, ok = claimNote(c, "in_review", "provisional", &supported, h)
	require.True(t, ok)
	require.Contains(t, n.Body, "「属实」")
	_, ok = claimNote(c, "in_review", "no_verdict", nil, h)
	require.True(t, ok)
	for _, tc := range [][2]string{{"no_verdict", "in_review"}, {"provisional", "in_review"}, {"final", "no_verdict"}} {
		_, ok = claimNote(c, tc[0], tc[1], nil, h)
		require.False(t, ok, tc)
	}
	_, ok = claimNote(c, "provisional", "final", &refuted, ClaimHead{Title: "x"})
	require.False(t, ok, "no creator")
}

// TestFR_AC_5_RequestedTemplates: moderation.result and certification.result are written from the request's facts;
// an unknown type, role, outcome or target has no template.
func TestFR_AC_5_RequestedTemplates(t *testing.T) {
	u, c, cert := ids.NewULID(), ids.NewULID(), ids.NewULID()
	n, ok := requestedNote(u, TypeModerationResult, Requested{Role: "reporter", Outcome: "removed", TargetType: "comment", ClaimID: c})
	require.True(t, ok)
	require.Equal(t, "举报已处理", n.Title)
	require.Equal(t, "你举报的评论经审核违反社区规则，已被删除。感谢你的反馈。", n.Body)
	require.Equal(t, &link{linkClaim, c}, n.Link)
	n, ok = requestedNote(u, TypeModerationResult, Requested{Role: "author", Outcome: "removed", TargetType: "evidence"})
	require.True(t, ok)
	require.Nil(t, n.Link)
	n, ok = requestedNote(u, TypeCertificationResult, Requested{CertificationID: cert, CertType: "media", Outcome: "needs_more"})
	require.True(t, ok)
	require.Equal(t, "认证需要补充材料", n.Title)
	require.Equal(t, &link{linkCertification, cert}, n.Link)
	for _, r := range []struct {
		typ string
		r   Requested
	}{
		{"system.hello", Requested{}},
		{TypeModerationResult, Requested{Role: "author", Outcome: "kept", TargetType: "comment"}},
		{TypeModerationResult, Requested{Role: "reporter", Outcome: "removed", TargetType: "user"}},
		{TypeCertificationResult, Requested{CertificationID: cert, CertType: "media", Outcome: "maybe"}},
		{TypeCertificationResult, Requested{CertType: "media", Outcome: "approved"}},
		{TypeCertificationResult, Requested{CertificationID: "nope", CertType: "media", Outcome: "approved"}},
		{TypeModerationResult, Requested{Role: "author", Outcome: "removed", TargetType: "comment", ClaimID: "nope"}},
		{TypeBountyStatus, Requested{}}, // written from bounty.events, not requested
	} {
		_, ok := requestedNote(u, r.typ, r.r)
		require.False(t, ok, r)
	}
}

// TestFR_AC_5_ToAPI: title, body and link leave the stored payload for the top-level fields; the rest is payload. A
// stored link with a bad id is dropped, a payload that is not an object is served as {}.
func TestFR_AC_5_ToAPI(t *testing.T) {
	id, b := ids.NewULID(), ids.NewULID()
	raw, err := json.Marshal(map[string]any{"title": "T", "body": "B", "link": link{linkBounty, b}, "bounty_id": b, "reason": "taken"})
	require.NoError(t, err)
	now := time.Now()
	n := toAPI(id, TypeBountyStatus, raw, nil, now)
	require.Equal(t, "T", *n.Title)
	require.Equal(t, "B", *n.Body)
	require.Equal(t, b, n.Link.Id)
	require.Equal(t, "bounty", n.Link.Kind)
	require.Equal(t, map[string]interface{}{"bounty_id": b, "reason": "taken"}, n.Payload)
	n = toAPI(id, TypeBountyStatus, []byte(`{"link":{"kind":"bounty","id":"x"}}`), nil, now)
	require.Nil(t, n.Link)
	require.Nil(t, n.Title)
	n = toAPI(id, TypeBountyStatus, []byte(`[1]`), nil, now)
	require.Equal(t, map[string]interface{}{}, n.Payload)
}

// TestFR_AC_5_ParseMarkRead: ids (1–100 ULIDs) or all=true; neither, a bad id, 101 ids, a wrong type or bad JSON is
// 400 naming the field.
func TestFR_AC_5_ParseMarkRead(t *testing.T) {
	a := ids.NewULID()
	got, all, err := parseMarkRead([]byte(`{"ids":["` + a + `"]}`))
	require.NoError(t, err)
	require.False(t, all)
	require.Equal(t, []string{a}, got)
	_, all, err = parseMarkRead([]byte(`{"all":true,"ids":["x"]}`))
	require.NoError(t, err)
	require.True(t, all, "all wins")
	many := make([]string, 101)
	for i := range many {
		many[i] = ids.NewULID()
	}
	tooMany, _ := json.Marshal(map[string]any{"ids": many})
	for body, field := range map[string]string{
		`{}`: "ids", `{"all":false}`: "ids", `{"ids":[]}`: "ids", `{"ids":["nope"]}`: "ids[0]", string(tooMany): "ids",
		`{"ids":"x"}`: "ids", `{"all":"yes"}`: "all", `x`: "body", ``: "body", `null`: "ids",
	} {
		_, _, err := parseMarkRead([]byte(body))
		require.Error(t, err, body)
		b, _ := json.Marshal(err) // *yterr.Error: Details holds the field errors
		require.Contains(t, string(b), `"field":"`+field+`"`, body)
	}
}
