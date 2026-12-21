package claim

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestFR_CL_3_ParseComment(t *testing.T) {
	v, err := ParseComment([]byte(`{"body":"  第一行\r\n第二行\t附注  "}`))
	require.NoError(t, err)
	require.Equal(t, "第一行\n第二行\t附注", v, "trimmed, CRLF becomes LF, tab kept")

	v, err = ParseComment([]byte(`{"body":"` + strings.Repeat("字", CommentMax) + `"}`))
	require.NoError(t, err, "500 characters is the maximum")
	require.Len(t, []rune(v), CommentMax)

	_, err = ParseComment([]byte(`{"body":"好"}`))
	require.NoError(t, err, "1 character is the minimum")
	_, err = ParseComment([]byte(`{"body":"👍🏻\u200d"}`))
	require.NoError(t, err, "a visible character with a joiner is fine")

	for name, c := range map[string]struct{ body, want string }{
		"empty":             {`{"body":""}`, "body:length"},
		"spaces only":       {`{"body":"  \n "}`, "body:length"},
		"501 characters":    {`{"body":"` + strings.Repeat("字", CommentMax+1) + `"}`, "body:length"},
		"missing":           {`{}`, "body:length"},
		"null":              {`{"body":null}`, "body:length"},
		"not a string":      {`{"body":5}`, "body:length"},
		"bell character":    {`{"body":"a\u0007b"}`, "body:charset"},
		"NUL":               {`{"body":"a\u0000b"}`, "body:charset"},
		"lone CR":           {`{"body":"a\rb"}`, "body:charset"},
		"zero width only":   {`{"body":"\u200b\u200b"}`, "body:length"},
		"bidi override":     {`{"body":"abc\u202edef"}`, "body:charset"},
		"bidi isolate":      {`{"body":"abc\u2067def"}`, "body:charset"},
		"not JSON":          {`{`, "body:json"},
		"array, not object": {`["x"]`, "body:json"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseComment([]byte(c.body))
			require.Equal(t, []string{c.want}, fieldsOf(t, err))
		})
	}
}

// TestFR_CL_3_AllowedActions: a guest, a banned user and anyone on a folded claim get none (E14, ACCOUNT_BANNED,
// E34); an AI account never votes (architecture 10).
func TestFR_CL_3_AllowedActions(t *testing.T) {
	human := Viewer{LoggedIn: true, UserID: "u", Kind: "human"}
	require.Equal(t, []string{ActionVote, ActionComment, ActionAddEvidence, ActionCreateBounty}, AllowedActions(human, false))
	require.Equal(t, []string{}, AllowedActions(human, true), "folded")
	require.Equal(t, []string{}, AllowedActions(Viewer{}, false), "guest")
	banned := human
	banned.Banned = true
	require.Equal(t, []string{}, AllowedActions(banned, false), "banned")
	ai := human
	ai.Kind = "ai"
	require.Equal(t, []string{ActionComment, ActionAddEvidence, ActionCreateBounty}, AllowedActions(ai, false), "AI accounts never vote")
}

// TestFR_CL_3_FoldedVisibleToAuthorOnly: PRD 13 "已折叠：仅作者和后台".
func TestFR_CL_3_FoldedVisibleToAuthorOnly(t *testing.T) {
	author := Viewer{LoggedIn: true, UserID: "a"}
	require.True(t, visible(author, "folded", "a"))
	require.False(t, visible(Viewer{LoggedIn: true, UserID: "b"}, "folded", "a"))
	require.False(t, visible(Viewer{}, "folded", "a"), "a guest is never the author")
	require.False(t, visible(Viewer{}, "folded", ""), "an empty creator id does not match a guest")
	require.True(t, visible(Viewer{}, "normal", "a"))
}

func TestFR_CL_3_ParsePage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	parse := func(q string) (PageQuery, error) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", "/x"+q, nil)
		return parsePage(c)
	}
	p, err := parse("")
	require.NoError(t, err)
	require.Equal(t, PageQuery{Page: 1, PageSize: DefaultPageSize}, p)
	p, err = parse("?page=200&page_size=50")
	require.NoError(t, err, "depth 10 000 is the maximum")
	require.Equal(t, PageQuery{Page: 200, PageSize: 50}, p)

	for q, want := range map[string]string{
		"?page=0":                    "page:min_1",
		"?page=-1":                   "page:min_1",
		"?page=x":                    "page:min_1",
		"?page=99999999999999999999": "page:max_depth",
		"?page=201&page_size=50":     "page:max_depth",
		"?page_size=0":               "page_size:range_1_50",
		"?page_size=51":              "page_size:range_1_50",
	} {
		_, err := parse(q)
		require.Equal(t, []string{want}, fieldsOf(t, err), q)
	}
}
