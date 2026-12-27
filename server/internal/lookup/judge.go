package lookup

// judge.go is judgeSameClaim (FR-PL-6, E15; POST /claims/lookup/judge): the user asks the AI whether the page is the
// same claim as one of the first 3 candidates the side panel shows. The answer is advice only: nothing is bound or
// stored here, the user still confirms with bindClaimSource (FR-PL-5). ai-service does the model call
// (api/ai-service.openapi.yaml /v1/judge-same-claim) and owns the result cache (CI-D-004 (2)): the server does not cache.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

const (
	// JudgeCandidates is how many candidates the AI judges (PRD FR-PL-6: 前 3 条; ai-service accepts at most 3).
	JudgeCandidates = 3
	// MaxJudgeIDs is JudgeRequest.candidate_ids maxItems.
	MaxJudgeIDs = 5
	// JudgeTimeout bounds the call to ai-service (CI-D-004 (1): 3 s; ai-service's own limit is 2.5 s).
	JudgeTimeout = 3 * time.Second
	// maxJudgeReason is the longest reason passed on (JudgeResponse.reason maxLength).
	maxJudgeReason = 200
	// maxCandidateTitle is the ai-service candidate title maxLength (claim titles are at most 120 already).
	maxCandidateTitle = 120
	// maxJudgeAnswer bounds the ai-service answer read into memory.
	maxJudgeAnswer = 64 << 10
)

// JudgeCandidate is one candidate sent to the AI.
type JudgeCandidate struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// JudgeInput is what the AI is asked: the page title and snippet (untrusted text, never logged) and the candidates.
// URLHash is the client's JudgeRequest.url_hash, already checked (64 lower-case hex), passed to ai-service as is so it
// can cache the answer (CI-B-022 (1)); nil when the client sent none, and ai-service then does not cache.
type JudgeInput struct {
	URLHash    *string
	Title      string
	Snippet    string
	Candidates []JudgeCandidate
}

// JudgeAnswer is the 200 body of ai-service /v1/judge-same-claim, as received (not yet checked).
type JudgeAnswer struct {
	Result      string  `json:"result"`
	SameClaimID *string `json:"same_claim_id"`
	Reason      *string `json:"reason"`
	Verdict     *string `json:"verdict"`
	Model       string  `json:"model"`
	TokensIn    int     `json:"tokens_in"`
	TokensOut   int     `json:"tokens_out"`
}

// ErrJudgeTimeout is returned by a Judge whose call passed JudgeTimeout; the user sees result=timeout.
var ErrJudgeTimeout = errors.New("judge: ai-service timeout")

// Judge asks ai-service. Any error other than ErrJudgeTimeout becomes result=unavailable (E15).
type Judge interface {
	Judge(ctx context.Context, in JudgeInput) (JudgeAnswer, error)
}

// AIJudge is the production Judge: an HTTP call to ai-service with X-Internal-Token. An empty URL or Token means
// ai-service is not configured: every call answers unavailable without a request.
type AIJudge struct {
	URL     string        // YT_AI_SERVICE_URL, e.g. http://ai-service:8000
	Token   string        // AI_SERVICE_TOKEN (secret, never logged)
	Client  *http.Client  // nil = a client without its own timeout (the context bounds the call)
	Timeout time.Duration // 0 = JudgeTimeout
}

// judgeHTTP is the default client: its own connection pool (not http.DefaultTransport's 2 idle connections per host)
// and no redirects, so neither X-Internal-Token nor the page text is ever sent to another address (review finding 1);
// a redirect answer is a non-200 status and counts as unavailable.
var judgeHTTP = &http.Client{
	Transport:     &http.Transport{Proxy: nil, MaxIdleConns: 64, MaxIdleConnsPerHost: 32, IdleConnTimeout: 90 * time.Second},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

var errJudgeNotConfigured = errors.New("judge: ai-service not configured (YT_AI_SERVICE_URL or AI_SERVICE_TOKEN empty)")

// Judge implements Judge.
func (a AIJudge) Judge(ctx context.Context, in JudgeInput) (JudgeAnswer, error) {
	if a.URL == "" || a.Token == "" {
		return JudgeAnswer{}, errJudgeNotConfigured
	}
	timeout := a.Timeout
	if timeout <= 0 {
		timeout = JudgeTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	body, err := json.Marshal(struct {
		URLHash    *string          `json:"url_hash"` // null when the client sent none: ai-service does not cache
		Title      string           `json:"title"`
		Snippet    string           `json:"snippet,omitempty"`
		Candidates []JudgeCandidate `json:"candidates"`
	}{URLHash: in.URLHash, Title: in.Title, Snippet: in.Snippet, Candidates: in.Candidates})
	if err != nil {
		return JudgeAnswer{}, fmt.Errorf("judge: encode: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(a.URL, "/")+"/v1/judge-same-claim", bytes.NewReader(body))
	if err != nil {
		return JudgeAnswer{}, fmt.Errorf("judge: request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Token", a.Token)
	client := a.Client
	if client == nil {
		client = judgeHTTP
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return JudgeAnswer{}, ErrJudgeTimeout
		}
		return JudgeAnswer{}, fmt.Errorf("judge: call: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxJudgeAnswer+1))
	switch {
	case err != nil && ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		return JudgeAnswer{}, ErrJudgeTimeout
	case err != nil:
		return JudgeAnswer{}, fmt.Errorf("judge: read: %w", err)
	case resp.StatusCode != http.StatusOK:
		var e struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(raw, &e)
		return JudgeAnswer{}, fmt.Errorf("judge: ai-service status %d code %q", resp.StatusCode, safeCode(e.Code))
	case len(raw) > maxJudgeAnswer:
		return JudgeAnswer{}, errors.New("judge: answer too large")
	}
	var ans JudgeAnswer
	if err := json.Unmarshal(raw, &ans); err != nil {
		return JudgeAnswer{}, errors.New("judge: answer is not JSON") // never the body: it may echo page text
	}
	return ans, nil
}

// safeCode keeps an error code loggable: upper-case letters and underscores, at most 40 characters.
func safeCode(s string) string {
	if len(s) > 40 {
		return "?"
	}
	for _, r := range s {
		if (r < 'A' || r > 'Z') && r != '_' {
			return "?"
		}
	}
	return s
}

// judgeRequest is JudgeRequest with optional fields as pointers.
type judgeRequest struct {
	CandidateIDs *[]string `json:"candidate_ids"`
	Title        *string   `json:"title"`
	Snippet      *string   `json:"snippet"`
	URLHash      *string   `json:"url_hash"`
}

// JudgeParsed is a valid JudgeRequest: the distinct candidate ids in the order sent, the title, the snippet and the
// url_hash (nil when not sent).
type JudgeParsed struct {
	IDs     []string
	Title   string
	Snippet string
	URLHash *string
}

// validURLHash is JudgeRequest.url_hash's pattern ^[0-9a-f]{64}$ (the LookupResponse.url_hash form: SHA-256 in
// lower-case hex).
func validURLHash(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ParseJudge validates a judgeSameClaim body (JudgeRequest). A repeated id is kept once, at its first place. Messages
// never echo the title or the snippet.
func ParseJudge(body []byte) (JudgeParsed, error) {
	var req judgeRequest
	if len(body) > maxBody {
		return JudgeParsed{}, yterr.Validation("请求内容过长", yterr.FieldError{Field: "body", Rule: "max_bytes", Message: "请求内容过长"})
	}
	if err := json.Unmarshal(body, &req); err != nil || !bytes.HasPrefix(bytes.TrimLeft(body, " \t\r\n"), []byte("{")) {
		return JudgeParsed{}, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	var out JudgeParsed
	var fields []yterr.FieldError
	bad := func(field, rule, msg string) {
		fields = append(fields, yterr.FieldError{Field: field, Rule: rule, Message: msg})
	}
	switch {
	case req.CandidateIDs == nil || len(*req.CandidateIDs) == 0:
		bad("candidate_ids", "required", "请至少选择一条候选说法")
	case len(*req.CandidateIDs) > MaxJudgeIDs:
		bad("candidate_ids", "max_items", "候选说法最多 5 条")
	default:
		seen := map[string]bool{}
		for _, id := range *req.CandidateIDs {
			if !ids.ValidULID(id) {
				bad("candidate_ids", "pattern", "候选说法编号不正确")
				break
			}
			if !seen[id] {
				seen[id] = true
				out.IDs = append(out.IDs, id)
			}
		}
	}
	text := func(field string, p *string, limit int, msg string) string {
		switch {
		case p == nil:
		case !utf8.ValidString(*p):
			bad(field, "charset", "内容不是合法的 UTF-8 文本")
		case utf8.RuneCountInString(*p) > limit:
			bad(field, "max_length", msg)
		default:
			return *p
		}
		return ""
	}
	out.Title = text("title", req.Title, MaxTitle, "页面标题不能超过 200 个字")
	out.Snippet = text("snippet", req.Snippet, MaxSnippet, "正文片段不能超过 500 个字")
	if req.URLHash != nil { // optional; JSON null counts as not sent
		if validURLHash(*req.URLHash) {
			h := *req.URLHash
			out.URLHash = &h
		} else {
			bad("url_hash", "pattern", "页面标识格式不正确")
		}
	}
	if len(fields) > 0 {
		return JudgeParsed{}, yterr.Validation("请求参数不正确", fields...)
	}
	return out, nil
}

// errNoCandidate: none of the first 3 ids is a claim that exists and is not folded (folded since the lookup, or made up).
var errNoCandidate = yterr.Validation("候选说法不存在或已折叠，请重新查询",
	yterr.FieldError{Field: "candidate_ids", Rule: "exists", Message: "候选说法不存在或已折叠，请重新查询"})

// JudgeCandidatesOf returns the candidates the AI is asked about: the first JudgeCandidates of p.IDs, minus those that
// do not exist or are folded (no later id moves up: the panel tells the user the AI looks at its first 3 rows), in the
// order sent. None left → 400.
func (s *Service) JudgeCandidatesOf(ctx context.Context, p JudgeParsed) ([]JudgeCandidate, error) {
	first := p.IDs[:min(len(p.IDs), JudgeCandidates)]
	sums, err := s.Claims.Summaries(ctx, first, len(first))
	if err != nil {
		return nil, unavailable(err)
	}
	title := make(map[string]string, len(sums))
	for _, c := range sums {
		if c.Status == oapi.ClaimSummaryStatusNormal { // Summaries leaves folded claims out already; defence in depth
			title[c.Id] = c.Title
		}
	}
	out := make([]JudgeCandidate, 0, len(first))
	for _, id := range first {
		if t, ok := title[id]; ok {
			out = append(out, JudgeCandidate{ID: id, Title: truncateRunes(t, maxCandidateTitle)})
		}
	}
	if len(out) == 0 {
		return nil, errNoCandidate
	}
	return out, nil
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// JudgeResult turns what ai-service said (or the error of the call) into the public JudgeResponse. The server trusts
// only that `same_claim_id` is one of the candidates it sent (CI-D-011 (1)); any answer that breaks the 200 schema of
// ai-service or contradicts itself (same without a sent id, different or unsure with an id, ok without a verdict, a
// reason over 200 characters) counts as invalid output: result=unavailable, as ai-service does after its repair.
// The second value says why an answer was refused, for the log (never answer text).
func JudgeResult(ans JudgeAnswer, err error, sent []JudgeCandidate) (oapi.JudgeResponse, string) {
	unavail := oapi.JudgeResponse{Result: oapi.JudgeResponseResultUnavailable}
	switch {
	case errors.Is(err, ErrJudgeTimeout):
		return oapi.JudgeResponse{Result: oapi.JudgeResponseResultTimeout}, ""
	case err != nil:
		return unavail, "call_failed"
	}
	switch ans.Result {
	case "timeout":
		return oapi.JudgeResponse{Result: oapi.JudgeResponseResultTimeout}, ""
	case "unavailable":
		return unavail, ""
	case "ok":
	default:
		return unavail, "bad_result"
	}
	if ans.Verdict == nil {
		return unavail, "no_verdict"
	}
	if ans.Reason != nil && (!utf8.ValidString(*ans.Reason) || utf8.RuneCountInString(*ans.Reason) > maxJudgeReason) {
		return unavail, "bad_reason"
	}
	out := oapi.JudgeResponse{Result: oapi.JudgeResponseResultOk, Reason: ans.Reason}
	v := oapi.JudgeResponseVerdict(*ans.Verdict)
	switch v {
	case oapi.Same:
		if ans.SameClaimID == nil || !sentID(sent, *ans.SameClaimID) {
			return unavail, "same_not_sent"
		}
		id := *ans.SameClaimID
		out.SameClaimId = &id
	case oapi.Different, oapi.Unsure:
		if ans.SameClaimID != nil {
			return unavail, "id_without_same"
		}
	default:
		return unavail, "bad_verdict"
	}
	out.Verdict = &v
	return out, ""
}

func sentID(sent []JudgeCandidate, id string) bool {
	for _, c := range sent {
		if c.ID == id {
			return true
		}
	}
	return false
}
