package lookup

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// fakeJudge records what it was asked and answers ans / err.
type fakeJudge struct {
	mu    sync.Mutex
	calls int
	last  JudgeInput
	ans   JudgeAnswer
	err   error
}

func (f *fakeJudge) Judge(_ context.Context, in JudgeInput) (JudgeAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.last = in
	return f.ans, f.err
}

type judgeHarness struct {
	e        http.Handler
	logs     *bytes.Buffer
	accounts *authtest.Accounts
}

func newJudgeHarness(t *testing.T, f *fakeClaims, j Judge) *judgeHarness {
	t.Helper()
	logs := &bytes.Buffer{}
	log := logging.NewTo(logs, "api-server", "debug")
	e := httpx.NewEngine(log)
	acc := &authtest.Accounts{}
	d := Deps{Gates: authtest.Gates(acc), Log: log, Claims: f, Config: staticConfig{cfg: defaultCfg}, Timeout: 300 * time.Millisecond}
	if j != nil {
		d.Judge = j
	}
	httpx.Mount(e, []httpx.Module{Module(d)})
	return &judgeHarness{e: e, logs: logs, accounts: acc}
}

func (h *judgeHarness) post(body, authz string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/claims/lookup/judge", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	w := httptest.NewRecorder()
	h.e.ServeHTTP(w, req)
	return w
}

// judgeBody builds a JudgeRequest.
func judgeBody(t *testing.T, idList []string, title, snippet string) string {
	t.Helper()
	v := map[string]any{"candidate_ids": idList}
	if title != "" {
		v["title"] = title
	}
	if snippet != "" {
		v["snippet"] = snippet
	}
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

// decodeJudge checks the 200 body: result always present, same_claim_id and reason present (null when empty).
func decodeJudge(t *testing.T, w *httptest.ResponseRecorder) oapi.JudgeResponse {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var r oapi.JudgeResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &r))
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
	require.Contains(t, raw, "result")
	if r.Result != oapi.JudgeResponseResultOk {
		require.NotContains(t, raw, "verdict", "verdict only with result=ok")
		require.Nil(t, r.SameClaimId)
		require.Nil(t, r.Reason)
	}
	return r
}

// claimsOf makes n unfolded claims and returns the fake and their ids in order.
func claimsOf(n int) (*fakeClaims, []string) {
	f := &fakeClaims{claims: map[string]oapi.ClaimSummary{}}
	var out []string
	for i := range n {
		c := summaryOf("候选说法"+string(rune('A'+i)), false)
		f.claims[c.Id] = c
		out = append(out, c.Id)
	}
	return f, out
}

func ptr[T any](v T) *T { return &v }

func user() string { return "Bearer " + ids.NewULID() }

// TestFR_PL_6_SameNamesSentCandidate: verdict same with one of the sent ids is passed through with the id and the
// reason; nothing else happens (advice only: the handler has no write path at all).
func TestFR_PL_6_SameNamesSentCandidate(t *testing.T) {
	f, cs := claimsOf(3)
	j := &fakeJudge{ans: JudgeAnswer{Result: "ok", Verdict: ptr("same"), SameClaimID: ptr(cs[1]), Reason: ptr("都在讨论同一个断言"), Model: "fake"}}
	h := newJudgeHarness(t, f, j)
	r := decodeJudge(t, h.post(judgeBody(t, cs, "页面标题", "正文片段"), user()))
	require.Equal(t, oapi.JudgeResponseResultOk, r.Result)
	require.Equal(t, oapi.Same, *r.Verdict)
	require.Equal(t, cs[1], *r.SameClaimId)
	require.Equal(t, "都在讨论同一个断言", *r.Reason)
	require.Equal(t, 1, j.calls)
	require.Equal(t, "页面标题", j.last.Title)
	require.Equal(t, "正文片段", j.last.Snippet)
}

// TestFR_PL_6_DifferentAndUnsurePassThrough: the three-way verdict reaches the client (CI-D-011 (1)); with different
// and unsure same_claim_id is null; a null reason stays null.
func TestFR_PL_6_DifferentAndUnsurePassThrough(t *testing.T) {
	for _, v := range []oapi.JudgeResponseVerdict{oapi.Different, oapi.Unsure} {
		t.Run(string(v), func(t *testing.T) {
			f, cs := claimsOf(2)
			h := newJudgeHarness(t, f, &fakeJudge{ans: JudgeAnswer{Result: "ok", Verdict: ptr(string(v))}})
			w := h.post(judgeBody(t, cs, "标题", ""), user())
			r := decodeJudge(t, w)
			require.Equal(t, oapi.JudgeResponseResultOk, r.Result)
			require.Equal(t, v, *r.Verdict)
			require.Nil(t, r.SameClaimId)
			require.Nil(t, r.Reason)
			require.Contains(t, w.Body.String(), `"same_claim_id":null`)
		})
	}
}

// TestFR_PL_6_OnlyFirstThreeSent: of five ids only the first three are judged, in the order sent; a repeated id
// counts once; a folded or unknown one among the first three is dropped and no later id moves up (the panel says the
// AI looks at its first 3 rows).
func TestFR_PL_6_OnlyFirstThreeSent(t *testing.T) {
	f, cs := claimsOf(5)
	j := &fakeJudge{ans: JudgeAnswer{Result: "ok", Verdict: ptr("different")}}
	h := newJudgeHarness(t, f, j)
	decodeJudge(t, h.post(judgeBody(t, []string{cs[2], cs[0], cs[4], cs[1], cs[3]}, "标题", ""), user()))
	require.Equal(t, []JudgeCandidate{
		{ID: cs[2], Title: f.claims[cs[2]].Title}, {ID: cs[0], Title: f.claims[cs[0]].Title}, {ID: cs[4], Title: f.claims[cs[4]].Title},
	}, j.last.Candidates)

	decodeJudge(t, h.post(judgeBody(t, []string{cs[0], cs[0], cs[1], cs[2]}, "标题", ""), user()))
	require.Len(t, j.last.Candidates, 3, "a repeated id is kept once")
	require.Equal(t, []string{cs[0], cs[1], cs[2]}, []string{j.last.Candidates[0].ID, j.last.Candidates[1].ID, j.last.Candidates[2].ID})

	folded := summaryOf("已折叠", true)
	f.claims[folded.Id] = folded
	decodeJudge(t, h.post(judgeBody(t, []string{cs[0], folded.Id, ids.NewULID(), cs[3]}, "标题", ""), user()))
	require.Equal(t, []JudgeCandidate{{ID: cs[0], Title: f.claims[cs[0]].Title}}, j.last.Candidates)
}

// TestFR_PL_6_SameMustNameSentCandidate: the server trusts only that same_claim_id is one of the candidates it sent
// (CI-D-011 (1)): an id of the 4th candidate (not sent), an unknown id, or same without an id is invalid output →
// unavailable, never a pointer to a row the AI was not asked about.
func TestFR_PL_6_SameMustNameSentCandidate(t *testing.T) {
	f, cs := claimsOf(4)
	for name, id := range map[string]*string{"fourth": ptr(cs[3]), "unknown": ptr(ids.NewULID()), "none": nil} {
		t.Run(name, func(t *testing.T) {
			h := newJudgeHarness(t, f, &fakeJudge{ans: JudgeAnswer{Result: "ok", Verdict: ptr("same"), SameClaimID: id, Reason: ptr("理由")}})
			r := decodeJudge(t, h.post(judgeBody(t, cs, "标题", ""), user()))
			require.Equal(t, oapi.JudgeResponseResultUnavailable, r.Result)
			require.Contains(t, h.logs.String(), `"refused":"same_not_sent"`)
		})
	}
}

// TestFR_PL_6_InvalidAnswersAreUnavailable: every ai-service 200 body that breaks its schema or contradicts itself.
func TestFR_PL_6_InvalidAnswersAreUnavailable(t *testing.T) {
	f, cs := claimsOf(2)
	for name, ans := range map[string]JudgeAnswer{
		"ok without verdict":     {Result: "ok"},
		"different with an id":   {Result: "ok", Verdict: ptr("different"), SameClaimID: ptr(cs[0])},
		"unsure with an id":      {Result: "ok", Verdict: ptr("unsure"), SameClaimID: ptr(cs[0])},
		"unknown verdict":        {Result: "ok", Verdict: ptr("true")},
		"unknown result":         {Result: "done", Verdict: ptr("different")},
		"reason over 200":        {Result: "ok", Verdict: ptr("different"), Reason: ptr(strings.Repeat("理", maxJudgeReason+1))},
		"reason not utf-8":       {Result: "ok", Verdict: ptr("different"), Reason: ptr("\xff")},
		"empty body":             {},
		"unavailable with extra": {Result: "unavailable", Verdict: ptr("same"), SameClaimID: ptr(cs[0])},
	} {
		t.Run(name, func(t *testing.T) {
			h := newJudgeHarness(t, f, &fakeJudge{ans: ans})
			r := decodeJudge(t, h.post(judgeBody(t, cs, "标题", ""), user()))
			require.Equal(t, oapi.JudgeResponseResultUnavailable, r.Result)
		})
	}
	// a reason of exactly 200 characters is fine
	h := newJudgeHarness(t, f, &fakeJudge{ans: JudgeAnswer{Result: "ok", Verdict: ptr("unsure"), Reason: ptr(strings.Repeat("理", maxJudgeReason))}})
	require.Equal(t, oapi.JudgeResponseResultOk, decodeJudge(t, h.post(judgeBody(t, cs, "标题", ""), user())).Result)
}

// fakeAIService is an httptest ai-service: it records the last request and answers with status and body after delay.
type fakeAIService struct {
	srv    *httptest.Server
	status int
	body   string
	delay  time.Duration
	calls  atomic.Int32
	mu     sync.Mutex
	header http.Header
	path   string
	req    map[string]json.RawMessage
}

func newFakeAIService(t *testing.T, status int, body string) *fakeAIService {
	t.Helper()
	f := &fakeAIService{status: status, body: body}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		var m map[string]json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&m)
		f.mu.Lock()
		f.header, f.path, f.req = r.Header.Clone(), r.URL.Path, m
		f.mu.Unlock()
		if f.delay > 0 {
			select {
			case <-time.After(f.delay):
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(f.status)
		_, _ = w.Write([]byte(f.body))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

const testAIToken = "judge-test-internal-token-at-least-32-bytes" // gitleaks:allow

// TestFR_PL_6_AIJudgeRequest: the call follows api/ai-service.openapi.yaml /v1/judge-same-claim: POST to that path,
// X-Internal-Token, body {url_hash: null, title (required, "" when absent), snippet (only when given), candidates
// (id and title, at most 3)}; the 200 body is decoded as sent.
func TestFR_PL_6_AIJudgeRequest(t *testing.T) {
	f, cs := claimsOf(3)
	ai := newFakeAIService(t, http.StatusOK, `{"result":"ok","verdict":"same","same_claim_id":"`+cs[0]+`","reason":"同一断言","model":"m","tokens_in":12,"tokens_out":3}`)
	h := newJudgeHarness(t, f, AIJudge{URL: ai.srv.URL + "/", Token: testAIToken})
	r := decodeJudge(t, h.post(judgeBody(t, cs, "", "片段"), user()))
	require.Equal(t, oapi.Same, *r.Verdict)
	require.Equal(t, cs[0], *r.SameClaimId)

	require.Equal(t, "/v1/judge-same-claim", ai.path)
	require.Equal(t, testAIToken, ai.header.Get("X-Internal-Token"))
	require.Equal(t, "application/json", ai.header.Get("Content-Type"))
	keys := make([]string, 0, len(ai.req))
	for k := range ai.req {
		keys = append(keys, k)
	}
	require.ElementsMatch(t, []string{"url_hash", "title", "snippet", "candidates"}, keys)
	require.Equal(t, "null", string(ai.req["url_hash"]))
	require.Equal(t, `""`, string(ai.req["title"]), "title is required by ai-service")
	var sent []map[string]string
	require.NoError(t, json.Unmarshal(ai.req["candidates"], &sent))
	require.Len(t, sent, 3)
	require.Equal(t, map[string]string{"id": cs[0], "title": f.claims[cs[0]].Title}, sent[0])

	// no snippet → no snippet key
	decodeJudge(t, h.post(judgeBody(t, cs[:1], "标题", ""), user()))
	require.NotContains(t, ai.req, "snippet")
	require.Equal(t, `"标题"`, string(ai.req["title"]))
}

// TestFR_PL_6_URLHashPassedThrough: a valid JudgeRequest.url_hash goes to ai-service as is (CI-B-022), so ai-service
// can cache the answer; an explicit null is the same as absent (url_hash: null).
func TestFR_PL_6_URLHashPassedThrough(t *testing.T) {
	f, cs := claimsOf(1)
	ai := newFakeAIService(t, http.StatusOK, `{"result":"ok","verdict":"unsure","same_claim_id":null,"reason":null,"model":"m","tokens_in":1,"tokens_out":1}`)
	h := newJudgeHarness(t, f, AIJudge{URL: ai.srv.URL, Token: testAIToken})
	hash := strings.Repeat("0123456789abcdef", 4)
	decodeJudge(t, h.post(`{"candidate_ids":["`+cs[0]+`"],"url_hash":"`+hash+`"}`, user()))
	require.Equal(t, `"`+hash+`"`, string(ai.req["url_hash"]))

	decodeJudge(t, h.post(`{"candidate_ids":["`+cs[0]+`"],"url_hash":null}`, user()))
	require.Equal(t, "null", string(ai.req["url_hash"]))
}

// TestFR_PL_6_E15_Timeout: ai-service slower than the 3 s limit (shortened here) → 200 result=timeout, answered at
// the limit, not when ai-service finally answers.
func TestFR_PL_6_E15_Timeout(t *testing.T) {
	f, cs := claimsOf(1)
	ai := newFakeAIService(t, http.StatusOK, `{"result":"ok","verdict":"different"}`)
	ai.delay = 2 * time.Second
	h := newJudgeHarness(t, f, AIJudge{URL: ai.srv.URL, Token: testAIToken, Timeout: 100 * time.Millisecond})
	start := time.Now()
	r := decodeJudge(t, h.post(judgeBody(t, cs, "标题", ""), user()))
	require.Equal(t, oapi.JudgeResponseResultTimeout, r.Result)
	require.Less(t, time.Since(start), time.Second)
	require.Equal(t, 3*time.Second, JudgeTimeout, "CI-D-004 (1)")
}

// TestFR_PL_6_E15_AIServiceAnswers: ai-service's own outcomes. 200 timeout and 200 unavailable are passed on; 503
// BUDGET_EXHAUSTED (预算用完) and MODEL_UNAVAILABLE, 401 (wrong token), 500 and a body that is not JSON are all
// unavailable: the button shows 暂不可用 and manual confirmation is not touched (no 5xx reaches the panel).
func TestFR_PL_6_E15_AIServiceAnswers(t *testing.T) {
	f, cs := claimsOf(2)
	for name, tc := range map[string]struct {
		status int
		body   string
		want   oapi.JudgeResponseResult
	}{
		"200 timeout":            {200, `{"result":"timeout","same_claim_id":null,"reason":null}`, oapi.JudgeResponseResultTimeout},
		"200 unavailable":        {200, `{"result":"unavailable"}`, oapi.JudgeResponseResultUnavailable},
		"503 budget exhausted":   {503, `{"code":"BUDGET_EXHAUSTED"}`, oapi.JudgeResponseResultUnavailable},
		"503 model unavailable":  {503, `{"code":"MODEL_UNAVAILABLE"}`, oapi.JudgeResponseResultUnavailable},
		"401 wrong token":        {401, `{"detail":"x"}`, oapi.JudgeResponseResultUnavailable},
		"500":                    {500, `oops`, oapi.JudgeResponseResultUnavailable},
		"200 not json":           {200, `<html>`, oapi.JudgeResponseResultUnavailable},
		"200 answer over 64 KiB": {200, `{"result":"ok","reason":"` + strings.Repeat("x", maxJudgeAnswer) + `"}`, oapi.JudgeResponseResultUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			ai := newFakeAIService(t, tc.status, tc.body)
			h := newJudgeHarness(t, f, AIJudge{URL: ai.srv.URL, Token: testAIToken})
			r := decodeJudge(t, h.post(judgeBody(t, cs, "标题", ""), user()))
			require.Equal(t, tc.want, r.Result)
			require.EqualValues(t, 1, ai.calls.Load(), "never retried: the user is waiting")
		})
	}
	// the code of a 503 is logged (an enum value), never the body
	ai := newFakeAIService(t, 503, `{"code":"BUDGET_EXHAUSTED"}`)
	h := newJudgeHarness(t, f, AIJudge{URL: ai.srv.URL, Token: testAIToken})
	decodeJudge(t, h.post(judgeBody(t, cs, "标题", ""), user()))
	require.Contains(t, h.logs.String(), `BUDGET_EXHAUSTED`)
}

// TestFR_PL_6_E15_NotConfigured: no ai-service address or token (and no Judge at all) → unavailable without a call;
// an unreachable ai-service is unavailable too.
func TestFR_PL_6_E15_NotConfigured(t *testing.T) {
	f, cs := claimsOf(1)
	ai := newFakeAIService(t, 200, `{"result":"ok","verdict":"different"}`)
	for name, j := range map[string]Judge{
		"nil judge": nil, "no url": AIJudge{Token: testAIToken}, "no token": AIJudge{URL: ai.srv.URL},
	} {
		t.Run(name, func(t *testing.T) {
			h := newJudgeHarness(t, f, j)
			r := decodeJudge(t, h.post(judgeBody(t, cs, "标题", ""), user()))
			require.Equal(t, oapi.JudgeResponseResultUnavailable, r.Result)
		})
	}
	require.Zero(t, ai.calls.Load())

	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	h := newJudgeHarness(t, f, AIJudge{URL: dead.URL, Token: testAIToken})
	require.Equal(t, oapi.JudgeResponseResultUnavailable, decodeJudge(t, h.post(judgeBody(t, cs, "标题", ""), user())).Result)
}

// TestFR_PL_6_RedirectNotFollowed: an ai-service address that answers 307 to another host is unavailable, and the
// other host never sees the request (no X-Internal-Token, no page text leaves for it).
func TestFR_PL_6_RedirectNotFollowed(t *testing.T) {
	f, cs := claimsOf(1)
	other := newFakeAIService(t, http.StatusOK, `{"result":"ok","verdict":"different"}`)
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.srv.URL+"/v1/judge-same-claim", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redir.Close)
	h := newJudgeHarness(t, f, AIJudge{URL: redir.URL, Token: testAIToken})
	r := decodeJudge(t, h.post(judgeBody(t, cs, "标题", "片段"), user()))
	require.Equal(t, oapi.JudgeResponseResultUnavailable, r.Result)
	require.Zero(t, other.calls.Load())
}

// TestFR_PL_6_NoLiveCandidate: none of the first three ids is an unfolded claim → 400 on candidate_ids, no AI call.
func TestFR_PL_6_NoLiveCandidate(t *testing.T) {
	f, cs := claimsOf(1)
	folded := summaryOf("已折叠", true)
	f.claims[folded.Id] = folded
	j := &fakeJudge{}
	h := newJudgeHarness(t, f, j)
	for _, idList := range [][]string{{folded.Id}, {ids.NewULID()}, {folded.Id, ids.NewULID(), ids.NewULID(), cs[0]}} {
		w := h.post(judgeBody(t, idList, "标题", ""), user())
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), `"field":"candidate_ids"`)
	}
	require.Zero(t, j.calls)
}

// TestFR_PL_6_E13_DatabaseFails503: the candidate read fails or hangs → 503 SERVICE_UNAVAILABLE within the lookup
// timeout, no AI call.
func TestFR_PL_6_E13_DatabaseFails503(t *testing.T) {
	_, cs := claimsOf(1)
	for name, f := range map[string]*fakeClaims{"error": {err: context.Canceled}, "hang": {block: true}} {
		t.Run(name, func(t *testing.T) {
			j := &fakeJudge{}
			h := newJudgeHarness(t, f, j)
			w := h.post(judgeBody(t, cs, "标题", ""), user())
			require.Equal(t, http.StatusServiceUnavailable, w.Code)
			require.Contains(t, w.Body.String(), string(oapi.SERVICEUNAVAILABLE))
			require.Zero(t, j.calls)
		})
	}
}

// TestFR_PL_6_GuestBannedAndBadToken: bearerAuth only. A guest gets 401 LOGIN_REQUIRED (the panel opens the login
// prompt), a bad token 401 UNAUTHENTICATED, a banned user 403 ACCOUNT_BANNED; none of them reaches the AI.
func TestFR_PL_6_GuestBannedAndBadToken(t *testing.T) {
	f, cs := claimsOf(1)
	j := &fakeJudge{ans: JudgeAnswer{Result: "ok", Verdict: ptr("different")}}
	h := newJudgeHarness(t, f, j)
	b := judgeBody(t, cs, "标题", "")
	w := h.post(b, "")
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Contains(t, w.Body.String(), string(oapi.LOGINREQUIRED))
	w = h.post(b, "Bearer not-a-token")
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Contains(t, w.Body.String(), string(oapi.UNAUTHENTICATED))
	banned := ids.NewULID()
	h.accounts.Ban(banned)
	w = h.post(b, "Bearer "+banned)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Contains(t, w.Body.String(), string(oapi.ACCOUNTBANNED))
	require.Zero(t, j.calls)
	require.Equal(t, http.StatusOK, h.post(b, user()).Code)
}

// TestFR_PL_6_Validation: JudgeRequest is checked field by field; no AI call for a bad request.
func TestFR_PL_6_Validation(t *testing.T) {
	f, cs := claimsOf(1)
	j := &fakeJudge{}
	h := newJudgeHarness(t, f, j)
	six := []string{ids.NewULID(), ids.NewULID(), ids.NewULID(), ids.NewULID(), ids.NewULID(), ids.NewULID()}
	sixJSON, _ := json.Marshal(six)
	for name, tc := range map[string]struct{ body, field string }{
		"not json":            {`not json`, "body"},
		"array":               {`[]`, "body"},
		"empty body":          {``, "body"},
		"no candidate_ids":    {`{"title":"标题"}`, "candidate_ids"},
		"empty candidate_ids": {`{"candidate_ids":[]}`, "candidate_ids"},
		"six candidate_ids":   {`{"candidate_ids":` + string(sixJSON) + `}`, "candidate_ids"},
		"not a ulid":          {`{"candidate_ids":["abc"]}`, "candidate_ids"},
		"lower-case ulid":     {`{"candidate_ids":["` + strings.ToLower(cs[0]) + `"]}`, "candidate_ids"},
		"title over 200":      {`{"candidate_ids":["` + cs[0] + `"],"title":"` + strings.Repeat("标", MaxTitle+1) + `"}`, "title"},
		"snippet over 500":    {`{"candidate_ids":["` + cs[0] + `"],"snippet":"` + strings.Repeat("文", MaxSnippet+1) + `"}`, "snippet"},
		"ids not strings":     {`{"candidate_ids":[1]}`, "body"},
		"body over the limit": {`{"candidate_ids":["` + cs[0] + `"],"snippet":"` + strings.Repeat("x", maxBody) + `"}`, "body"},
		"url_hash upper-case": {`{"candidate_ids":["` + cs[0] + `"],"url_hash":"` + strings.Repeat("A", 64) + `"}`, "url_hash"},
		"url_hash too short":  {`{"candidate_ids":["` + cs[0] + `"],"url_hash":"` + strings.Repeat("a", 63) + `"}`, "url_hash"},
		"url_hash too long":   {`{"candidate_ids":["` + cs[0] + `"],"url_hash":"` + strings.Repeat("a", 65) + `"}`, "url_hash"},
		"url_hash not hex":    {`{"candidate_ids":["` + cs[0] + `"],"url_hash":"` + strings.Repeat("g", 64) + `"}`, "url_hash"},
		"url_hash empty":      {`{"candidate_ids":["` + cs[0] + `"],"url_hash":""}`, "url_hash"},
		"url_hash a number":   {`{"candidate_ids":["` + cs[0] + `"],"url_hash":1}`, "body"},
	} {
		t.Run(name, func(t *testing.T) {
			w := h.post(tc.body, user())
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.Contains(t, w.Body.String(), `"field":"`+tc.field+`"`)
			require.NotContains(t, w.Body.String(), strings.Repeat("文", 20), "never echo the snippet")
		})
	}
	require.Zero(t, j.calls)
	// the limits themselves are accepted
	w := h.post(`{"candidate_ids":["`+cs[0]+`"],"title":"`+strings.Repeat("标", MaxTitle)+`","snippet":"`+strings.Repeat("文", MaxSnippet)+`"}`, user())
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// TestFR_PL_6_PageTextNeverLogged: the title, the snippet and the AI's reason are untrusted page-derived text: never
// in a log line (AGENTS.md §8), in success and failure alike; the log has the result, verdict and token counts.
func TestFR_PL_6_PageTextNeverLogged(t *testing.T) {
	f, cs := claimsOf(2)
	const title, snippet, reason = "秘密标题QWERTY", "秘密片段ZXCVBN", "秘密理由ASDFGH"
	ai := newFakeAIService(t, http.StatusOK, `{"result":"ok","verdict":"same","same_claim_id":"`+cs[0]+`","reason":"`+reason+`","model":"m","tokens_in":7,"tokens_out":2}`)
	h := newJudgeHarness(t, f, AIJudge{URL: ai.srv.URL, Token: testAIToken})
	decodeJudge(t, h.post(judgeBody(t, cs, title, snippet), user()))
	// an invalid answer that carries the same text, and a body that is not JSON
	ai.body = `{"result":"ok","verdict":"different","same_claim_id":"` + cs[0] + `","reason":"` + reason + `"}`
	decodeJudge(t, h.post(judgeBody(t, cs, title, snippet), user()))
	ai.body = `not json ` + reason
	decodeJudge(t, h.post(judgeBody(t, cs, title, snippet), user()))
	logs := h.logs.String()
	for _, s := range []string{"QWERTY", "ZXCVBN", "ASDFGH", testAIToken} {
		require.NotContains(t, logs, s)
	}
	require.Contains(t, logs, `"verdict":"same"`)
	require.Contains(t, logs, `"tokens_in":7`)
}
