package lookup

import (
	"net"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

// normalize returns the normalised URL and host, following the numbered rules of testdata/url_normalize.json.
func normalize(raw string, strip []string) (string, string, error) {
	// 1. trim; only http and https; unparsable → invalid_url
	s := strings.TrimSpace(raw)
	if s == "" || !utf8.ValidString(s) {
		return "", "", ErrInvalidURL
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" {
		return "", "", ErrInvalidURL
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", ErrUnsupportedScheme
	}
	if u.Opaque != "" || u.Host == "" {
		return "", "", ErrInvalidURL
	}

	// 2. host lower-cased, internationalised host to punycode; 3. every leading www. label removed
	host, err := normalizeHost(u.Hostname())
	if err != nil {
		return "", "", ErrInvalidURL
	}
	// 4. user info is dropped by building the URL from parts; 5. default ports removed
	hostport := host
	if strings.Contains(host, ":") { // IPv6 literal
		hostport = "[" + host + "]"
	}
	if p := u.Port(); p != "" && !(scheme == "http" && p == "80") && !(scheme == "https" && p == "443") {
		hostport += ":" + p
	}

	// 8. path percent-encoded, case kept, all trailing '/' removed
	path := strings.TrimRight(u.EscapedPath(), "/")

	// 6. fragment dropped; 7. query filtered and sorted, raw parts kept as they are
	query := normalizeQuery(u.RawQuery, strip)

	out := scheme + "://" + hostport + path
	if query != "" {
		out += "?" + query
	}
	// 9. at most 2048 characters
	if utf8.RuneCountInString(out) > MaxURLLength {
		return "", "", ErrTooLong
	}
	return out, host, nil
}

func normalizeHost(h string) (string, error) {
	if h == "" {
		return "", ErrInvalidURL
	}
	if ip := net.ParseIP(h); ip != nil {
		return strings.ToLower(h), nil
	}
	a, err := idna.Lookup.ToASCII(h)
	if err != nil || a == "" {
		return "", ErrInvalidURL
	}
	a = strings.ToLower(a)
	for strings.HasPrefix(a, "www.") {
		a = strings.TrimPrefix(a, "www.")
	}
	if a == "" {
		return "", ErrInvalidURL
	}
	return a, nil
}

type queryPart struct{ key, whole string }

func normalizeQuery(raw string, strip []string) string {
	if raw == "" {
		return ""
	}
	drop := make(map[string]bool, len(strip))
	for _, k := range strip {
		drop[strings.ToLower(k)] = true
	}
	var kept []queryPart
	for _, part := range strings.Split(raw, "&") {
		if part == "" {
			continue
		}
		key, _, _ := strings.Cut(part, "=")
		lk := strings.ToLower(key)
		if strings.HasPrefix(lk, "utm_") || drop[lk] {
			continue
		}
		kept = append(kept, queryPart{key: key, whole: part})
	}
	sort.Slice(kept, func(i, j int) bool {
		if kept[i].key != kept[j].key {
			return kept[i].key < kept[j].key
		}
		return kept[i].whole < kept[j].whole
	})
	parts := make([]string, len(kept))
	for i, p := range kept {
		parts[i] = p.whole
	}
	return strings.Join(parts, "&")
}
