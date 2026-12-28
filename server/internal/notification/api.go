package notification

// api.go is the only part of this package other modules and cmd/ may use (make lint-deps).

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/notification/notificationdb"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

// Notification types (Notification.type, `<category>.<event>`, CI-C-016 (4)). The text of each is written by this
// module from its template (templates.go) when the row is made, never by the client.
const (
	TypeBountyStatus           = "bounty.status_changed"
	TypeClaimStatus            = "claim.status_changed"
	TypeReviewAssigned         = "review.assigned"
	TypeArbitrationAssigned    = "arbitration.assigned"
	TypeArbitrationStatement   = "arbitration.statement_requested" // the parties of a case; docs/contract-issues.md CI-B-028
	TypeModerationResult       = "moderation.result"
	TypeCertificationResult    = "certification.result"
	maxRequestedType           = 48 // notification.requested payload.type: ^[a-z_.]{1,48}$
	maxBodyRunes               = 200
	maxTitleInBodyRunes        = 40 // a claim title quoted in a body is cut to this length
	linkClaim, linkBounty      = "claim", "bounty"
	linkArbitration, linkPanel = "arbitration", "review"
	linkCertification          = "certification"
)

// Consumer groups (events/topics.yaml).
const (
	GroupClaims   = "notifier-claims"     // claim.events: review.panel_opened, claim.status_changed, review.arbitration_status_changed
	GroupBounties = "notifier-bounties"   // bounty.events: bounty.status_changed, arbitration.status_changed
	GroupWriter   = "notification-writer" // notify.events: notification.requested
)

// Topic and event of a notification request (events/topics.yaml notify.events): module review writes one for a
// replacement reviewer (CI-B-028 (4)); the writer group makes the text from its template.
const (
	TopicNotify    = "notify.events"
	EventRequested = "notification.requested"
)

// Request is the payload of notification.requested (events/schemas/domain-events.v1.json): the recipient, the type
// and the facts the template needs (never the text).
type Request struct {
	UserID  string `json:"user_id"`
	Type    string `json:"type"`
	Payload any    `json:"payload"`
}

// ReviewAssignedFacts is Request.Payload for TypeReviewAssigned: the panel the reviewer was drawn for and its claim.
type ReviewAssignedFacts struct {
	PanelID string `json:"panel_id"`
	ClaimID string `json:"claim_id"`
}

// EventsOf lists the event types each group makes notifications from; each must be among the group's events in
// events/topics.yaml (cmd/worker checks it). The group's other events are skipped.
func EventsOf(group string) []string {
	switch group {
	case GroupClaims:
		return []string{"review.panel_opened", "claim.status_changed", "review.arbitration_status_changed"}
	case GroupBounties:
		return []string{"bounty.status_changed", "arbitration.status_changed"}
	case GroupWriter:
		return []string{"notification.requested"}
	}
	return nil
}

// ErrUnknown is returned by Facts when the bounty or the claim an event names does not exist: the handler
// dead-letters the message (it can never succeed).
var ErrUnknown = errors.New("notification: unknown bounty or claim")

// BountyFacts is who a bounty notification goes to and what it names.
type BountyFacts struct {
	ClaimID  string
	PosterID string
	TakerID  string // "" when the bounty has no taker
}

// ClaimHead is a claim's title and creator.
type ClaimHead struct {
	Title     string
	CreatorID string
}

// Facts reads what a notification needs from other modules, on the caller's transaction (never a second pool
// connection, AGENTS.md §8), read-only and without a lock. cmd/internal/adapters implements it over module bounty's
// and module claim's exported functions.
type Facts interface {
	// Bounty returns the parties and the claim of bountyID; ErrUnknown when no bounty has that id. A bounty whose
	// poster the exports cannot give (no taker: bounty.ArbitrationPartiesOf needs one) is ErrNoParties.
	Bounty(ctx context.Context, tx pgx.Tx, bountyID string) (BountyFacts, error)
	// Claims returns the head of each id that names a claim; other ids are absent.
	Claims(ctx context.Context, tx pgx.Tx, claimIDs []string) (map[string]ClaimHead, error)
	// ReviewDissenter returns the dissenter of the review-dissent arbitration arbitrationID on claimID (the reviewer
	// of the panel the case was requested for), "" when no closed panel of the claim has that arbitration.
	ReviewDissenter(ctx context.Context, tx pgx.Tx, claimID, arbitrationID string) (string, error)
}

// ErrNoParties: the bounty exists, but who it concerns cannot be read through the exports (it has no taker; CI-B-028).
// The handler writes nothing for that event.
var ErrNoParties = errors.New("notification: bounty parties unavailable")

// Querier is what UnreadCount runs on: the pool, or the caller's transaction.
type Querier = notificationdb.DBTX

// UnreadCount is UserMe.unread_notifications (CI-C-016 (5)): the caller's rows with read_at NULL, an index-only scan
// of idx_notifications_user_read. Read-only, on q.
func UnreadCount(ctx context.Context, q Querier, userID string) (int64, error) {
	if !ids.ValidULID(userID) {
		return 0, nil
	}
	n, err := notificationdb.New(q).CountUnreadNotifications(ctx, userID)
	if err != nil {
		return 0, fmt.Errorf("unread notifications: %w", err)
	}
	return n, nil
}
