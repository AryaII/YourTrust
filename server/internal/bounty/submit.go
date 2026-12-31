package bounty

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

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// ParamMaxSubmissions is the B5 limit on submissions per bounty (db/migrations/0002_seed_config.up.sql).
const ParamMaxSubmissions = "bounty.max_submissions"

// EventSubmitted is the domain event of B5; the ai-task-dispatcher turns it into ai.precheck_requested
// (events/topics.yaml).
const EventSubmitted = "bounty.submitted"

// Limits of SubmitRequest (api/openapi.yaml SubmissionEvidence, PRD 13.2 and 13.4).
const (
	maxEvidenceItems = 10
	maxEvidenceBody  = 1000
	maxSourceURL     = 2048
	maxMaterialKeys  = 5
	maxMaterialKey   = 512
	maxSubmitNote    = 1000
)

// SubmitConfig is the snapshot of config_params that one submission uses.
type SubmitConfig struct {
	maxSubmissions int64
}

// SubmitConfig reads the parameters of B5. Call it BEFORE opening the transaction (AGENTS.md §8).
func (s *Service) SubmitConfig(ctx context.Context) (SubmitConfig, error) {
	n, err := s.Params.Int(ctx, ParamMaxSubmissions)
	if err != nil {
		return SubmitConfig{}, err
	}
	return SubmitConfig{maxSubmissions: n}, nil
}

// SubmitInput is a validated submitBountyEvidence request. Evidence is what bounty_submissions.evidence_refs stores.
type SubmitInput struct {
	Evidence []oapi.SubmissionEvidence
	Note     *string
}

// submittedPayload is the bounty.submitted payload (additionalProperties: false).
type submittedPayload struct {
	BountyID     string `json:"bounty_id"`
	SubmissionID string `json:"submission_id"`
	Seq          int16  `json:"seq"`
}

// ParseSubmit validates the raw submitBountyEvidence body (E52 and the schema rules of SubmitRequest). Every failing
// field is reported in details.fields (field names as JSON paths, e.g. evidence[2].source_url); the message is the
// first failure's.
func ParseSubmit(body []byte) (SubmitInput, error) {
	obj, ok := jsonx.Object(body)
	if !ok {
		return SubmitInput{}, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	var in SubmitInput
	var fields []yterr.FieldError
	bad := func(field, rule, msg string) {
		fields = append(fields, yterr.FieldError{Field: field, Rule: rule, Message: msg})
	}

	var items []json.RawMessage
	if raw, present := obj["evidence"]; !present || json.Unmarshal(raw, &items) != nil || items == nil {
		bad("evidence", "required", "请至少提交 1 条证据")
	} else if len(items) < 1 || len(items) > maxEvidenceItems { // E52: more than 10
		bad("evidence", "count", fmt.Sprintf("每次提交 1 到 %d 条证据", maxEvidenceItems))
	} else {
		for i, raw := range items {
			ev, fe := parseEvidenceItem(fmt.Sprintf("evidence[%d]", i), raw)
			fields = append(fields, fe...)
			in.Evidence = append(in.Evidence, ev)
		}
	}

	if raw, present := obj["note"]; present && string(raw) != "null" {
		if v, ok := jsonx.String(raw); !ok || utf8.RuneCountInString(strings.TrimSpace(v)) > maxSubmitNote {
			bad("note", "length", fmt.Sprintf("补充说明最长 %d 字", maxSubmitNote))
		} else if v = strings.TrimSpace(v); hasControl(v) {
			bad("note", "charset", "补充说明不能包含控制字符")
		} else if v != "" {
			in.Note = &v
		}
	}

	if len(fields) > 0 {
		return SubmitInput{}, yterr.Validation(fields[0].Message, fields...)
	}
	return in, nil
}

// parseEvidenceItem validates one SubmissionEvidence (FR-CL-5 rules, PRD 13.2): stance support or refute; body 1 to
// 1000 characters after trimming; source_url http(s) with a host, at most 2048; at most 5 material keys; and at
// least one of source_url and material_keys (E52).
func parseEvidenceItem(path string, raw json.RawMessage) (oapi.SubmissionEvidence, []yterr.FieldError) {
	var fields []yterr.FieldError
	bad := func(field, rule, msg string) {
		fields = append(fields, yterr.FieldError{Field: path + field, Rule: rule, Message: msg})
	}
	obj, ok := jsonx.Object(raw)
	if !ok {
		bad("", "object", "每条证据须为一个对象")
		return oapi.SubmissionEvidence{}, fields
	}
	var ev oapi.SubmissionEvidence

	if v, ok := jsonx.String(obj["stance"]); !ok || (v != string(oapi.Support) && v != string(oapi.Refute)) {
		bad(".stance", "enum", "请选择证据立场：支持或反驳")
	} else {
		ev.Stance = oapi.SubmissionEvidenceStance(v)
	}

	bodyMsg := fmt.Sprintf("证据说明须为 1 到 %d 个字", maxEvidenceBody)
	if v, ok := jsonx.String(obj["body"]); !ok {
		bad(".body", "length", bodyMsg)
	} else if v = strings.TrimSpace(v); v == "" || utf8.RuneCountInString(v) > maxEvidenceBody {
		bad(".body", "length", bodyMsg)
	} else if hasControl(v) {
		bad(".body", "charset", "证据说明不能包含控制字符")
	} else {
		ev.Body = v
	}

	hasSource := false
	if r, present := obj["source_url"]; present && string(r) != "null" {
		if v, ok := jsonx.String(r); !ok || !validSourceURL(v) {
			bad(".source_url", "url", "来源链接须以 http:// 或 https:// 开头，最长 2048 个字符")
		} else {
			ev.SourceUrl = &v
			hasSource = true
		}
	}

	hasMaterial := false
	if r, present := obj["material_keys"]; present && string(r) != "null" {
		var keys []json.RawMessage
		if json.Unmarshal(r, &keys) != nil || len(keys) > maxMaterialKeys {
			bad(".material_keys", "count", fmt.Sprintf("每条证据最多 %d 个材料", maxMaterialKeys))
		} else {
			out := make([]string, 0, len(keys))
			okAll := true
			for _, k := range keys {
				v, ok := jsonx.String(k)
				if !ok || !validMaterialKey(v) {
					okAll = false
					break
				}
				out = append(out, v)
			}
			switch {
			case !okAll:
				bad(".material_keys", "material_key", "材料标识无效，请重新上传")
			case len(out) > 0:
				ev.MaterialKeys = &out
				hasMaterial = true
			}
		}
	}

	// E52: neither a source nor a material. Reported only when the two fields themselves are well formed, so a bad
	// URL is not reported twice.
	if !hasSource && !hasMaterial && !hasField(fields, path+".source_url") && !hasField(fields, path+".material_keys") {
		bad(".source_url", "source_required", "请附上来源链接或上传材料")
	}
	return ev, fields
}

func hasField(fields []yterr.FieldError, name string) bool {
	for _, f := range fields {
		if f.Field == name {
			return true
		}
	}
	return false
}

// validSourceURL: the schema pattern ^https?:// (case-sensitive, as the pattern is), at most 2048 characters, no
// whitespace or control characters, and a host.
func validSourceURL(v string) bool {
	if len(v) > maxSourceURL || !(strings.HasPrefix(v, "http://") || strings.HasPrefix(v, "https://")) {
		return false
	}
	if !utf8.ValidString(v) {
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

// validMaterialKey: an object key returned by presignUpload. The object itself is not verified here
// (docs/contract-issues.md CI-A-004): the key must be non-empty printable ASCII without spaces or "..".
func validMaterialKey(v string) bool {
	if v == "" || len(v) > maxMaterialKey || strings.Contains(v, "..") {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] <= ' ' || v[i] >= 0x7f {
			return false
		}
	}
	return true
}

// storedEvidence is one item of bounty_submissions.evidence_refs: the SubmissionEvidence as ParseSubmit validated it
// (materials never stored), plus what the object store said about each of its material keys, in material_keys order.
// getBounty turns MaterialMeta into SubmissionEvidence.materials with fresh download links (CI-C-005 (1)). Items
// stored before MaterialMeta existed have material_keys without it; they are shown without materials.
type storedEvidence struct {
	oapi.SubmissionEvidence
	MaterialMeta []storedMaterial `json:"material_meta,omitempty"`
}

// storedMaterial is a verified material of a submission. ID is MaterialRef.id; there is no materials table for
// bounty submissions, so it is minted here once and kept in evidence_refs.
type storedMaterial struct {
	ID   string `json:"id"`
	Mime string `json:"mime"`
	Size int64  `json:"size_bytes"`
}

// verifyMaterials asks the object store about the material keys of every item (Materials.Verify, as the caller) and
// returns the items to store. A refused key → 400 VALIDATION_FAILED on evidence[i].material_keys.
func (s *Service) verifyMaterials(ctx context.Context, callerID string, evidence []oapi.SubmissionEvidence) ([]storedEvidence, error) {
	out := make([]storedEvidence, len(evidence))
	for i, ev := range evidence {
		ev.Materials = nil
		out[i].SubmissionEvidence = ev
		if ev.MaterialKeys == nil || len(*ev.MaterialKeys) == 0 {
			continue
		}
		mats, err := s.Materials.Verify(ctx, callerID, *ev.MaterialKeys)
		if err != nil {
			if errors.Is(err, ErrMaterialsUnavailable) {
				// the client sees only a 400; keep the store's cause for the operator (no keys, no bodies)
				s.warn(ctx, "bounty materials: object store unavailable", "err", err.Error())
			}
			return nil, materialError(i, err)
		}
		if len(mats) != len(*ev.MaterialKeys) {
			return nil, fmt.Errorf("verify materials of item %d: %d keys, %d results", i, len(*ev.MaterialKeys), len(mats))
		}
		for _, m := range mats {
			out[i].MaterialMeta = append(out[i].MaterialMeta, storedMaterial{ID: ids.NewULID(), Mime: m.Mime, Size: m.Size})
		}
	}
	return out, nil
}

// materialError maps a Materials.Verify error of item i to the client's answer (same texts as claim evidence).
func materialError(i int, err error) error {
	field := fmt.Sprintf("evidence[%d].material_keys", i)
	switch {
	case errors.Is(err, ErrMaterialsUnavailable):
		return yterr.Validation("暂时不能上传材料，请填写来源链接",
			yterr.FieldError{Field: field, Rule: "unavailable", Message: "暂时不能上传材料，请填写来源链接"})
	case errors.Is(err, ErrMaterialInvalid):
		return yterr.Validation("材料无效或已过期，请重新上传",
			yterr.FieldError{Field: field, Rule: "material_key", Message: "材料无效或已过期，请重新上传"})
	}
	return fmt.Errorf("verify materials of item %d: %w", i, err)
}

// submitAllowed is steps 2–5 of Submit on row b. A refused transition is counted (refuse).
func submitAllowed(b bountydb.Bounty, cfg SubmitConfig, callerID string, now time.Time) error {
	if r := submitCheck(b, cfg, callerID, now); r != nil {
		return r.decide()
	}
	return nil
}

// submitCheck is steps 2–5 without counting anything: the refusal is counted only when decide is called.
func submitCheck(b bountydb.Bounty, cfg SubmitConfig, callerID string, now time.Time) *earlyRefusal {
	switch {
	case b.TakerID == nil || *b.TakerID != callerID:
		return &earlyRefusal{err: yterr.ErrForbidden}
	case Status(b.Status) != StatusInProgress:
		return &earlyRefusal{err: yterr.ErrIllegalState, from: Status(b.Status), transition: true}
	case now.After(b.Deadline): // B5: now ≤ deadline (both ends inclusive)
		return &earlyRefusal{err: errDeadlinePassed}
	case int64(b.SubmissionCount) >= cfg.maxSubmissions:
		return &earlyRefusal{err: yterr.ErrIllegalState, from: Status(b.Status), transition: true}
	}
	return nil
}

// earlyRefusal is a refusal of PrepareSubmit, found before the idempotency run. The handler lets idempotency.Run
// decide it (decideRefusal): a retry that raced its own first request is then replayed, or gets 409
// REQUEST_IN_PROGRESS, as before CI-B-032, instead of a 409 that looks final; and a refused transition is counted in
// state_transition_failures_total only when Run really answers with it.
type earlyRefusal struct {
	err        error
	from       Status
	transition bool // a 409 ILLEGAL_STATE_TRANSITION of trigger submit
}

func (r *earlyRefusal) Error() string { return r.err.Error() }
func (r *earlyRefusal) Unwrap() error { return r.err }

// decide returns the error to answer with, counting a refused transition.
func (r *earlyRefusal) decide() error {
	if r.transition {
		return refuse(r.from, TrigSubmit, r.err)
	}
	return r.err
}

// decideRefusal turns an error of PrepareSubmit into the answer, inside idempotency.Run (see earlyRefusal).
func decideRefusal(err error) error {
	var r *earlyRefusal
	if errors.As(err, &r) {
		return r.decide()
	}
	return err
}

// PreparedSubmit is a submission whose material keys the object store has accepted: the evidence_refs to store
// (with MaterialMeta) and the note. Only PrepareSubmit makes one.
type PreparedSubmit struct {
	refs []byte
	note *string
}

// PrepareSubmit is the part of B5 that runs before any transaction opens (CI-B-032 (a)). q must be the pool, never a
// transaction: the object store may take up to its timeout per item, and no pool connection may be held meanwhile.
//
//  1. steps 1–5 of Submit on an unlocked pooled read, so 404, 403 and 409 keep their precedence over a refused
//     material and a refused request costs no object-store round trip;
//  2. the material keys of every item against the object store: a key that is not the caller's usable object → 400
//     VALIDATION_FAILED (E52), nothing written.
//
// in has been validated by ParseSubmit (E52). Submit checks steps 1–5 again under the row lock: the row may have
// moved while the store answered. A refusal of step 1 is an *earlyRefusal and is not counted here: the caller passes
// every error of PrepareSubmit through decideRefusal inside idempotency.Run.
func (s *Service) PrepareSubmit(ctx context.Context, q bountydb.DBTX, cfg SubmitConfig, callerID, bountyID string, in SubmitInput, now time.Time) (PreparedSubmit, error) {
	if !ids.ValidULID(bountyID) {
		return PreparedSubmit{}, yterr.ErrNotFound
	}
	peek, err := bountydb.New(q).GetBounty(ctx, bountyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return PreparedSubmit{}, yterr.ErrNotFound
	}
	if err != nil {
		return PreparedSubmit{}, fmt.Errorf("get bounty: %w", err)
	}
	if r := submitCheck(peek, cfg, callerID, now); r != nil {
		return PreparedSubmit{}, r // not counted yet: decideRefusal inside the idempotency run
	}
	stored, err := s.verifyMaterials(ctx, callerID, in.Evidence)
	if err != nil {
		return PreparedSubmit{}, err
	}
	refs, err := json.Marshal(stored)
	if err != nil {
		return PreparedSubmit{}, fmt.Errorf("evidence refs: %w", err)
	}
	return PreparedSubmit{refs: refs, note: in.Note}, nil
}

// Submit is B5 (FR-BT-4, E52, E53): the taker submits evidence that PrepareSubmit has checked. One transaction (the
// idempotency one), in this order:
//
//  1. lock the bounty row (unknown or malformed id → 404);
//  2. caller is not the taker (the poster, any other user, or nobody has taken it) → 403 FORBIDDEN;
//  3. status is not in_progress → 409 ILLEGAL_STATE_TRANSITION (a second submit waits on the row lock, then sees
//     ai_precheck);
//  4. now ≤ deadline by server time, else 409 BOUNTY_DEADLINE_PASSED (E53; the B6 scan refunds it);
//  5. submission_count < bounty.max_submissions, else 409 ILLEGAL_STATE_TRANSITION;
//  6. Apply: in_progress → ai_precheck, bounty_events row, bounty.status_changed outbox row (no posting);
//  7. bounty_submissions row with seq = submission_count + 1, submission_count + 1, bounty.submitted outbox row.
//
// No object-store call happens here. Every refusal returns before anything is written; an error after step 6 rolls
// back the whole transaction.
func (s *Service) Submit(ctx context.Context, tx pgx.Tx, cfg SubmitConfig, callerID, bountyID string, p PreparedSubmit, now time.Time) (oapi.BountyStatusResult, error) {
	if p.refs == nil {
		return oapi.BountyStatusResult{}, errors.New("submit: the submission was not prepared")
	}
	b, err := lockForTransition(ctx, tx, bountyID)
	if err != nil {
		return oapi.BountyStatusResult{}, err
	}
	if err := submitAllowed(b, cfg, callerID, now); err != nil {
		return oapi.BountyStatusResult{}, err
	}

	nb, _, err := s.submitLocked(ctx, tx, b, callerID, p.refs, p.note, now, Effects{})
	if err != nil {
		return oapi.BountyStatusResult{}, err
	}
	return oapi.BountyStatusResult{BountyId: nb.ID, Status: oapi.BountyStatusResultStatus(nb.Status), Version: int(nb.Version)}, nil
}

// submitLocked is steps 6 and 7 of Submit on the locked row b, whose guards (submitAllowed) the caller has checked:
// the B5 transition, the bounty_submissions row, submission_count + 1 and the bounty.submitted outbox row. The AI
// verifier path (verify.go) uses it too, so a submission of UTrust AI is written exactly like a human's.
func (s *Service) submitLocked(ctx context.Context, tx pgx.Tx, b bountydb.Bounty, takerID string, refs []byte, note *string,
	now time.Time, eff Effects) (bountydb.Bounty, bountydb.BountySubmission, error) {
	nb, err := s.ApplyWith(ctx, tx, b, TrigSubmit, &takerID, now, eff)
	if err != nil {
		return bountydb.Bounty{}, bountydb.BountySubmission{}, err
	}

	q := bountydb.New(tx)
	seq := b.SubmissionCount + 1
	sub, err := q.InsertSubmission(ctx, bountydb.InsertSubmissionParams{
		ID: ids.NewULID(), BountyID: b.ID, TakerID: takerID, Seq: seq, EvidenceRefs: refs, Note: note, Now: now,
	})
	if err != nil {
		return bountydb.Bounty{}, bountydb.BountySubmission{}, fmt.Errorf("insert submission: %w", err)
	}
	if n, err := q.SetSubmissionCount(ctx, bountydb.SetSubmissionCountParams{ID: b.ID, SubmissionCount: seq}); err != nil {
		return bountydb.Bounty{}, bountydb.BountySubmission{}, fmt.Errorf("submission count: %w", err)
	} else if n != 1 {
		return bountydb.Bounty{}, bountydb.BountySubmission{}, fmt.Errorf("submission count of %s: %d rows updated", b.ID, n)
	}
	if _, err := s.Out.Write(ctx, tx, outbox.Event{
		Topic: outbox.TopicBounty, EventType: EventSubmitted, AggregateType: AggregateType, AggregateID: b.ID,
		PartitionKey: b.ID, Payload: submittedPayload{BountyID: b.ID, SubmissionID: sub.ID, Seq: seq},
	}); err != nil {
		return bountydb.Bounty{}, bountydb.BountySubmission{}, fmt.Errorf("outbox %s: %w", EventSubmitted, err)
	}
	nb.SubmissionCount = seq
	return nb, sub, nil
}
