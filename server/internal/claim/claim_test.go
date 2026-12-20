package claim

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/lookup"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

func fieldsOf(t *testing.T, err error) []string {
	t.Helper()
	var e *yterr.Error
	require.True(t, errors.As(err, &e), "want *yterr.Error, got %v", err)
	require.Equal(t, http.StatusBadRequest, e.Status)
	require.Equal(t, oapi.VALIDATIONFAILED, e.Code)
	var out []string
	for _, f := range e.Details.(map[string]any)["fields"].([]yterr.FieldError) {
		out = append(out, f.Field+":"+f.Rule)
	}
	return out
}

var testCfg = CreateConfig{StripParams: lookup.DefaultStripParams}

func TestFR_CL_2_ParseCreate(t *testing.T) {
	in, err := ParseCreate(testCfg, []byte(`{"title":"  5G 基站辐射会致癌  ","domain":"health"}`))
	require.NoError(t, err)
	require.Equal(t, "5G 基站辐射会致癌", in.Title, "trimmed")
	require.Equal(t, "health", in.Domain)
	require.Nil(t, in.Source)
	require.Equal(t, "web", in.Via, "default source of claim.created (CI-B-001)")

	in, err = ParseCreate(testCfg, []byte(`{"title":"一二三四五","domain":"other","via":"plugin",
		"source_url":" HTTPS://WWW.Example.com/News/A/?utm_source=x&id=7#top "}`))
	require.NoError(t, err, "5 characters is the minimum")
	require.Equal(t, "plugin", in.Via)
	require.NotNil(t, in.Source)
	require.Equal(t, "https://example.com/News/A?id=7", in.Source.URL)
	require.Len(t, in.Source.URLHash, 64)

	_, err = ParseCreate(testCfg, []byte(`{"title":"`+strings.Repeat("字", TitleMax)+`","domain":"other","source_url":null,"via":null}`))
	require.NoError(t, err, "120 characters is the maximum; null optional fields are absent")

	for name, c := range map[string]struct {
		body string
		want []string
	}{
		"4 characters":       {`{"title":"一二三四","domain":"health"}`, []string{"title:length"}},
		"121 characters":     {`{"title":"` + strings.Repeat("字", TitleMax+1) + `","domain":"health"}`, []string{"title:length"}},
		"spaces only":        {`{"title":"          ","domain":"health"}`, []string{"title:length"}},
		"title not a string": {`{"title":12345,"domain":"health"}`, []string{"title:length"}},
		"line break":         {`{"title":"第一行\n第二行内容","domain":"health"}`, []string{"title:charset"}},
		"NUL":                {`{"title":"abcde\u0000","domain":"health"}`, []string{"title:charset"}},
		"no domain":          {`{"title":"一二三四五"}`, []string{"domain:enum"}},
		"unknown domain":     {`{"title":"一二三四五","domain":"sports"}`, []string{"domain:enum"}},
		"Chinese domain":     {`{"title":"一二三四五","domain":"健康"}`, []string{"domain:enum"}},
		"ftp source":         {`{"title":"一二三四五","domain":"health","source_url":"ftp://a.com/x"}`, []string{"source_url:url"}},
		"no scheme":          {`{"title":"一二三四五","domain":"health","source_url":"example.com/a"}`, []string{"source_url:url"}},
		"source not string":  {`{"title":"一二三四五","domain":"health","source_url":7}`, []string{"source_url:url"}},
		"source too long":    {`{"title":"一二三四五","domain":"health","source_url":"https://a.com/` + strings.Repeat("a", 2040) + `"}`, []string{"source_url:max_length"}},
		"bad via":            {`{"title":"一二三四五","domain":"health","via":"app"}`, []string{"via:enum"}},
		"everything wrong":   {`{"title":"x","domain":"y","via":1}`, []string{"title:length", "domain:enum", "via:enum"}},
	} {
		_, err := ParseCreate(testCfg, []byte(c.body))
		require.Equal(t, c.want, fieldsOf(t, err), name)
	}
	for _, body := range []string{``, `[]`, `"x"`, `{"title":`} {
		_, err := ParseCreate(testCfg, []byte(body))
		require.Equal(t, []string{"body:json"}, fieldsOf(t, err), body)
	}
}

func searchCtx(rawQuery string) *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/claims?"+rawQuery, nil)
	return c
}

func TestFR_CL_2_ParseSearch(t *testing.T) {
	q, err := parseSearch(searchCtx(""))
	require.NoError(t, err)
	require.Equal(t, SearchQuery{Page: 1, PageSize: DefaultPageSize}, q, "empty keyword lists the newest")

	q, err = parseSearch(searchCtx("q=%20%E7%96%AB%E8%8B%97%20&domain=health&page=3&page_size=50"))
	require.NoError(t, err)
	require.Equal(t, "疫苗", q.Q, "trimmed")
	require.Equal(t, "health", *q.Domain)
	require.Equal(t, 3, q.Page)
	require.Equal(t, 50, q.PageSize)

	_, err = parseSearch(searchCtx("q=" + strings.Repeat("%E5%AD%97", QueryMax)))
	require.NoError(t, err, "100 characters is the maximum")
	_, err = parseSearch(searchCtx("page=200&page_size=50"))
	require.NoError(t, err, "depth 10 000 is allowed")

	for raw, want := range map[string][]string{
		"q=" + strings.Repeat("%E5%AD%97", QueryMax+1): {"q:max_length"},
		"q=a%00b":                   {"q:charset"},
		"q=%FF":                     {"q:charset"},
		"domain=sports":             {"domain:enum"},
		"page=0":                    {"page:min_1"},
		"page=x":                    {"page:min_1"},
		"page_size=0":               {"page_size:range_1_50"},
		"page_size=51":              {"page_size:range_1_50"},
		"page=201&page_size=50":     {"page:max_depth"},
		"page=10001":                {"page:max_depth"},
		"page=99999999999999999999": {"page:max_depth"},
		"page=-1":                   {"page:min_1"},
	} {
		_, err := parseSearch(searchCtx(raw))
		require.Equal(t, want, fieldsOf(t, err), raw)
	}
}

type fakeSearcher struct {
	res   SearchResult
	err   error
	calls int
}

func (f *fakeSearcher) Search(context.Context, SearchQuery) (SearchResult, error) {
	f.calls++
	return f.res, f.err
}

// TestFR_CL_2_E36_FallbackSearcher: Elasticsearch absent or failing → the PostgreSQL searcher answers.
func TestFR_CL_2_E36_FallbackSearcher(t *testing.T) {
	pg := &fakeSearcher{res: SearchResult{Total: 1}}
	r, err := FallbackSearcher{Fallback: pg}.Search(context.Background(), SearchQuery{})
	require.NoError(t, err)
	require.EqualValues(t, 1, r.Total, "no primary (M2): PostgreSQL")

	es := &fakeSearcher{err: errors.New("es down")}
	r, err = FallbackSearcher{Primary: es, Fallback: pg}.Search(context.Background(), SearchQuery{})
	require.NoError(t, err)
	require.EqualValues(t, 1, r.Total, "primary failed: PostgreSQL")
	require.Equal(t, 1, es.calls)

	es = &fakeSearcher{res: SearchResult{Total: 9}}
	r, err = FallbackSearcher{Primary: es, Fallback: pg}.Search(context.Background(), SearchQuery{})
	require.NoError(t, err)
	require.EqualValues(t, 9, r.Total, "primary answered")
	require.Equal(t, 2, pg.calls, "PostgreSQL not asked when the primary answered")
}

func TestFR_CL_2_HasMore(t *testing.T) {
	require.True(t, hasMore(1, 20, 21))
	require.False(t, hasMore(1, 20, 20))
	require.False(t, hasMore(2, 20, 21))
	require.True(t, hasMore(199, 50, 1_000_000), "page 200 × 50 = 10 000 is still reachable")
	require.False(t, hasMore(200, 50, 1_000_000), "page 201 would be beyond the depth cap")
	require.False(t, hasMore(10000, 1, 1_000_000))
}

func TestFR_CL_2_LikeEscape(t *testing.T) {
	require.Equal(t, `100\%\_a\\b`, likeEscaper.Replace(`100%_a\b`))
}
