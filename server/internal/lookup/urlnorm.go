package lookup

// URL normalisation, following the numbered rules of testdata/url_normalize.json. The extension and the web site
// parse with the browser's WHATWG URL parser (`new URL`) and must compute the same url_hash, so this file follows the
// WHATWG URL Standard for the parts it needs (http and https only, which are "special" schemes) instead of Go's
// net/url, which re-encodes some characters WHATWG keeps (|) and rejects input WHATWG accepts (%zz, \, my_host).

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

// whatwgIDNA is WHATWG "domain to ASCII": UTS #46 non-transitional, CheckHyphens=false, UseSTD3ASCIIRules=false,
// CheckBidi and CheckJoiners on, VerifyDnsLength off.
var whatwgIDNA = idna.New(idna.MapForLookup(), idna.Transitional(false), idna.StrictDomainName(false),
	idna.CheckHyphens(false), idna.CheckJoiners(true), idna.BidiRule(), idna.VerifyDNSLength(false))

// normalize returns the normalised URL and host.
func normalize(raw string, strip []string) (string, string, error) {
	// 1. WHATWG pre-processing: strip leading/trailing C0 controls and spaces, remove every tab and newline
	s := strings.TrimFunc(raw, func(r rune) bool { return r <= 0x20 })
	s = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(s)
	if s == "" || !utf8.ValidString(s) {
		return "", "", ErrInvalidURL
	}
	scheme, rest, ok := splitScheme(s)
	if !ok {
		return "", "", ErrInvalidURL // no scheme and no base URL: unparsable
	}
	if scheme != "http" && scheme != "https" {
		return "", "", ErrUnsupportedScheme
	}

	// special authority: any number of / or \ before the host ("https:example.com" is https://example.com/)
	rest = strings.TrimLeft(rest, `/\`)
	end := strings.IndexAny(rest, `/\?#`)
	if end < 0 {
		end = len(rest)
	}
	authority, rest := rest[:end], rest[end:]

	// 6. fragment dropped
	if i := strings.IndexByte(rest, '#'); i >= 0 {
		rest = rest[:i]
	}
	rawPath, rawQuery, hasQuery := strings.Cut(rest, "?")

	// 4. user info dropped (the last @ ends it)
	if i := strings.LastIndexByte(authority, '@'); i >= 0 {
		authority = authority[i+1:]
	}
	hostPart, port, err := splitPort(authority)
	if err != nil {
		return "", "", err
	}
	// 2., 3. host
	host, err := parseHost(hostPart)
	if err != nil {
		return "", "", err
	}
	hostport := host
	if strings.Contains(host, ":") {
		hostport = "[" + host + "]"
	}
	// 5. default ports removed
	if port != "" && !(scheme == "http" && port == "80") && !(scheme == "https" && port == "443") {
		hostport += ":" + port
	}

	// 8. path: WHATWG path percent-encoding and dot segments; all trailing '/' removed
	path := strings.TrimRight(normalizePath(rawPath), "/")

	// 7. query
	query := ""
	if hasQuery {
		query = normalizeQuery(encodeSet(rawQuery, isSpecialQuerySet), strip)
	}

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

// splitScheme returns the lower-cased scheme and what follows the colon, when s starts with a valid scheme
// (ASCII letter, then letters, digits, +, -, .).
func splitScheme(s string) (string, string, bool) {
	i := strings.IndexByte(s, ':')
	if i < 1 {
		return "", "", false
	}
	for j := 0; j < i; j++ {
		c := s[j]
		isAlpha := (c|0x20) >= 'a' && (c|0x20) <= 'z'
		if !(isAlpha || (j > 0 && ((c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.'))) {
			return "", "", false
		}
	}
	return strings.ToLower(s[:i]), s[i+1:], true
}

// splitPort separates host and port. The port is digits only (empty = none), at most 65535, serialised without
// leading zeros.
func splitPort(authority string) (string, string, error) {
	host, port := authority, ""
	if strings.HasPrefix(authority, "[") {
		i := strings.IndexByte(authority, ']')
		if i < 0 {
			return "", "", ErrInvalidURL
		}
		host, port = authority[:i+1], strings.TrimPrefix(authority[i+1:], ":")
		if len(authority) > i+1 && authority[i+1] != ':' {
			return "", "", ErrInvalidURL
		}
	} else if i := strings.LastIndexByte(authority, ':'); i >= 0 {
		host, port = authority[:i], authority[i+1:]
	}
	if port == "" {
		return host, "", nil
	}
	for _, c := range port {
		if c < '0' || c > '9' {
			return "", "", ErrInvalidURL
		}
	}
	n, err := strconv.ParseUint(port, 10, 32)
	if err != nil || n > 65535 {
		return "", "", ErrInvalidURL
	}
	return host, strconv.FormatUint(n, 10), nil
}

// forbiddenDomain are WHATWG forbidden domain code points besides C0 controls and U+007F.
const forbiddenDomain = " #%/:<>?@[\\]^|"

// parseHost implements the WHATWG host parser for special schemes, then removes every leading "www." label (rule 3).
func parseHost(h string) (string, error) {
	if h == "" {
		return "", ErrInvalidURL
	}
	if strings.HasPrefix(h, "[") {
		if !strings.HasSuffix(h, "]") {
			return "", ErrInvalidURL
		}
		ip := net.ParseIP(h[1 : len(h)-1])
		if ip == nil || ip.To16() == nil || strings.Contains(h, "%") {
			return "", ErrInvalidURL
		}
		return ipv6String(ip.To16()), nil
	}
	d := percentDecode(h)
	if !utf8.ValidString(d) {
		return "", ErrInvalidURL
	}
	a, err := whatwgIDNA.ToASCII(d)
	if err != nil || a == "" {
		return "", ErrInvalidURL
	}
	for _, r := range a {
		if r < 0x20 || r == 0x7F || strings.ContainsRune(forbiddenDomain, r) {
			return "", ErrInvalidURL
		}
	}
	if endsInNumber(a) {
		v4, err := parseIPv4(a)
		if err != nil {
			return "", ErrInvalidURL
		}
		return v4, nil
	}
	for strings.HasPrefix(a, "www.") {
		a = strings.TrimPrefix(a, "www.")
	}
	if a == "" {
		return "", ErrInvalidURL
	}
	return a, nil
}

// percentDecode decodes %XX sequences; invalid sequences stay as they are (WHATWG percent-decode).
func percentDecode(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			v, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			b.WriteByte(byte(v))
			i += 2
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c|0x20 >= 'a' && c|0x20 <= 'f')
}

// endsInNumber reports whether the last label (ignoring one trailing empty label) is a number, which makes the host
// an IPv4 address for WHATWG.
func endsInNumber(h string) bool {
	labels := strings.Split(h, ".")
	if labels[len(labels)-1] == "" {
		if len(labels) == 1 {
			return false
		}
		labels = labels[:len(labels)-1]
	}
	last := labels[len(labels)-1]
	if last == "" {
		return false
	}
	if strings.Trim(last, "0123456789") == "" {
		return true
	}
	_, err := ipv4Number(last)
	return err == nil
}

// ipv4Number parses one IPv4 part: 0x/0X hex, leading 0 octal, else decimal.
func ipv4Number(p string) (uint64, error) {
	if p == "" {
		return 0, ErrInvalidURL
	}
	base := 10
	switch {
	case len(p) >= 2 && (p[:2] == "0x" || p[:2] == "0X"):
		p, base = p[2:], 16
		if p == "" {
			return 0, nil
		}
	case len(p) >= 2 && p[0] == '0':
		p, base = p[1:], 8
	}
	return strconv.ParseUint(p, base, 64)
}

// parseIPv4 is the WHATWG IPv4 parser (1 to 4 parts, the last part fills the remaining bytes).
func parseIPv4(h string) (string, error) {
	parts := strings.Split(h, ".")
	if parts[len(parts)-1] == "" && len(parts) > 1 {
		parts = parts[:len(parts)-1]
	}
	if len(parts) > 4 {
		return "", ErrInvalidURL
	}
	nums := make([]uint64, len(parts))
	for i, p := range parts {
		n, err := ipv4Number(p)
		if err != nil {
			return "", ErrInvalidURL
		}
		nums[i] = n
	}
	for _, n := range nums[:len(nums)-1] {
		if n > 255 {
			return "", ErrInvalidURL
		}
	}
	last := nums[len(nums)-1]
	if last >= 1<<(8*(5-len(nums))) {
		return "", ErrInvalidURL
	}
	v := last
	for i, n := range nums[:len(nums)-1] {
		v += n << (8 * (3 - i))
	}
	return fmt.Sprintf("%d.%d.%d.%d", v>>24, (v>>16)&0xFF, (v>>8)&0xFF, v&0xFF), nil
}

// ipv6String serialises like WHATWG: lower-case hex pieces, the first longest run of two or more zero pieces as "::".
func ipv6String(ip net.IP) string {
	var pieces [8]uint16
	for i := range pieces {
		pieces[i] = uint16(ip[2*i])<<8 | uint16(ip[2*i+1])
	}
	start, length := -1, 1
	for i := 0; i < 8; {
		if pieces[i] != 0 {
			i++
			continue
		}
		j := i
		for j < 8 && pieces[j] == 0 {
			j++
		}
		if j-i > length {
			start, length = i, j-i
		}
		i = j
	}
	var b strings.Builder
	for i := 0; i < 8; i++ {
		if i == start {
			b.WriteString("::")
			i += length - 1
			continue
		}
		if b.Len() > 0 && !strings.HasSuffix(b.String(), ":") {
			b.WriteByte(':')
		}
		b.WriteString(strconv.FormatUint(uint64(pieces[i]), 16))
	}
	return b.String()
}

// isPathSet is the WHATWG path percent-encode set (C0 controls, above U+007E, space " # < > ? ^ ` { }). The ^ was
// added in December 2024 (whatwg/url#846); browsers already wrote it as %5E.
func isPathSet(r rune) bool {
	return r < 0x20 || r > 0x7E || strings.ContainsRune(" \"#<>?^`{}", r)
}

// isSpecialQuerySet is the WHATWG special-query percent-encode set (C0 controls, above U+007E, space " # < > ').
func isSpecialQuerySet(r rune) bool {
	return r < 0x20 || r > 0x7E || strings.ContainsRune(" \"#<>'", r)
}

// encodeSet percent-encodes (UTF-8, upper-case hex) every code point in set; existing %XX and stray % stay as is.
func encodeSet(s string, set func(rune) bool) string {
	var b strings.Builder
	for _, r := range s {
		if !set(r) {
			b.WriteRune(r)
			continue
		}
		var buf [4]byte
		n := utf8.EncodeRune(buf[:], r)
		for _, c := range buf[:n] {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func isSingleDot(seg string) bool { return seg == "." || strings.EqualFold(seg, "%2e") }

func isDoubleDot(seg string) bool {
	switch strings.ToLower(seg) {
	case "..", ".%2e", "%2e.", "%2e%2e":
		return true
	}
	return false
}

// normalizePath is the WHATWG path state for special schemes: \ is a separator, "." and ".." segments are resolved,
// each segment is percent-encoded with the path set. The result starts with "/".
func normalizePath(raw string) string {
	// the path starts after the authority with one separator (or is empty)
	if raw != "" {
		raw = raw[1:]
	}
	// split on / and \, keeping empty segments ("/a//b" has three)
	all := strings.Split(strings.ReplaceAll(raw, `\`, "/"), "/")
	var parts []string
	for i, seg := range all {
		last := i == len(all)-1
		switch {
		case isDoubleDot(seg):
			if len(parts) > 0 {
				parts = parts[:len(parts)-1]
			}
			if last {
				parts = append(parts, "")
			}
		case isSingleDot(seg):
			if last {
				parts = append(parts, "")
			}
		default:
			parts = append(parts, encodeSet(seg, isPathSet))
		}
	}
	return "/" + strings.Join(parts, "/")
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
