package claim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	platformdb "github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// Limits of createEvidence (CreateEvidenceRequest, PRD 13.2, the evidences and evidence_materials checks).
const (
	EvidenceBodyMax = 1000 // characters (char_length)
	SourceURLMax    = 2048 // characters
	MaterialsMax    = 5    // keys per evidence
	MaterialKeyMax  = 512  // bytes; the same shape rule as bounty submissions (CI-A-004 (4))
)

// EvidenceInput is a validated createEvidence body.
type EvidenceInput struct {
	Stance    string
	Body      string
	SourceURL *string
	Keys      []string // material keys, not yet verified against the object store
}

// ParseEvidence validates a createEvidence body (FR-CL-5). stance support | refute; body trimmed, 1–1000 characters,
// line breaks and tabs allowed, other control and bidi characters refused (as comments); source_url starts with
// http:// or https:// (the schema pattern), at most 2048 characters, has a host, no white space; at most 5 distinct
// material keys of printable ASCII. At least one of source_url and material_keys (E31, E52). The link is checked for
// shape only: it is never fetched, whether it still opens is the reviewers' call (E32). Every field error is listed.
func ParseEvidence(body []byte) (EvidenceInput, error) {
	obj, ok := jsonx.Object(body)
	if !ok {
		return EvidenceInput{}, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	var in EvidenceInput
	var fields []yterr.FieldError
	bad := func(field, rule, msg string) {
		fields = append(fields, yterr.FieldError{Field: field, Rule: rule, Message: msg})
	}

	if v, ok := jsonx.String(obj["stance"]); ok && (v == "support" || v == "refute") {
		in.Stance = v
	} else {
		bad("stance", "enum", "请选择证据立场：支持或反驳")
	}

	lenMsg := fmt.Sprintf("证据说明须为 1 到 %d 个字", EvidenceBodyMax)
	if v, ok := jsonx.String(obj["body"]); !ok {
		bad("body", "length", lenMsg)
	} else if v = strings.TrimSpace(strings.ReplaceAll(v, "\r\n", "\n")); utf8.RuneCountInString(v) < 1 ||
		utf8.RuneCountInString(v) > EvidenceBodyMax || !hasVisible(v) {
		bad("body", "length", lenMsg)
	} else if hasTextControl(v) {
		bad("body", "charset", "证据说明不能包含控制字符")
	} else {
		in.Body = v
	}

	sourceBad := false
	if raw, present := obj["source_url"]; present && string(raw) != "null" {
		if v, ok := jsonx.String(raw); ok && validEvidenceURL(v) {
			in.SourceURL = &v
		} else {
			sourceBad = true
			bad("source_url", "url", fmt.Sprintf("来源链接须以 http:// 或 https:// 开头，最长 %d 个字符", SourceURLMax))
		}
	}

	keysBad := false
	if raw, present := obj["material_keys"]; present && string(raw) != "null" {
		keys, msg := parseMaterialKeys(raw)
		if msg != "" {
			keysBad = true
			bad("material_keys", "material_key", msg)
		} else {
			in.Keys = keys
		}
	}

	// E31 / E52: neither a source nor a material. Only when both fields are well formed, so one mistake is not
	// reported twice.
	if in.SourceURL == nil && len(in.Keys) == 0 && !sourceBad && !keysBad {
		bad("source_url", "source_required", "请附上来源链接或上传材料")
	}
	if len(fields) > 0 {
		return EvidenceInput{}, yterr.Validation(fields[0].Message, fields...)
	}
	return in, nil
}

// parseMaterialKeys returns the keys of a material_keys array, or a message for the field.
func parseMaterialKeys(raw json.RawMessage) ([]string, string) {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil, "材料标识无效，请重新上传"
	}
	if len(items) > MaterialsMax {
		return nil, fmt.Sprintf("每条证据最多 %d 个材料", MaterialsMax)
	}
	keys := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, it := range items {
		v, ok := jsonx.String(it)
		if !ok || !validMaterialKey(v) {
			return nil, "材料标识无效，请重新上传"
		}
		if seen[v] {
			return nil, "同一材料不能重复添加"
		}
		seen[v] = true
		keys = append(keys, v)
	}
	return keys, ""
}

// validMaterialKey: an object key returned by presignUpload: non-empty printable ASCII without spaces or "..", at
// most MaterialKeyMax bytes (the same shape as bounty submissions). The object is checked by MaterialVerifier.
func validMaterialKey(v string) bool {
	if v == "" || len(v) > MaterialKeyMax || strings.Contains(v, "..") {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] <= ' ' || v[i] >= 0x7f {
			return false
		}
	}
	return true
}

// validEvidenceURL: the schema pattern ^https?:// (case-sensitive, as the pattern is), at most SourceURLMax
// characters, no white space or control characters, valid UTF-8, and a host.
func validEvidenceURL(v string) bool {
	if !utf8.ValidString(v) || utf8.RuneCountInString(v) > SourceURLMax {
		return false
	}
	if !strings.HasPrefix(v, "http://") && !strings.HasPrefix(v, "https://") {
		return false
	}
	for _, r := range v {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	u, err := url.Parse(v)
	return err == nil && u.Host != ""
}

// hasTextControl reports control characters other than a line break or tab, and bidi controls (as comments).
func hasTextControl(s string) bool {
	for _, r := range s {
		if (unicode.IsControl(r) && r != '\n' && r != '\t') || isBidiControl(r) {
			return true
		}
	}
	return false
}

// MaterialError maps a MaterialVerifier error to the 400 of createEvidence (conventions §4: validation is 400; 422 is
// only IDEMPOTENCY_KEY_REUSED). Any other error is returned unchanged (500).
func MaterialError(err error) error {
	switch {
	case errors.Is(err, ErrMaterialsUnavailable):
		return yterr.Validation("暂时不能上传材料，请填写来源链接",
			yterr.FieldError{Field: "material_keys", Rule: "unavailable", Message: "暂时不能上传材料，请填写来源链接"})
	case errors.Is(err, ErrMaterialInvalid):
		return yterr.Validation("材料无效或已过期，请重新上传",
			yterr.FieldError{Field: "material_keys", Rule: "material_key", Message: "材料无效或已过期，请重新上传"})
	}
	return err
}

// constraintMaterialKey is the unique constraint of migration 0003 (CI-B-006 (5)).
const constraintMaterialKey = "uq_evidence_materials_object_key"

// errMaterialUsed: a second use of an uploaded object (400 on material_keys, not 500). Two requests racing for the same
// object both pass Verify; the unique constraint lets exactly one commit.
var errMaterialUsed = yterr.Validation("该材料已用于其他证据，请重新上传",
	yterr.FieldError{Field: "material_keys", Rule: "material_used", Message: "该材料已用于其他证据，请重新上传"})

// evidenceSubmitted is the payload of evidence.submitted (events/schemas/domain-events.v1.json). It carries neither
// the body nor the link (AGENTS.md §8: no evidence bodies in logs or events beyond the schema).
type evidenceSubmitted struct {
	EvidenceID string `json:"evidence_id"`
	ClaimID    string `json:"claim_id"`
	AuthorID   string `json:"author_id"`
	Stance     string `json:"stance"`
	SourceType string `json:"source_type"` // link | material | both
}

func sourceType(link bool, materials int) string {
	switch {
	case link && materials > 0:
		return "both"
	case link:
		return "link"
	}
	return "material"
}

type evidenceRow struct {
	ID, ClaimID, AuthorID, Stance, Body, Status string
	SourceURL                                   *string
	CreatedAt                                   time.Time
}

// evidence builds the response. tips is Σ tip points of the item (Service.Tips, CI-A-016 (3)); a new item has none.
func evidence(r evidenceRow, nick string, mats []oapi.MaterialRef, tips int64) oapi.Evidence {
	e := oapi.Evidence{
		Id: r.ID, ClaimId: r.ClaimID, Stance: oapi.EvidenceStance(r.Stance), Body: r.Body, SourceUrl: r.SourceURL,
		Materials: mats, Status: oapi.EvidenceStatus(r.Status), TipsTotal: int(tips), CreatedAt: r.CreatedAt.UTC(),
	}
	e.Author.Id, e.Author.Nickname = r.AuthorID, nick
	return e
}

// ResignMaterials returns a replayed createEvidence body with fresh download links: the stored body keeps the links
// of the first answer, which expire long before the idempotency key does (≥ 7 days). Evidence without materials is
// returned unchanged. It runs after the idempotency transaction, on one short pool read (no transaction is open).
func (s *Service) ResignMaterials(ctx context.Context, stored []byte) ([]byte, error) {
	var ev oapi.Evidence
	if err := json.Unmarshal(stored, &ev); err != nil {
		return nil, fmt.Errorf("replayed evidence: %w", err)
	}
	if len(ev.Materials) == 0 {
		return stored, nil
	}
	rows, err := claimdb.New(s.Pool).ListEvidenceMaterials(ctx, []string{ev.Id})
	if err != nil {
		return nil, fmt.Errorf("replayed evidence materials: %w", err)
	}
	refs := make([]oapi.MaterialRef, 0, len(rows))
	for _, m := range rows {
		ref, err := s.materialRef(ctx, m.ID, m.ObjectKey, m.Mime, m.SizeBytes)
		if err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	ev.Materials = refs
	return json.Marshal(ev)
}

func (s *Service) materialRef(ctx context.Context, id, key, mime string, size int64) (oapi.MaterialRef, error) {
	u, err := s.Materials.DownloadURL(ctx, key)
	if err != nil {
		return oapi.MaterialRef{}, fmt.Errorf("material download url: %w", err)
	}
	return oapi.MaterialRef{Id: id, Mime: mime, SizeBytes: int(size), DownloadUrl: u}, nil
}

// CreateEvidence stores userID's evidence on claimID in tx (FR-CL-5): the evidence row, one evidence_materials row
// per verified material (mats, from MaterialVerifier.Verify before the claim row is locked), and the evidence.submitted
// outbox row. The claims row is read FOR SHARE (Directory.Claim) as for comments: a concurrent fold waits for this
// commit; on a folded claim the author gets 409 CLAIM_FOLDED (E34), anyone else 404. Evidence and comments are
// separate tables, lists and events (FR-CL-5). The claims row is not updated (evidence_count is the minute job's,
// CI-B-004 (5)).
func (s *Service) CreateEvidence(ctx context.Context, tx pgx.Tx, claimID, userID string, in EvidenceInput, mats []Material, now time.Time) (oapi.Evidence, error) {
	if len(mats) != len(in.Keys) {
		return oapi.Evidence{}, fmt.Errorf("create evidence: %d materials for %d keys", len(mats), len(in.Keys))
	}
	c, err := Directory{}.Claim(ctx, tx, claimID)
	if errors.Is(err, ErrNotFound) {
		return oapi.Evidence{}, errNotFound
	}
	if err != nil {
		return oapi.Evidence{}, err
	}
	if c.Folded {
		if c.CreatorID != userID {
			return oapi.Evidence{}, errNotFound // a folded claim exists only for its author (CI-B-004 (3))
		}
		return oapi.Evidence{}, errClaimFolded
	}
	db := claimdb.New(tx)
	row, err := db.InsertEvidence(ctx, claimdb.InsertEvidenceParams{
		ID: ids.NewULID(), ClaimID: claimID, AuthorID: userID, Stance: in.Stance, Body: in.Body,
		SourceUrl: in.SourceURL, HasMaterial: len(mats) > 0, Now: now,
	})
	if err != nil {
		return oapi.Evidence{}, fmt.Errorf("insert evidence: %w", err)
	}
	refs := make([]oapi.MaterialRef, 0, len(mats))
	for _, m := range mats {
		id := ids.NewULID()
		if err := db.InsertEvidenceMaterial(ctx, claimdb.InsertEvidenceMaterialParams{
			ID: id, EvidenceID: row.ID, ObjectKey: m.Key, Mime: m.Mime, SizeBytes: m.Size, Now: now,
		}); err != nil {
			if platformdb.HasCode(err, platformdb.CodeUniqueViolation) && platformdb.ConstraintName(err) == constraintMaterialKey {
				return oapi.Evidence{}, errMaterialUsed // the object already backs an evidence item (CI-B-006 (5))
			}
			return oapi.Evidence{}, fmt.Errorf("insert evidence material: %w", err)
		}
		ref, err := s.materialRef(ctx, id, m.Key, m.Mime, m.Size)
		if err != nil {
			return oapi.Evidence{}, err
		}
		refs = append(refs, ref)
	}
	if _, err := s.Out.Write(ctx, tx, outbox.Event{
		Topic: TopicClaim, EventType: "evidence.submitted", Version: 1, AggregateType: "claim", AggregateID: claimID, PartitionKey: claimID,
		Payload: evidenceSubmitted{
			EvidenceID: row.ID, ClaimID: claimID, AuthorID: userID, Stance: row.Stance,
			SourceType: sourceType(row.SourceUrl != nil, len(mats)),
		},
	}); err != nil {
		return oapi.Evidence{}, fmt.Errorf("outbox evidence.submitted: %w", err)
	}
	nick, err := s.Users.Nickname(ctx, tx, userID)
	if err != nil {
		return oapi.Evidence{}, fmt.Errorf("author nickname: %w", err)
	}
	return evidence(evidenceRow{
		ID: row.ID, ClaimID: row.ClaimID, AuthorID: row.AuthorID, Stance: row.Stance, Body: row.Body, Status: row.Status,
		SourceURL: row.SourceUrl, CreatedAt: row.CreatedAt,
	}, nick, refs, 0), nil // a new item has no tips yet
}

// EvidenceList is one page of evidence and the number of active evidence items.
type EvidenceList struct {
	Items []oapi.Evidence
	Total int64
}

// Evidences lists the active evidence of claimID, newest first, for v (FR-CL-5), with each item's materials. Comments
// are a separate list. A folded claim's evidence is shown only to its author, like the claim (404 otherwise).
func (s *Service) Evidences(ctx context.Context, v Viewer, claimID string, q PageQuery) (EvidenceList, error) {
	var res EvidenceList
	if q.Page < 1 || q.PageSize < 1 || q.PageSize > MaxPageSize || q.Page*q.PageSize > MaxSearchDepth {
		return res, fmt.Errorf("evidences: page %d × %d out of range", q.Page, q.PageSize)
	}
	off, lim := int32((q.Page-1)*q.PageSize), int32(q.PageSize) //nolint:gosec // both <= MaxSearchDepth, checked above
	err := s.readTx(ctx, func(tx pgx.Tx) error {
		db := claimdb.New(tx)
		row, err := db.GetClaim(ctx, claimID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return fmt.Errorf("get claim: %w", err)
		}
		if !visible(v, row.Status, row.CreatorID) {
			return errNotFound
		}
		rows, err := db.ListActiveEvidences(ctx, claimdb.ListActiveEvidencesParams{ClaimID: claimID, Off: off, Lim: lim})
		if err != nil {
			return fmt.Errorf("list evidences: %w", err)
		}
		if res.Total, err = db.CountActiveEvidences(ctx, claimID); err != nil {
			return fmt.Errorf("count evidences: %w", err)
		}
		evIDs := make([]string, 0, len(rows))
		authors := make([]string, 0, len(rows))
		seen := map[string]bool{}
		for _, r := range rows {
			evIDs = append(evIDs, r.ID)
			if !seen[r.AuthorID] {
				seen[r.AuthorID] = true
				authors = append(authors, r.AuthorID)
			}
		}
		mats := map[string][]oapi.MaterialRef{}
		if len(evIDs) > 0 {
			mrows, err := db.ListEvidenceMaterials(ctx, evIDs)
			if err != nil {
				return fmt.Errorf("list evidence materials: %w", err)
			}
			for _, m := range mrows {
				ref, err := s.materialRef(ctx, m.ID, m.ObjectKey, m.Mime, m.SizeBytes)
				if err != nil {
					return err
				}
				mats[m.EvidenceID] = append(mats[m.EvidenceID], ref)
			}
		}
		nicks, err := s.Users.Nicknames(ctx, tx, authors)
		if err != nil {
			return err
		}
		totals, err := tips(s.Tips).Totals(ctx, tx, evIDs)
		if err != nil {
			return fmt.Errorf("tip totals: %w", err)
		}
		res.Items = make([]oapi.Evidence, 0, len(rows))
		for _, r := range rows {
			m := mats[r.ID]
			if m == nil {
				m = []oapi.MaterialRef{}
			}
			res.Items = append(res.Items, evidence(evidenceRow{
				ID: r.ID, ClaimID: r.ClaimID, AuthorID: r.AuthorID, Stance: r.Stance, Body: r.Body, Status: r.Status,
				SourceURL: r.SourceUrl, CreatedAt: r.CreatedAt,
			}, nicks[r.AuthorID], m, totals[r.ID]))
		}
		return nil
	})
	return res, err
}
