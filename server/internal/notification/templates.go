package notification

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// The table of templates (CI-C-016 (4)): every notification's title and body are written here, from the facts of the
// event, when the row is made. Bodies are Chinese plain text of at most 200 characters; a quoted claim title is cut
// to 40. Which event makes which type, and for whom, is listed in README.md.

// link is Notification.link: where the row leads.
type link struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// note is one notification to write: its recipient, type, text and the facts kept in payload.
type note struct {
	UserID string
	Type   string
	Title  string
	Body   string
	Link   *link
	Facts  map[string]string // stored in payload next to title, body and link; served as Notification.payload
}

// quote cuts a title to maxTitleInBodyRunes (an ellipsis marks the cut).
func quote(title string) string {
	title = strings.TrimSpace(title)
	if utf8.RuneCountInString(title) <= maxTitleInBodyRunes {
		return title
	}
	r := []rune(title)
	return string(r[:maxTitleInBodyRunes-1]) + "…"
}

// clip keeps a body within maxBodyRunes.
func clip(body string) string {
	if utf8.RuneCountInString(body) <= maxBodyRunes {
		return body
	}
	r := []rune(body)
	return string(r[:maxBodyRunes-1]) + "…"
}

const (
	toPoster = "poster"
	toTaker  = "taker"
)

// bountyText is the template of one bounty.status_changed reason for one party.
type bountyText struct{ to, title, body string }

// bountyTexts maps bounty.status_changed reasons to the parties told and the text (docs/state-machines.md §1). A
// reason not listed makes no notification: the actor is the only party (published, submitted, cancelled), the
// arbitration events say it (arbitration_requested), or an administrator ended it (forced, not in CI-B-028 (3)). The
// taker told is the event's taker_id (eventTaker in consumer.go).
var bountyTexts = map[string][]bountyText{
	"taken": {{toPoster, "你的悬赏已被接单", "悬赏「%s」已有人接单，核实结果提交后会通知你。"}},
	// CI-B-028 (3): the poster of a bounty that ends or reopens without a taker, and the taker of a failed precheck.
	"no_taker":  {{toPoster, "悬赏无人接单", "悬赏「%s」到截止时间仍无人接单，赏金已退回你的账户，发布费不退。"}},
	"reopened":  {{toPoster, "悬赏已重新开放", "悬赏「%s」的核实结果三次未通过 AI 初审，悬赏已重新开放接单，截止时间不变，原接单人不能再接。"}},
	"ai_failed": {{toPoster, "AI 核实未完成", "悬赏「%s」的 AI 核实未能完成，赏金已退回你的账户，发布费不退。"}},
	"precheck_failed": {{toTaker, "核实结果未通过 AI 初审",
		"你为悬赏「%s」提交的核实结果未通过 AI 初审，请到悬赏页查看原因，修改后在截止时间前重新提交。"}},
	"precheck_passed":  {{toPoster, "你的悬赏进入待验收", "悬赏「%s」的核实结果已提交，请在 48 小时内验收，逾期将自动通过。"}},
	"precheck_skipped": {{toPoster, "你的悬赏进入待验收", "悬赏「%s」的核实结果已提交（AI 初审未完成），请在 48 小时内验收，逾期将自动通过。"}},
	"accepted":         {{toTaker, "核实结果已通过验收", "悬赏「%s」已完成，赏金已结算给你。"}},
	"auto_accepted":    {{toTaker, "核实结果已通过验收", "悬赏「%s」验收期已过，自动通过，赏金已结算给你。"}},
	"rejected": {{toTaker, "你的核实结果被驳回",
		"悬赏「%s」的发起人驳回了你的提交。你可以在 48 小时内接受结果或申请仲裁。"}},
	"result_accepted":      {{toPoster, "悬赏已结束", "悬赏「%s」的接单人接受了驳回，赏金已退回你的账户。"}},
	"auto_result_accepted": {{toPoster, "悬赏已结束", "悬赏「%s」的接单人未在 48 小时内回应驳回，赏金已退回你的账户。"}},
	"deadline_missed": {
		{toPoster, "悬赏到期未提交", "悬赏「%s」的接单人未在截止时间前提交，赏金已退回你的账户。"},
		{toTaker, "悬赏已到期", "你接的悬赏「%s」已过截止时间，未提交核实结果。"},
	},
	"arbitrated": {
		{toPoster, "仲裁已结案", "悬赏「%s」的仲裁已结案，请到悬赏页查看结果。"},
		{toTaker, "仲裁已结案", "悬赏「%s」的仲裁已结案，请到悬赏页查看结果。"},
	},
	"mediated": {
		{toPoster, "调解已达成", "悬赏「%s」的仲裁以调解结案，赏金按双方接受的比例结算。"},
		{toTaker, "调解已达成", "悬赏「%s」的仲裁以调解结案，赏金按双方接受的比例结算。"},
	},
}

// takerFromEventOnly: reasons whose taker is told only when the event names it (CI-B-028 (3)). After precheck_failed
// (B7) the bounty may pass B8 and a new B2 before a late or replayed message is read; the taker read then is the next
// one.
var takerFromEventOnly = map[string]bool{"precheck_failed": true}

// bountyNotes: bounty.status_changed with reason → the notes of its parties.
func bountyNotes(bountyID, reason, claimTitle string, f BountyFacts) []note {
	var out []note
	for _, t := range bountyTexts[reason] {
		to := f.PosterID
		if t.to == toTaker {
			to = f.TakerID
		}
		if to == "" {
			continue
		}
		out = append(out, note{UserID: to, Type: TypeBountyStatus, Title: t.title, Body: clip(fmt.Sprintf(t.body, quote(claimTitle))),
			Link: &link{linkBounty, bountyID}, Facts: map[string]string{"bounty_id": bountyID, "reason": reason}})
	}
	return out
}

// arbitrationNotes: arbitration.status_changed to awaiting_statements (A2 drew the arbitrators) → 「你被指派为仲裁员」 for
// each arbitrator and 「你的案件请你陈述」 for the poster and the taker, all linking to the case.
func arbitrationNotes(arbitrationID, bountyID, claimTitle string, arbitrators []string, f BountyFacts) []note {
	facts := map[string]string{"arbitration_id": arbitrationID, "bounty_id": bountyID}
	q := quote(claimTitle)
	var out []note
	for _, a := range arbitrators {
		out = append(out, note{UserID: a, Type: TypeArbitrationAssigned, Title: "你被指派为仲裁员",
			Body: clip(fmt.Sprintf("悬赏「%s」的仲裁需要你参与裁决，请先阅读双方陈述，再在裁决期内投票。", q)),
			Link: &link{linkArbitration, arbitrationID}, Facts: facts})
	}
	for _, p := range []string{f.PosterID, f.TakerID} {
		if p == "" {
			continue
		}
		out = append(out, note{UserID: p, Type: TypeArbitrationStatement, Title: "你的案件请你陈述",
			Body: clip(fmt.Sprintf("悬赏「%s」已进入仲裁，仲裁员已选定，请在陈述期内提交你的陈述。", q)),
			Link: &link{linkArbitration, arbitrationID}, Facts: facts})
	}
	return out
}

// reviewArbitrationNotes: review.arbitration_status_changed to awaiting_statements (R3 drew the arbitrators) →
// 「你被指派为仲裁员」 for each arbitrator and 「你的案件请你陈述」 for the dissenter (the only party who states, R3a), all
// linking to the case. dissenter "" (not found) leaves the arbitrators' notes only.
func reviewArbitrationNotes(arbitrationID, claimID, claimTitle string, arbitrators []string, dissenter string) []note {
	facts := map[string]string{"arbitration_id": arbitrationID, "claim_id": claimID}
	q := quote(claimTitle)
	out := make([]note, 0, len(arbitrators)+1)
	for _, a := range arbitrators {
		out = append(out, note{UserID: a, Type: TypeArbitrationAssigned, Title: "你被指派为仲裁员",
			Body: clip(fmt.Sprintf("说法「%s」的评审异议仲裁需要你参与裁决，异议评审员提交陈述后，请在裁决期内阅读并投票。", q)),
			Link: &link{linkArbitration, arbitrationID}, Facts: facts})
	}
	if dissenter != "" {
		out = append(out, note{UserID: dissenter, Type: TypeArbitrationStatement, Title: "你的案件请你陈述",
			Body: clip(fmt.Sprintf("你对说法「%s」评审结论提出的异议已进入仲裁，仲裁员已选定，请在陈述期内提交你的陈述。", q)),
			Link: &link{linkArbitration, arbitrationID}, Facts: facts})
	}
	return out
}

// reviewNotes: review.panel_opened (C1, C5, C6) → 「你被抽选为评审员」 for each reviewer, linking to the panel.
func reviewNotes(panelID, claimID, claimTitle string, reviewers []string) []note {
	out := make([]note, 0, len(reviewers))
	for _, r := range reviewers {
		out = append(out, note{UserID: r, Type: TypeReviewAssigned, Title: "你被抽选为评审员",
			Body: clip(fmt.Sprintf("说法「%s」需要你评审，请在投票期内给出你的判断。", quote(claimTitle))),
			Link: &link{linkPanel, panelID}, Facts: map[string]string{"panel_id": panelID, "claim_id": claimID}})
	}
	return out
}

var verdictLabel = map[string]string{"supported": "属实", "refuted": "不实"}

// claimNote: claim.status_changed → the claim's creator, for a verdict reached (provisional, final) or a round that
// ended without one (no_verdict after in_review). Other changes (in_review, C9's provisional → provisional is told
// with its verdict) make no note when there is nothing new to say.
func claimNote(claimID, from, to string, verdict *string, h ClaimHead) (note, bool) {
	q := quote(h.Title)
	n := note{UserID: h.CreatorID, Type: TypeClaimStatus, Link: &link{linkClaim, claimID},
		Facts: map[string]string{"claim_id": claimID, "to_status": to}}
	v := ""
	if verdict != nil {
		v = verdictLabel[*verdict]
	}
	switch {
	case to == "provisional" && v != "":
		n.Title, n.Body = "你发起的说法有了初步结论", fmt.Sprintf("「%s」的评审结论为「%s」，进入观察期；期间有新证据会重新评审。", q, v)
	case to == "final" && v != "":
		n.Title, n.Body = "你发起的说法有了定论", fmt.Sprintf("「%s」观察期结束，定论为「%s」。", q, v)
	case to == "no_verdict" && from == "in_review":
		n.Title, n.Body = "评审未形成结论", fmt.Sprintf("「%s」本轮评审没有形成结论，有新证据后会再次评审。", q)
	default:
		return note{}, false
	}
	if verdict != nil {
		n.Facts["verdict"] = *verdict
	}
	n.Body = clip(n.Body)
	return n, h.CreatorID != ""
}

// Requested is the payload of notification.requested (events/schemas: user_id, type, payload) for the types written
// through the writer: review.assigned for a replacement reviewer (module review, CI-B-028 (4)), and the two whose
// producers will be the moderation and certification code (FR-MD, FR-AC-2); the text is written here from these
// facts, never by the producer.
type Requested struct {
	// review.assigned (ReviewAssignedFacts)
	PanelID string `json:"panel_id"`
	// moderation.result
	Role       string `json:"role"`        // "reporter" (the one who reported) or "author" (the one reported)
	Outcome    string `json:"outcome"`     // moderation: "removed" | "kept"; certification: "approved" | "rejected" | "needs_more"
	TargetType string `json:"target_type"` // "claim" | "evidence" | "comment"
	ClaimID    string `json:"claim_id"`    // moderation: the claim the target belongs to (the link), optional; review.assigned: the panel's claim
	// certification.result
	CertificationID string `json:"certification_id"`
	CertType        string `json:"cert_type"` // "real_name" | "domain" | "media"
}

var targetLabel = map[string]string{"claim": "说法", "evidence": "证据", "comment": "评论"}
var certLabel = map[string]string{"real_name": "实名认证", "domain": "领域认证", "media": "媒体认证"}

// requestedNote renders a notification.requested message; false when its type or facts have no template (the
// message can never be written: the handler dead-letters it).
func requestedNote(userID, typ string, r Requested) (note, bool) {
	n := note{UserID: userID, Type: typ, Facts: map[string]string{"outcome": r.Outcome}}
	switch typ {
	case TypeModerationResult:
		t, ok := targetLabel[r.TargetType]
		if !ok {
			return note{}, false
		}
		n.Facts["target_type"] = r.TargetType
		switch r.Role + "/" + r.Outcome {
		case "reporter/removed":
			n.Title, n.Body = "举报已处理", fmt.Sprintf("你举报的%s经审核违反社区规则，已被删除。感谢你的反馈。", t)
		case "reporter/kept":
			n.Title, n.Body = "举报已处理", fmt.Sprintf("你举报的%s经审核未发现违规，予以保留。感谢你的反馈。", t)
		case "author/removed":
			n.Title, n.Body = "你的内容已被删除", fmt.Sprintf("你发布的%s经审核违反社区规则，已被删除。", t)
		default:
			return note{}, false
		}
		if r.ClaimID != "" {
			if !ids.ValidULID(r.ClaimID) {
				return note{}, false
			}
			n.Link = &link{linkClaim, r.ClaimID}
			n.Facts["claim_id"] = r.ClaimID
		}
	case TypeCertificationResult:
		c, ok := certLabel[r.CertType]
		if !ok || !ids.ValidULID(r.CertificationID) {
			return note{}, false
		}
		switch r.Outcome {
		case "approved":
			n.Title, n.Body = "认证已通过", c+"已通过审核。"
		case "rejected":
			n.Title, n.Body = "认证未通过", c+"未通过审核，你可以按要求重新申请。"
		case "needs_more":
			n.Title, n.Body = "认证需要补充材料", c+"：审核员要求补充材料，请到认证申请页查看。"
		default:
			return note{}, false
		}
		n.Link = &link{linkCertification, r.CertificationID}
		n.Facts["certification_id"], n.Facts["cert_type"] = r.CertificationID, r.CertType
	default:
		return note{}, false
	}
	return n, true
}
