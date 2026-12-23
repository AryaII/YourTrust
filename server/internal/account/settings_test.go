package account

import (
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFR_PL_4_NormalizeSkipDomain: the stored form of a skip-list entry (PRD 13.1, CI-C-007 (3)) is the one the
// extension's normalizeSkipDomain gives: lower case, punycode, no www., host only.
func TestFR_PL_4_NormalizeSkipDomain(t *testing.T) {
	ok := map[string]string{
		"example.com":                         "example.com",
		"Example.COM":                         "example.com",
		"  news.example.com  ":                "news.example.com",
		"www.example.com":                     "example.com",
		"WWW.www.example.com":                 "example.com",
		"example.com.":                        "example.com",
		"*.example.com":                       "example.com",
		"https://News.Example.com:8443/a?b#c": "news.example.com",
		"HTTP://user:pw@example.com/":         "example.com",
		"例子.中国":                               "xn--fsqu00a.xn--fiqs8s",
		"ＥＸＡＭＰＬＥ．ｃｏｍ":                         "example.com",
		"192.168.0.1":                         "192.168.0.1",
		"10.0.0.255:8080":                     "10.0.0.255",
		"a.b2.cn":                             "a.b2.cn",
		"2001:db8::1":                         "2001:db8::1",
		strings.Repeat("a.", 126) + "c":       strings.Repeat("a.", 126) + "c",
		"[2001:DB8:0:0:0:0:0:1]":              "2001:db8::1",
		"http://[::ffff:1.2.3.4]:80/":         "::ffff:102:304",
		"xn--fsqu00a.xn--fiqs8s":              "xn--fsqu00a.xn--fiqs8s",
		"www":                                 "www",
		strings.Repeat("a.", 100) + "cn":      strings.Repeat("a.", 100) + "cn",
	}
	for in, want := range ok {
		got, valid := normalizeSkipDomain(in)
		require.True(t, valid, "%q", in)
		assert.Equal(t, want, got, "%q", in)
		again, valid := normalizeSkipDomain(got)
		require.True(t, valid, "%q: the stored form is valid input", got)
		assert.Equal(t, got, again, "%q: normalising twice changes nothing", in)
	}
	for _, in := range []string{
		"", "   ", "*.", "www.", "ftp://example.com", "exa mple.com", "exa_mple.com",
		"-example.com", "example-.com", "example..com", ".example.com", "http://", "https://:443/",
		"example.com:port", "[2001:db8::1", "[fe80::1%25eth0]", strings.Repeat("a", 64) + ".com",
		strings.Repeat("abcdefghi.", 26) + "com", "a\tb.com", "<script>.com",
		strings.Repeat("a.", 126) + "cn", // 254 characters: over the 253 of a host name (the extension's HOST_RE)
		// numeric hosts WHATWG rewrites as an IPv4 address: only the canonical dotted quad is stored
		"127.1", "0x7f.0.0.1", "127.0.0.01", "1.2.3.4.5", "256.1.1.1", "a.b.123", "a.0x1f",
	} {
		got, valid := normalizeSkipDomain(in)
		assert.False(t, valid, "%q gave %q", in, got)
	}
}

// TestFR_PL_4_IPv6String matches the WHATWG serialiser on the cases where it differs from net.IP.String.
func TestFR_PL_4_IPv6String(t *testing.T) {
	for in, want := range map[string]string{
		"::":                   "::",
		"::1":                  "::1",
		"1::":                  "1::",
		"1:0:0:2:0:0:0:3":      "1:0:0:2::3",
		"1:0:2:0:3:0:4:0":      "1:0:2:0:3:0:4:0",
		"2001:db8:0:0:1:0:0:1": "2001:db8::1:0:0:1",
		"::ffff:1.2.3.4":       "::ffff:102:304",
		"FE80:0000::00AB":      "fe80::ab",
		"1:2:3:4:5:6:7:8":      "1:2:3:4:5:6:7:8",
		"0:0:1:0:0:0:0:1":      "0:0:1::1",
	} {
		ip := net.ParseIP(in)
		require.NotNil(t, ip, in)
		assert.Equal(t, want, ipv6String(ip.To16()), in)
	}
}

// TestFR_PL_4_SettingsUpdateParse: a partial update (only present fields change), skip_domains replaced as a whole,
// normalised and de-duplicated; every schema violation is 400 VALIDATION_FAILED with the field named.
func TestFR_PL_4_SettingsUpdateParse(t *testing.T) {
	p, err := parseSettingsUpdate([]byte(`{}`))
	require.Nil(t, err)
	assert.Nil(t, p.FullURLLookup)
	assert.Nil(t, p.AutoHint)
	assert.Nil(t, p.SkipDomains, "absent skip_domains keeps the list")

	p, err = parseSettingsUpdate([]byte(`{"full_url_lookup": false, "is_reviewer": true, "x": 1}`))
	require.Nil(t, err, "unknown fields are ignored; roles change only through switchReviewer")
	require.NotNil(t, p.FullURLLookup)
	assert.False(t, *p.FullURLLookup)
	assert.Nil(t, p.AutoHint)
	assert.Nil(t, p.SkipDomains)

	p, err = parseSettingsUpdate([]byte(`{"auto_hint": true, "skip_domains": []}`))
	require.Nil(t, err)
	require.NotNil(t, p.AutoHint)
	assert.True(t, *p.AutoHint)
	require.NotNil(t, p.SkipDomains, "an empty list clears the list")
	assert.Empty(t, p.SkipDomains)

	p, err = parseSettingsUpdate([]byte(`{"skip_domains": ["B.com", "www.a.com", "b.com", "https://a.com/x", "c.cn"]}`))
	require.Nil(t, err)
	assert.Equal(t, []string{"b.com", "a.com", "c.cn"}, p.SkipDomains, "normalised; the first of each duplicate keeps its place")

	full := make([]string, skipDomainsMax)
	for i := range full {
		full[i] = fmt.Sprintf(`"d%d.cn"`, i)
	}
	p, err = parseSettingsUpdate([]byte(`{"skip_domains": [` + strings.Join(full, ",") + `]}`))
	require.Nil(t, err, "200 entries are allowed")
	assert.Len(t, p.SkipDomains, skipDomainsMax)

	host := strings.Repeat("a.", 125) + "c" // 251 characters
	long := "www." + host                   // 255 characters as sent, the schema maximum
	p, err = parseSettingsUpdate([]byte(`{"skip_domains": ["` + long + `"]}`))
	require.Nil(t, err, "255 characters are allowed")
	assert.Equal(t, []string{host}, p.SkipDomains)

	bad := map[string]struct {
		body   string
		fields []string
	}{
		"not JSON":              {`{`, []string{"body"}},
		"array body":            {`[]`, []string{"body"}},
		"null body":             {`null`, []string{"body"}},
		"null flag":             {`{"full_url_lookup": null}`, []string{"full_url_lookup"}},
		"string flag":           {`{"auto_hint": "false"}`, []string{"auto_hint"}},
		"null list":             {`{"skip_domains": null}`, []string{"skip_domains"}},
		"list of numbers":       {`{"skip_domains": [1]}`, []string{"skip_domains"}},
		"string list":           {`{"skip_domains": "a.com"}`, []string{"skip_domains"}},
		"201 entries":           {`{"skip_domains": [` + strings.Join(full, ",") + `, "x.cn"]}`, []string{"skip_domains"}},
		"256 characters":        {`{"skip_domains": ["a` + long + `"]}`, []string{"skip_domains[0]"}},
		"254-character host":    {`{"skip_domains": ["a.a` + host + `"]}`, []string{"skip_domains[0]"}},
		"invalid entries named": {`{"skip_domains": ["a.com", "", "b c", "d.cn"], "auto_hint": 0}`, []string{"auto_hint", "skip_domains[1]", "skip_domains[2]"}},
	}
	for name, c := range bad {
		t.Run(name, func(t *testing.T) {
			_, err := parseSettingsUpdate([]byte(c.body))
			require.NotNil(t, err)
			assert.Equal(t, 400, err.Status)
			assert.Equal(t, "VALIDATION_FAILED", string(err.Code))
			assert.ElementsMatch(t, c.fields, fieldNames(err.Details.(map[string]any)["fields"]))
		})
	}
}
