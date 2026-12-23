package account

// getSettings and updateSettings (FR-PL-4 server side, FR-AC-6; CI-C-007 (3)). Table user_settings, one row per user,
// created on the first update. Roles (is_reviewer, is_arbitrator) are read from users; they change only through
// switchReviewer / switchArbitrator, never here.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/net/idna"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Limits of SettingsUpdate.skip_domains (api/openapi.yaml; PRD 13.1 不查询名单: at most 200 domains).
const (
	skipDomainsMax   = 200
	skipDomainMaxLen = 255 // characters of one entry as sent (schema maxLength)
	skipHostMaxLen   = 253 // the normalised host: DNS limit, the extension's HOST_RE
)

// Defaults of a user without a user_settings row: the column defaults of db/migrations/0001_init.up.sql
// (TestFR_PL_4_SettingsDefaultsMatchTable_Integration keeps the two equal).
const (
	defaultFullURLLookup = true
	defaultAutoHint      = true
)

const (
	msgSkipInvalid  = "请输入域名，例如 example.com"
	msgSkipTooMany  = "名单已满"
	msgSettingsBody = "设置格式不正确"
)

// skipIDNA is the WHATWG domain-to-ASCII profile (the one internal/lookup uses for page hosts), so an entry is stored
// in the form the extension compares page hosts in: lower case, IDN as punycode.
var skipIDNA = idna.New(idna.MapForLookup(), idna.Transitional(false), idna.StrictDomainName(false),
	idna.CheckHyphens(false), idna.CheckJoiners(true), idna.BidiRule(), idna.VerifyDNSLength(false))

var (
	hostRE   = regexp.MustCompile(`^([a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$`)
	schemeRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)
)

// normalizeSkipDomain turns one skip-list entry into its stored form (PRD 13.1 「域名转小写并去掉 www.」, CI-C-007 (3)):
// lower case, IDN as punycode, every leading "www." and a trailing dot removed; a pasted address keeps only its host
// (no scheme, port, path), a leading "*." is dropped. It mirrors normalizeSkipDomain of the extension
// (extension/src/settings/privacy.ts), so a list the extension already cleaned comes back unchanged. ok is false
// when the entry is not a host name or an IP address.
func normalizeSkipDomain(in string) (string, bool) {
	s := strings.TrimSpace(in)
	s = strings.TrimPrefix(s, "*.")
	if s == "" {
		return "", false
	}
	if ip := net.ParseIP(s); ip != nil && strings.Contains(s, ":") { // a bare IPv6 address: the stored form of one
		return ipv6String(ip.To16()), true
	}
	if !schemeRE.MatchString(s) {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https")) {
		return "", false
	}
	host := u.Hostname() // no port, no IPv6 brackets
	if strings.Contains(host, ":") {
		ip := net.ParseIP(host)
		if ip == nil || strings.Contains(host, "%") {
			return "", false
		}
		return ipv6String(ip.To16()), true
	}
	a, err := skipIDNA.ToASCII(host)
	if err != nil {
		return "", false
	}
	for strings.HasPrefix(a, "www.") {
		a = strings.TrimPrefix(a, "www.")
	}
	a = strings.TrimSuffix(a, ".")
	if a == "" || len(a) > skipHostMaxLen || !hostRE.MatchString(a) {
		return "", false
	}
	if endsInNumber(a) {
		// WHATWG reads such a host as an IPv4 address and rewrites 127.1 or 0x7f.0.0.1 as 127.0.0.1; the extension
		// compares page hosts in that form. Only the canonical dotted quad is accepted, so a stored entry always matches.
		if ip := net.ParseIP(a); ip == nil || ip.To4() == nil || ip.String() != a {
			return "", false
		}
	}
	return a, true
}

// endsInNumber reports whether the last label is all digits or a 0x hex number (WHATWG "ends in a number").
func endsInNumber(h string) bool {
	last := h[strings.LastIndexByte(h, '.')+1:]
	if strings.HasPrefix(last, "0x") {
		last = last[2:]
		return strings.Trim(last, "0123456789abcdef") == ""
	}
	return last != "" && strings.Trim(last, "0123456789") == ""
}

// ipv6String serialises an IPv6 address as WHATWG (and so the extension's URL parser) does: lower-case hex pieces
// without leading zeros, the first longest run of two or more zero pieces written as "::". Unlike net.IP.String it
// never writes a dotted IPv4 tail (::ffff:1.2.3.4 is ::ffff:102:304).
func ipv6String(ip net.IP) string {
	var p [8]uint16
	for i := range p {
		p[i] = uint16(ip[2*i])<<8 | uint16(ip[2*i+1])
	}
	start, best := -1, 1
	for i := 0; i < 8; {
		if p[i] != 0 {
			i++
			continue
		}
		j := i
		for j < 8 && p[j] == 0 {
			j++
		}
		if j-i > best {
			start, best = i, j-i
		}
		i = j
	}
	var b strings.Builder
	for i := 0; i < 8; i++ {
		if i == start {
			b.WriteString("::")
			i += best - 1
			continue
		}
		if i > 0 && i != start+best {
			b.WriteByte(':')
		}
		fmt.Fprintf(&b, "%x", p[i])
	}
	return b.String()
}

// settingsPatch is a decoded SettingsUpdate: nil means the field was absent and keeps its value.
type settingsPatch struct {
	FullURLLookup, AutoHint *bool
	SkipDomains             []string // normalised and de-duplicated; nil = absent, empty = clear the list
}

// parseSettingsUpdate decodes a SettingsUpdate body. Only the fields present change (partial update); a present
// field that is null or of the wrong type is 400, like any other schema violation. Unknown fields are ignored.
// skip_domains is replaced as a whole: every entry is normalised, duplicates after normalisation are removed (the
// first one keeps its place).
func parseSettingsUpdate(raw []byte) (settingsPatch, *yterr.Error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return settingsPatch{}, badJSON()
	}
	var p settingsPatch
	var fields []yterr.FieldError
	boolField := func(name string) *bool {
		v, ok := m[name]
		if !ok {
			return nil
		}
		var b *bool
		if err := json.Unmarshal(v, &b); err != nil || b == nil {
			fields = append(fields, yterr.FieldError{Field: name, Rule: "type", Message: "必须是 true 或 false"})
			return nil
		}
		return b
	}
	p.FullURLLookup = boolField("full_url_lookup")
	p.AutoHint = boolField("auto_hint")
	if v, ok := m["skip_domains"]; ok {
		var list *[]string
		switch err := json.Unmarshal(v, &list); {
		case err != nil || list == nil:
			fields = append(fields, yterr.FieldError{Field: "skip_domains", Rule: "type", Message: "必须是域名列表"})
		case len(*list) > skipDomainsMax:
			fields = append(fields, yterr.FieldError{Field: "skip_domains", Rule: "max_items", Message: msgSkipTooMany})
		default:
			p.SkipDomains = make([]string, 0, len(*list))
			seen := make(map[string]bool, len(*list))
			for i, d := range *list {
				n, ok := "", false
				if utf8.RuneCountInString(d) <= skipDomainMaxLen {
					n, ok = normalizeSkipDomain(d)
				}
				if !ok {
					fields = append(fields, yterr.FieldError{Field: fmt.Sprintf("skip_domains[%d]", i), Rule: "domain", Message: msgSkipInvalid})
					continue
				}
				if !seen[n] {
					seen[n] = true
					p.SkipDomains = append(p.SkipDomains, n)
				}
			}
		}
	}
	if len(fields) > 0 {
		return settingsPatch{}, yterr.Validation(msgSettingsBody, fields...)
	}
	return p, nil
}

// Settings returns the caller's settings; a user who never saved any gets the table defaults. No row is written.
func (s *Service) Settings(ctx context.Context, userID string) (oapi.Settings, error) {
	var (
		out           oapi.Settings
		fullURL, hint *bool
		skip          []string
	)
	err := s.Pool.QueryRow(ctx, `
		SELECT u.is_reviewer, u.is_arbitrator, s.full_url_lookup, s.auto_hint, s.skip_domains
		FROM users u LEFT JOIN user_settings s ON s.user_id = u.id
		WHERE u.id = $1`, userID).Scan(&out.IsReviewer, &out.IsArbitrator, &fullURL, &hint, &skip)
	if errors.Is(err, pgx.ErrNoRows) {
		return oapi.Settings{}, yterr.ErrUnauthenticated
	}
	if err != nil {
		return oapi.Settings{}, fmt.Errorf("settings %s: %w", userID, err)
	}
	out.FullUrlLookup, out.AutoHint, out.SkipDomains = defaultFullURLLookup, defaultAutoHint, []string{}
	if fullURL != nil { // a row exists: its columns are NOT NULL
		out.FullUrlLookup, out.AutoHint = *fullURL, *hint
		if skip != nil {
			out.SkipDomains = skip
		}
	}
	return out, nil
}

// UpdateSettings applies p to the caller's settings and returns the result. Two statements on the pool, no
// transaction: the first creates the row with the table defaults when it is missing (a no-op otherwise), the second
// changes only the fields present in p under the row lock, so two concurrent updates of different fields both survive.
// If the second fails, the first has left at most a row of defaults, which reads the same as no row. An update with
// no field is a read: it writes nothing (updated_at is kept by trigger trg_user_settings_touch on every UPDATE).
func (s *Service) UpdateSettings(ctx context.Context, userID string, p settingsPatch) (oapi.Settings, error) {
	if p.FullURLLookup == nil && p.AutoHint == nil && p.SkipDomains == nil {
		return s.Settings(ctx, userID)
	}
	// created_at and updated_at come from the database (column defaults, then the trigger), one clock for both.
	if _, err := s.Pool.Exec(ctx, `
		INSERT INTO user_settings (id, user_id) VALUES ($1, $2)
		ON CONFLICT (user_id) DO NOTHING`, ids.NewULID(), userID); err != nil {
		if pe := (*pgconn.PgError)(nil); errors.As(err, &pe) && pe.Code == "23503" { // the user row is gone
			return oapi.Settings{}, yterr.ErrUnauthenticated
		}
		return oapi.Settings{}, fmt.Errorf("settings row %s: %w", userID, err)
	}
	var out oapi.Settings
	err := s.Pool.QueryRow(ctx, `
		WITH s AS (
			UPDATE user_settings SET
				full_url_lookup = COALESCE($2, full_url_lookup),
				auto_hint       = COALESCE($3, auto_hint),
				skip_domains    = COALESCE($4::text[], skip_domains)
			WHERE user_id = $1
			RETURNING user_id, full_url_lookup, auto_hint, skip_domains)
		SELECT u.is_reviewer, u.is_arbitrator, s.full_url_lookup, s.auto_hint, s.skip_domains
		FROM s JOIN users u ON u.id = s.user_id`,
		userID, p.FullURLLookup, p.AutoHint, p.SkipDomains,
	).Scan(&out.IsReviewer, &out.IsArbitrator, &out.FullUrlLookup, &out.AutoHint, &out.SkipDomains)
	if err != nil {
		return oapi.Settings{}, fmt.Errorf("update settings %s: %w", userID, err)
	}
	if out.SkipDomains == nil {
		out.SkipDomains = []string{}
	}
	return out, nil
}
