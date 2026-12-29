package notification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/notification/notificationdb"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
)

// The three consumer groups of events/topics.yaml that make notifications (FR-AC-5). Each message is handled on one
// transaction: the processed_events row of its group, the facts it needs (Facts, on the same transaction) and its
// notification rows, so a redelivered message writes nothing twice (at-least-once, events/README.md rule 2). A message
// that can never be written (bad JSON, an id that names nothing, a type without a template) is kafka.Permanent: it
// goes to <topic>.dlq. Events of a topic that make no notification are skipped without a processed_events row.

// Handler is one notifier; Group picks which events it reads.
type Handler struct {
	Group string
	DB    *pgxpool.Pool
	Facts Facts
	Clock clock.Clock
	Log   *slog.Logger
}

type envelope struct {
	EventID   string          `json:"event_id"`
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload"`
}

type panelOpened struct {
	PanelID     string   `json:"panel_id"`
	ClaimID     string   `json:"claim_id"`
	ReviewerIDs []string `json:"reviewer_ids"`
}

type claimStatus struct {
	ClaimID    string  `json:"claim_id"`
	FromStatus string  `json:"from_status"`
	ToStatus   string  `json:"to_status"`
	Verdict    *string `json:"verdict"`
}

type bountyStatus struct {
	BountyID string  `json:"bounty_id"`
	Reason   string  `json:"reason"`
	TakerID  *string `json:"taker_id"` // the taker when the event happened; null or absent when none (CI-B-028 (3))
}

type arbitrationStatus struct {
	ArbitrationID string   `json:"arbitration_id"`
	BountyID      string   `json:"bounty_id"`
	ToStatus      string   `json:"to_status"`
	ArbitratorIDs []string `json:"arbitrator_ids"`
}

type reviewArbitrationStatus struct {
	ArbitrationID string   `json:"arbitration_id"`
	ClaimID       string   `json:"claim_id"`
	ToStatus      string   `json:"to_status"`
	ArbitratorIDs []string `json:"arbitrator_ids"`
}

type requested struct {
	UserID  string          `json:"user_id"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

var requestedType = regexp.MustCompile(`^[a-z_.]{1,48}$`)

// Handle is a kafka.Handler.
func (h *Handler) Handle(ctx context.Context, r kafka.Record) error {
	var env envelope
	if err := json.Unmarshal(r.Value, &env); err != nil {
		return kafka.Permanent(fmt.Errorf("%s: envelope is not JSON", h.Group))
	}
	build, ok, err := h.plan(env)
	if err != nil || !ok {
		return err
	}
	eventID, err := uuid.Parse(env.EventID)
	if err != nil {
		return kafka.Permanent(fmt.Errorf("%s: event_id %q is not a UUID", h.Group, env.EventID))
	}
	now := h.Clock.Now()
	written := 0
	err = db.InTx(ctx, h.DB, func(tx pgx.Tx) error {
		q := notificationdb.New(tx)
		n, err := q.MarkEventProcessed(ctx, notificationdb.MarkEventProcessedParams{ConsumerGroup: h.Group, EventID: eventID, Now: now})
		if err != nil {
			return fmt.Errorf("processed_events: %w", err)
		}
		if n == 0 {
			return nil // handled before
		}
		notes, err := build(ctx, tx)
		if err != nil {
			return err
		}
		for _, nt := range notes {
			if err := insert(ctx, q, nt, now); err != nil {
				return err
			}
		}
		written = len(notes)
		return nil
	})
	if err != nil {
		return err
	}
	if h.Log != nil && written > 0 {
		h.Log.InfoContext(ctx, "notifications written", "group", h.Group, "event_type", env.EventType, "count", written)
	}
	return nil
}

type builder func(ctx context.Context, tx pgx.Tx) ([]note, error)

// plan decides from the envelope alone whether the event makes notifications in this group, and how; ok=false skips
// it (no processed_events row). A malformed payload of an event the group reads is Permanent.
func (h *Handler) plan(env envelope) (builder, bool, error) {
	bad := func(what string) (builder, bool, error) {
		return nil, false, kafka.Permanent(fmt.Errorf("%s: %s: %s", h.Group, env.EventType, what))
	}
	switch {
	case h.Group == GroupClaims && env.EventType == "review.panel_opened":
		var p panelOpened
		if json.Unmarshal(env.Payload, &p) != nil || !ids.ValidULID(p.PanelID) || !ids.ValidULID(p.ClaimID) || !allULIDs(p.ReviewerIDs) {
			return bad("bad payload")
		}
		return func(ctx context.Context, tx pgx.Tx) ([]note, error) {
			head, err := h.claim(ctx, tx, p.ClaimID)
			if err != nil {
				return nil, err
			}
			return reviewNotes(p.PanelID, p.ClaimID, head.Title, p.ReviewerIDs), nil
		}, true, nil
	case h.Group == GroupClaims && env.EventType == "claim.status_changed":
		var p claimStatus
		if json.Unmarshal(env.Payload, &p) != nil || !ids.ValidULID(p.ClaimID) {
			return bad("bad payload")
		}
		if _, ok := claimNote(p.ClaimID, p.FromStatus, p.ToStatus, p.Verdict, ClaimHead{CreatorID: "x"}); !ok {
			return nil, false, nil // a change nobody is told about
		}
		return func(ctx context.Context, tx pgx.Tx) ([]note, error) {
			head, err := h.claim(ctx, tx, p.ClaimID)
			if err != nil {
				return nil, err
			}
			n, ok := claimNote(p.ClaimID, p.FromStatus, p.ToStatus, p.Verdict, head)
			if !ok {
				return nil, nil
			}
			return []note{n}, nil
		}, true, nil
	case h.Group == GroupClaims && env.EventType == "review.arbitration_status_changed":
		var p reviewArbitrationStatus
		if json.Unmarshal(env.Payload, &p) != nil || !ids.ValidULID(p.ArbitrationID) || !ids.ValidULID(p.ClaimID) {
			return bad("bad payload")
		}
		if p.ToStatus != "awaiting_statements" {
			return nil, false, nil
		}
		if len(p.ArbitratorIDs) == 0 || !allULIDs(p.ArbitratorIDs) {
			return bad("awaiting_statements without arbitrator_ids")
		}
		return func(ctx context.Context, tx pgx.Tx) ([]note, error) {
			head, err := h.claim(ctx, tx, p.ClaimID)
			if err != nil {
				return nil, err
			}
			dissenter, err := h.Facts.ReviewDissenter(ctx, tx, p.ClaimID, p.ArbitrationID)
			if err != nil {
				return nil, err
			}
			if dissenter == "" && h.Log != nil { // a review case always has a panel and a dissenter: inconsistent data
				h.Log.WarnContext(ctx, "review arbitration without a dissenter; only the arbitrators are told",
					"arbitration_id", p.ArbitrationID, "claim_id", p.ClaimID)
			}
			return reviewArbitrationNotes(p.ArbitrationID, p.ClaimID, head.Title, p.ArbitratorIDs, dissenter), nil
		}, true, nil
	case h.Group == GroupBounties && env.EventType == "bounty.status_changed":
		var p bountyStatus
		if json.Unmarshal(env.Payload, &p) != nil || !ids.ValidULID(p.BountyID) || (p.TakerID != nil && !ids.ValidULID(*p.TakerID)) {
			return bad("bad payload")
		}
		if len(bountyTexts[p.Reason]) == 0 {
			return nil, false, nil
		}
		return func(ctx context.Context, tx pgx.Tx) ([]note, error) {
			f, title, err := h.bounty(ctx, tx, p.BountyID)
			if err != nil {
				return nil, err
			}
			f.TakerID = eventTaker(p.Reason, p.TakerID, f.TakerID)
			return bountyNotes(p.BountyID, p.Reason, title, f), nil
		}, true, nil
	case h.Group == GroupBounties && env.EventType == "arbitration.status_changed":
		var p arbitrationStatus
		if json.Unmarshal(env.Payload, &p) != nil || !ids.ValidULID(p.ArbitrationID) || !ids.ValidULID(p.BountyID) {
			return bad("bad payload")
		}
		if p.ToStatus != "awaiting_statements" {
			return nil, false, nil
		}
		if len(p.ArbitratorIDs) == 0 || !allULIDs(p.ArbitratorIDs) {
			return bad("awaiting_statements without arbitrator_ids")
		}
		return func(ctx context.Context, tx pgx.Tx) ([]note, error) {
			f, title, err := h.bounty(ctx, tx, p.BountyID)
			if err != nil {
				return nil, err
			}
			return arbitrationNotes(p.ArbitrationID, p.BountyID, title, p.ArbitratorIDs, f), nil
		}, true, nil
	case h.Group == GroupWriter && env.EventType == "notification.requested":
		var p requested
		if json.Unmarshal(env.Payload, &p) != nil || !ids.ValidULID(p.UserID) || !requestedType.MatchString(p.Type) {
			return bad("bad payload")
		}
		var facts Requested
		if len(p.Payload) > 0 && json.Unmarshal(p.Payload, &facts) != nil {
			return bad("payload.payload is not an object")
		}
		if p.Type == TypeReviewAssigned { // a replacement reviewer (CI-B-028 (4)): the text names the claim
			if !ids.ValidULID(facts.PanelID) || !ids.ValidULID(facts.ClaimID) {
				return bad("review.assigned without panel_id and claim_id")
			}
			return func(ctx context.Context, tx pgx.Tx) ([]note, error) {
				head, err := h.claim(ctx, tx, facts.ClaimID)
				if err != nil {
					return nil, err
				}
				return reviewNotes(facts.PanelID, facts.ClaimID, head.Title, []string{p.UserID}), nil
			}, true, nil
		}
		n, ok := requestedNote(p.UserID, p.Type, facts)
		if !ok {
			return bad("no template for type " + p.Type)
		}
		return func(context.Context, pgx.Tx) ([]note, error) { return []note{n}, nil }, true, nil
	}
	return nil, false, nil
}

func (h *Handler) claim(ctx context.Context, tx pgx.Tx, claimID string) (ClaimHead, error) {
	heads, err := h.Facts.Claims(ctx, tx, []string{claimID})
	if err != nil {
		return ClaimHead{}, err
	}
	head, ok := heads[claimID]
	if !ok {
		return ClaimHead{}, kafka.Permanent(fmt.Errorf("%s: %w: claim %s", h.Group, ErrUnknown, claimID))
	}
	return head, nil
}

// bounty reads the parties and the claim title of a bounty.
func (h *Handler) bounty(ctx context.Context, tx pgx.Tx, bountyID string) (BountyFacts, string, error) {
	f, err := h.Facts.Bounty(ctx, tx, bountyID)
	if errors.Is(err, ErrUnknown) {
		return BountyFacts{}, "", kafka.Permanent(fmt.Errorf("%s: %w: bounty %s", h.Group, err, bountyID))
	}
	if err != nil {
		return BountyFacts{}, "", err
	}
	head, err := h.claim(ctx, tx, f.ClaimID)
	if err != nil {
		return BountyFacts{}, "", err
	}
	return f, head.Title, nil
}

// eventTaker picks the taker a bounty.status_changed note goes to (CI-B-028 (3)): the event's taker_id when it carries
// one, since the bounty's taker at consume time may be a later one (B8 clears it, B2 sets the next). Without taker_id
// (null, or an event written before the field existed): nobody for a reason in takerFromEventOnly, whose taker can
// change before a late or replayed message is read; the current taker otherwise, as those reasons end in a state
// where the taker is fixed.
func eventTaker(reason string, fromEvent *string, current string) string {
	if fromEvent != nil {
		return *fromEvent
	}
	if takerFromEventOnly[reason] {
		return ""
	}
	return current
}

func allULIDs(xs []string) bool {
	for _, x := range xs {
		if !ids.ValidULID(x) {
			return false
		}
	}
	return true
}
