package claim

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// Limits of spec 13.2 and api/openapi.yaml.
const (
	TitleMin        = 5   // characters (code points), as char_length counts them
	TitleMax        = 120 //
	QueryMax        = 100 // searchClaims q maxLength (the contract wins over the spec's suggested 50)
	MaxPageSize     = 50
	DefaultPageSize = 20
	MaxSearchDepth  = 10000 // page × page_size (conventions §5)
)

// Domains is the Domain enum of api/openapi.yaml (yt_domain).
var Domains = map[string]bool{
	"livelihood": true, "health": true, "technology": true, "finance": true, "education": true,
	"culture_sports": true, "politics": true, "rule_of_law": true, "other": true,
}

// vias is CreateClaimRequest.via, also claim.created payload.source.
var vias = map[string]bool{"plugin": true, "web": true, "bounty": true}

// TopicClaim is the topic of claim.created and claim.source_bound (events/topics.yaml).
const TopicClaim = "claim.events"

// Service holds the claim use cases.
type Service struct {
	Pool      *pgxpool.Pool // the claim page reads (readTx)
	Votes     Votes
	Params    *params.Reader
	Clock     clock.Clock
	Log       *slog.Logger
	Users     UserDirectory
	Out       outbox.Writer
	Search    Searcher
	Materials MaterialVerifier // createEvidence, listEvidences (FR-CL-5)
	Uploads   Uploader         // presignUpload; nil = no object store (503)
	Tips      Tips             // listEvidences: Evidence.tips_total (CI-A-016 (3)); nil = every total 0
	Reviews   ReviewEntry      // createEvidence: C1 after the commit (FR-RV-1); NoReviews when not wired
	Bounties  BountyChecker    // addFavourite of a bounty (FR-CL-7); NoBounties when not wired
	Redis     *goredis.Client  // the hot-list ZSET and the claim-page cache; nil = read PostgreSQL (E35)
	NS        ns.NS

	counters   cacheCounters     // claim-page cache hits, misses and loads (PageStats)
	pageFlight flight[pageEntry] // one PostgreSQL read per missed claim page at a time (cache.go)
}

// counts fills the activity counts of ClaimSummary lists (counts.go, CI-C-010 (2)(3)).
func (s *Service) counts() SummaryCounts {
	return SummaryCounts{Pool: s.Pool, Redis: s.Redis, NS: s.NS, Clock: s.Clock, Votes: s.Votes, Log: s.Log}
}

// warn logs a cache problem without ids of users or bodies; err may be nil.
func (s *Service) warn(ctx context.Context, msg string, err error) {
	if s.Log == nil {
		return
	}
	if err != nil {
		s.Log.WarnContext(ctx, msg, "err", err.Error())
		return
	}
	s.Log.WarnContext(ctx, msg)
}

// SearchConfig is read before any transaction opens (AGENTS.md §8: a params cache miss takes a pool connection).
type SearchConfig struct{ Threshold float64 }

// LoadSearchConfig reads config_params lookup.similarity_threshold.
func (s *Service) LoadSearchConfig(ctx context.Context) (SearchConfig, error) {
	var t float64
	if err := s.Params.JSON(ctx, "lookup.similarity_threshold", &t); err != nil {
		return SearchConfig{}, fmt.Errorf("config lookup.similarity_threshold: %w", err)
	}
	if t <= 0 || t > 1 {
		return SearchConfig{}, fmt.Errorf("config lookup.similarity_threshold out of (0, 1]: %v", t)
	}
	return SearchConfig{Threshold: t}, nil
}

// CreateConfig is read before the createClaim transaction opens.
type CreateConfig struct{ StripParams []string }

// LoadCreateConfig reads config_params lookup.strip_params (URL normalisation of source_url).
func (s *Service) LoadCreateConfig(ctx context.Context) (CreateConfig, error) {
	var strip []string
	if err := s.Params.JSON(ctx, "lookup.strip_params", &strip); err != nil {
		return CreateConfig{}, fmt.Errorf("config lookup.strip_params: %w", err)
	}
	if strip == nil {
		strip = []string{}
	}
	return CreateConfig{StripParams: strip}, nil
}

// hasControl reports control characters (U+0000 cannot be stored in text; the others have no place in a title).
func hasControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// CreateInput is a validated createClaim request.
type CreateInput struct {
	Title  string
	Domain string
	Source *lookup.NormalizedURL
	Via    string
}

// ParseCreate validates a createClaim body (spec 13.2, CreateClaimRequest).
func ParseCreate(cfg CreateConfig, body []byte) (CreateInput, error) {
	obj, ok := jsonx.Object(body)
	if !ok {
		return CreateInput{}, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	var in CreateInput
	var fields []yterr.FieldError
	bad := func(field, rule, msg string) {
		fields = append(fields, yterr.FieldError{Field: field, Rule: rule, Message: msg})
	}

	titleMsg := fmt.Sprintf("标题须为 %d 到 %d 个字", TitleMin, TitleMax)
	if v, ok := jsonx.String(obj["title"]); !ok {
		bad("title", "length", titleMsg)
	} else if v = strings.TrimSpace(v); utf8.RuneCountInString(v) < TitleMin || utf8.RuneCountInString(v) > TitleMax {
		bad("title", "length", titleMsg)
	} else if hasControl(v) {
		bad("title", "charset", "标题不能包含换行或控制字符")
	} else {
		in.Title = v
	}

	if v, ok := jsonx.String(obj["domain"]); !ok || !Domains[v] {
		bad("domain", "enum", "请选择领域")
	} else {
		in.Domain = v
	}

	if raw, present := obj["source_url"]; present && string(raw) != "null" {
		v, ok := jsonx.String(raw)
		if !ok {
			bad("source_url", "url", "请输入完整网址")
		} else if v = strings.TrimSpace(v); v != "" {
			n, err := lookup.NormalizeURL(v, cfg.StripParams)
			switch {
			case errors.Is(err, lookup.ErrTooLong) || utf8.RuneCountInString(v) > lookup.MaxURLLength:
				bad("source_url", "max_length", fmt.Sprintf("网址不能超过 %d 个字符", lookup.MaxURLLength))
			case err != nil:
				bad("source_url", "url", "请输入完整网址")
			default:
				in.Source = &n
			}
		}
	}

	in.Via = "web" // CI-B-001: via is optional, claim.created.source is required
	if raw, present := obj["via"]; present && string(raw) != "null" {
		if v, ok := jsonx.String(raw); !ok || !vias[v] {
			bad("via", "enum", "来源不正确")
		} else {
			in.Via = v
		}
	}

	if len(fields) > 0 {
		return CreateInput{}, yterr.Validation("说法内容不完整或不正确", fields...)
	}
	return in, nil
}

// claimCreated is the payload of claim.created (events/schemas/domain-events.v1.json).
type claimCreated struct {
	ClaimID   string `json:"claim_id"`
	CreatorID string `json:"creator_id"`
	Domain    string `json:"domain"`
	Source    string `json:"source"`
}

// sourceBound is the payload of claim.source_bound.
type sourceBound struct {
	ClaimID string `json:"claim_id"`
	URLHash string `json:"url_hash"`
	BoundBy string `json:"bound_by"`
}

// Create inserts the claim, its source binding (when source_url was given, bound_by = creator) and the outbox rows,
// all in tx. A similar title is not refused (E30: the client shows similar claims before submitting, through
// searchClaims; the user may still go on).
func (s *Service) Create(ctx context.Context, tx pgx.Tx, userID, kind string, in CreateInput, now time.Time) (oapi.ClaimDetail, error) {
	db := claimdb.New(tx)
	row, err := db.InsertClaim(ctx, claimdb.InsertClaimParams{ID: ids.NewULID(), Title: in.Title, Domain: in.Domain, CreatorID: userID, Now: now})
	if err != nil {
		return oapi.ClaimDetail{}, fmt.Errorf("insert claim: %w", err)
	}
	if _, err := s.Out.Write(ctx, tx, outbox.Event{
		Topic: TopicClaim, EventType: "claim.created", Version: 1, AggregateType: "claim", AggregateID: row.ID, PartitionKey: row.ID,
		Payload: claimCreated{ClaimID: row.ID, CreatorID: userID, Domain: in.Domain, Source: in.Via},
	}); err != nil {
		return oapi.ClaimDetail{}, fmt.Errorf("outbox claim.created: %w", err)
	}
	sources := 0
	if in.Source != nil {
		if _, err := db.InsertClaimSource(ctx, claimdb.InsertClaimSourceParams{
			ID: ids.NewULID(), ClaimID: row.ID, UrlHash: in.Source.URLHash, Url: in.Source.URL, BoundBy: userID, Now: now,
		}); err != nil {
			return oapi.ClaimDetail{}, fmt.Errorf("insert claim source: %w", err)
		}
		if _, err := s.Out.Write(ctx, tx, outbox.Event{
			Topic: TopicClaim, EventType: "claim.source_bound", Version: 1, AggregateType: "claim", AggregateID: row.ID, PartitionKey: row.ID,
			Payload: sourceBound{ClaimID: row.ID, URLHash: in.Source.URLHash, BoundBy: userID},
		}); err != nil {
			return oapi.ClaimDetail{}, fmt.Errorf("outbox claim.source_bound: %w", err)
		}
		sources = 1
	}
	nick, err := s.Users.Nickname(ctx, tx, userID)
	if err != nil {
		return oapi.ClaimDetail{}, fmt.Errorf("creator nickname: %w", err)
	}
	// dislike_count, dislike (CI-O-002) and partly_credible_count (CI-O-003) are always sent, as vote.Reader does
	noDislikes, noPartly, notDisliked := 0, 0, false
	claim := summary(row)
	// a new claim: its own binding at most, no vote, comment or evidence yet (creating is not participation)
	summaryCounts{Sources: sources}.apply(&claim)
	d := oapi.ClaimDetail{
		Claim: claim, SourcesCount: &sources,
		Stats:   &oapi.ClaimStats{DislikeCount: &noDislikes, PartlyCredibleCount: &noPartly}, // the creator sees their own claim's stats (CI-B-004 (7)); none yet
		MyVotes: &oapi.MyVotes{Like: false, Dislike: &notDisliked},                           // logged in, nothing cast yet
	}
	actions := AllowedActions(Viewer{LoggedIn: true, UserID: userID, Kind: kind}, false) // passed RequireActive: not banned
	d.AllowedActions = &actions
	d.Creator.Id, d.Creator.Nickname = userID, nick
	return d, nil
}
