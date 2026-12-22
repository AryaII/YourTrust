package lookup

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Page text is cut into short chunks before the similar-claim query (FR-PL-1 step 3, architecture 9.6). pg_trgm's
// `%` compares a claim title with one whole string, and the similarity of a 20-character title with a 500-character
// snippet is far below any useful threshold even when the snippet contains the title word for word. word_similarity
// would find it, but `title <% text` cannot use idx_claims_title_trgm (the indexed column is the short side) and
// scans every claim: 1.5 s for 100 000 claims, measured. Sentence-sized chunks keep `%` meaningful and indexed
// (about 90 ms on the same data in the worst case, every title sharing the same characters).

const (
	maxTitleChunks   = 4  // the whole title plus up to 3 of its parts
	maxSnippetChunks = 12 // the first sentences of the snippet
	minTitleChunk    = 2  // runes; shorter pieces have too few trigrams to mean anything
	minSnippetChunk  = 4
	clauseSplitAt    = 40 // a sentence longer than this is cut at commas as well
	window           = 40 // a clause still longer than windowMax is cut into windows of this many runes ...
	windowStep       = 20 // ... that overlap by half
	windowMax        = 60
)

var (
	// titleSeparators split "说法 - 站点名" and "说法_频道_站点" into their parts.
	titleSeparators = regexp.MustCompile(`\s+[-–—·|]+\s+|[|｜_]|——`)
	sentenceEnds    = regexp.MustCompile(`[。！？；!?;\n\r]+|\.\s+|…+`)
	clauseMarks     = regexp.MustCompile(`[，,、：:]+`)
	spaces          = regexp.MustCompile(`\s+`)
)

// cleanText turns control characters into spaces, collapses runs of white space and trims the result.
func cleanText(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\r' {
			return ' '
		}
		return r
	}, s)
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(spaces.ReplaceAllString(l, " "))
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// chunker collects distinct chunks up to a limit.
type chunker struct {
	seen map[string]bool
	out  []string
	max  int
	min  int
}

func (c *chunker) add(s string) {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len(c.out) >= c.max || utf8.RuneCountInString(s) < c.min || c.seen[s] {
		return
	}
	c.seen[s] = true
	c.out = append(c.out, s)
}

// Chunks cuts the page title and snippet into the texts of a SimilarQuery. The title yields itself and its parts
// between site separators; the snippet yields its sentences, long sentences cut at commas and, if still long, into
// overlapping windows. A snippet chunk equal to a title chunk is dropped (the title basis wins).
func Chunks(title, snippet string) (titleChunks, snippetChunks []string) {
	seen := map[string]bool{}
	tc := chunker{seen: seen, max: maxTitleChunks, min: minTitleChunk}
	if t := cleanText(title); t != "" {
		tc.add(t)
		if parts := titleSeparators.Split(t, -1); len(parts) > 1 {
			for _, p := range parts {
				tc.add(p)
			}
		}
	}
	sc := chunker{seen: seen, max: maxSnippetChunks, min: minSnippetChunk}
	for _, sentence := range sentenceEnds.Split(cleanText(snippet), -1) {
		sentence = strings.TrimSpace(sentence)
		if utf8.RuneCountInString(sentence) <= clauseSplitAt {
			sc.add(sentence)
			continue
		}
		for _, clause := range clauseMarks.Split(sentence, -1) {
			for _, w := range windows(strings.TrimSpace(clause)) {
				sc.add(w)
			}
		}
	}
	return tc.out, sc.out
}

// windows returns s itself when it has at most windowMax runes, otherwise overlapping pieces of window runes.
func windows(s string) []string {
	r := []rune(s)
	if len(r) <= windowMax {
		return []string{s}
	}
	var out []string
	for i := 0; i < len(r); i += windowStep {
		end := min(i+window, len(r))
		out = append(out, string(r[i:end]))
		if end == len(r) {
			break
		}
	}
	return out
}
