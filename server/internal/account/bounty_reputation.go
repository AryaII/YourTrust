package account

// bounty_reputation.go: the bounty_accepted rule of docs/state-machines.md §8 (+5 to the taker when a bounty is
// accepted, auto-accepted or won in arbitration), as the handler of a consumer of bounty.events.
//
// Not wired yet: events/topics.yaml has no consumer group for it (docs/contract-issues.md CI-B-016), and the
// bounty.status_changed payload names neither the taker nor the claim, which live in module bounty's tables. When the
// group exists, cmd/worker runs this handler with a BountyTakers built on bounty/api.go (CI-B-016 (2)).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/account/accountdb"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
)

// GroupReputationBounty is the consumer group proposed in CI-B-016 (not in events/topics.yaml yet).
const GroupReputationBounty = "reputation-bounty"

// RefTypeBounty is reputation_events.ref_type of the bounty_accepted rule; ref_id is the bounty id.
const RefTypeBounty = "bounty"

// bountyAcceptedReasons are the bounty.status_changed reasons into `completed` that mean "accepted" in §8: B10
// (accepted by the poster, auto-accepted after 48 h) and B14 (arbitration won by the taker). B16 (mediated) and B17
// (forced) also end in `completed` but are not an acceptance.
var bountyAcceptedReasons = map[string]bool{"accepted": true, "auto_accepted": true, "arbitrated": true}

// ErrBountyNotFound is returned by a BountyTakers for an unknown bounty id.
var ErrBountyNotFound = errors.New("bounty not found")

// BountyTakers reads, on the caller's transaction, who took a bounty and the domain of its claim (a yt_domain
// code). takerID is "" when the bounty has no taker.
type BountyTakers interface {
	AcceptedTaker(ctx context.Context, tx pgx.Tx, bountyID string) (takerID, domain string, err error)
}

// BountyAcceptedHandler grants bounty_accepted. One transaction holds the processed_events row of the event and the
// reputation change, and the change itself is keyed (taker, domain, bounty_accepted, bounty, bounty_id), so neither a
// redelivered event nor a second event about the same bounty counts twice.
type BountyAcceptedHandler struct {
	DB     db.Beginner
	Params IntParams
	Takers BountyTakers
	Clock  clock.Clock
	Group  string // "" = GroupReputationBounty
	Log    *slog.Logger
}

type bountyStatusEnvelope struct {
	EventID   string `json:"event_id"`
	EventType string `json:"event_type"`
	Payload   struct {
		BountyID string `json:"bounty_id"`
		ToStatus string `json:"to_status"`
		Reason   string `json:"reason"`
	} `json:"payload"`
}

// Handle implements kafka.Handler. Events other than an acceptance are skipped; a malformed event is permanent
// (dead-lettered); a database error is returned so the consumer retries.
func (h *BountyAcceptedHandler) Handle(ctx context.Context, r kafka.Record) error {
	var env bountyStatusEnvelope
	if err := json.Unmarshal(r.Value, &env); err != nil {
		return kafka.Permanent(errors.New("reputation-bounty: envelope is not JSON"))
	}
	if env.EventType != "bounty.status_changed" {
		return nil
	}
	if env.Payload.ToStatus != "completed" || !bountyAcceptedReasons[env.Payload.Reason] {
		return nil
	}
	eventID, err := uuid.Parse(env.EventID)
	if err != nil {
		return kafka.Permanent(fmt.Errorf("reputation-bounty: event_id %q is not a UUID", env.EventID))
	}
	if !ids.ValidULID(env.Payload.BountyID) {
		return kafka.Permanent(fmt.Errorf("reputation-bounty: bounty_id %q is not a ULID", env.Payload.BountyID))
	}
	steps, err := LoadSteps(ctx, h.Params) // before the transaction (AGENTS.md §8)
	if err != nil {
		return err
	}
	group := h.Group
	if group == "" {
		group = GroupReputationBounty
	}
	now := h.Clock.Now()
	var applied []AppliedReputation
	err = db.InTx(ctx, h.DB, func(tx pgx.Tx) error {
		q := accountdb.New(tx)
		n, err := q.MarkEventProcessed(ctx, accountdb.MarkEventProcessedParams{ConsumerGroup: group, EventID: eventID, Now: now})
		if err != nil {
			return fmt.Errorf("processed_events: %w", err)
		}
		if n == 0 {
			return nil // handled before
		}
		taker, domain, err := h.Takers.AcceptedTaker(ctx, tx, env.Payload.BountyID)
		if errors.Is(err, ErrBountyNotFound) {
			return kafka.Permanent(fmt.Errorf("reputation-bounty: %w: %s", err, env.Payload.BountyID))
		}
		if err != nil {
			return fmt.Errorf("bounty taker: %w", err)
		}
		if taker == "" {
			return kafka.Permanent(fmt.Errorf("reputation-bounty: completed bounty %s has no taker", env.Payload.BountyID))
		}
		applied, err = applyReputation(ctx, q, steps, now, []ReputationChange{{
			UserID: taker, Domain: domain, Reason: ReasonBountyAccepted, RefType: RefTypeBounty, RefID: env.Payload.BountyID,
		}})
		return err
	})
	if err != nil {
		return err
	}
	if h.Log != nil && len(applied) == 1 {
		h.Log.InfoContext(ctx, "reputation applied", "reason", ReasonBountyAccepted, "bounty_id", env.Payload.BountyID,
			"user_id", applied[0].UserID, "domain", applied[0].Domain, "applied", applied[0].Applied, "delta", applied[0].Delta)
	}
	return nil
}
