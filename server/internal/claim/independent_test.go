package claim

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func strp(s string) *string { return &s }

// TestFR_RV_3_CountIndependent: the independence rule of C1 (CI-B-018): distinct authors and distinct sources among
// the active items; a source is the normalised link, an item with materials and no link is its own source, a link the
// normaliser refuses is compared as stored.
func TestFR_RV_3_CountIndependent(t *testing.T) {
	const a, b, c = "01JAUTHOR00000000000000000A", "01JAUTHOR00000000000000000B", "01JAUTHOR00000000000000000C"
	cases := []struct {
		name  string
		items []EvidenceSource
		want  Independence
	}{
		{"none", nil, Independence{}},
		{"two items by one author", []EvidenceSource{
			{ID: "1", AuthorID: a, SourceURL: strp("https://news.example.com/a/1")},
			{ID: "2", AuthorID: a, SourceURL: strp("https://other.example.org/b/2")},
		}, Independence{Authors: 1, Sources: 2}},
		{"two items with one link", []EvidenceSource{
			{ID: "1", AuthorID: a, SourceURL: strp("https://news.example.com/a/1")},
			{ID: "2", AuthorID: b, SourceURL: strp("https://news.example.com/a/1")},
		}, Independence{Authors: 2, Sources: 1}},
		{"links that differ only by what normalisation removes", []EvidenceSource{
			{ID: "1", AuthorID: a, SourceURL: strp("https://news.example.com/a/1")},
			{ID: "2", AuthorID: b, SourceURL: strp("HTTPS://WWW.News.Example.com:443/a/1?utm_source=wx&spm=x#comments")},
			{ID: "3", AuthorID: c, SourceURL: strp("https://news.example.com/a/1?from=timeline")},
		}, Independence{Authors: 3, Sources: 1}},
		{"a query parameter that is kept makes another source", []EvidenceSource{
			{ID: "1", AuthorID: a, SourceURL: strp("https://news.example.com/a?id=1")},
			{ID: "2", AuthorID: b, SourceURL: strp("https://news.example.com/a?id=2")},
		}, Independence{Authors: 2, Sources: 2}},
		{"materials only: each item is its own source", []EvidenceSource{
			{ID: "1", AuthorID: a},
			{ID: "2", AuthorID: b},
		}, Independence{Authors: 2, Sources: 2}},
		{"materials only, one author", []EvidenceSource{
			{ID: "1", AuthorID: a},
			{ID: "2", AuthorID: a},
		}, Independence{Authors: 1, Sources: 2}},
		{"a link and materials", []EvidenceSource{
			{ID: "1", AuthorID: a, SourceURL: strp("https://news.example.com/a/1")},
			{ID: "2", AuthorID: b},
		}, Independence{Authors: 2, Sources: 2}},
		{"a link the normaliser refuses is compared as stored", []EvidenceSource{
			{ID: "1", AuthorID: a, SourceURL: strp("http://[::1")},
			{ID: "2", AuthorID: b, SourceURL: strp("http://[::1")},
			{ID: "3", AuthorID: c, SourceURL: strp("http://[::2")},
		}, Independence{Authors: 3, Sources: 2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, CountIndependent(tc.items, nil))
		})
	}

	// the strip list comes from config_params lookup.strip_params: a key on it is removed, another key is kept
	two := []EvidenceSource{
		{ID: "1", AuthorID: a, SourceURL: strp("https://news.example.com/a/1?share=abc")},
		{ID: "2", AuthorID: b, SourceURL: strp("https://news.example.com/a/1")},
	}
	assert.EqualValues(t, 2, CountIndependent(two, nil).Sources)
	assert.EqualValues(t, 1, CountIndependent(two, []string{"share"}).Sources)
}
