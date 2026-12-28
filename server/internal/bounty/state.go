package bounty

// The bounty state machine of docs/state-machines.md §1 as data. Every transition function looks its rule up here;
// anything not in the table is ILLEGAL_STATE_TRANSITION (409) and writes nothing.

// Status is bounties.status.
type Status string

// Bounty states (docs/state-machines.md §1).
const (
	StatusNone              Status = "" // before B1: the bounty does not exist yet
	StatusOpen              Status = "open"
	StatusInProgress        Status = "in_progress"
	StatusAIPrecheck        Status = "ai_precheck"
	StatusPendingAcceptance Status = "pending_acceptance"
	StatusRejected          Status = "rejected"
	StatusArbitrating       Status = "arbitrating"
	StatusCompleted         Status = "completed"
	StatusRefunded          Status = "refunded"
	StatusCancelled         Status = "cancelled"
)

// AllStatuses lists every stored state (StatusNone excluded).
var AllStatuses = []Status{
	StatusOpen, StatusInProgress, StatusAIPrecheck, StatusPendingAcceptance, StatusRejected, StatusArbitrating,
	StatusCompleted, StatusRefunded, StatusCancelled,
}

// Terminal reports whether s never transitions again (rule 5).
func (s Status) Terminal() bool {
	return s == StatusCompleted || s == StatusRefunded || s == StatusCancelled
}

// Trigger is what asks for a transition.
type Trigger string

// Triggers. Human actions and the timeout scans that replace them are separate triggers because the reason code and
// the actor differ; they share the same transition function (rule 3).
const (
	TrigPublish             Trigger = "publish"
	TrigTake                Trigger = "take"
	TrigDeadlinePassed      Trigger = "deadline_passed"
	TrigCancel              Trigger = "cancel"
	TrigSubmit              Trigger = "submit"
	TrigPrecheckFailed      Trigger = "precheck_failed"
	TrigPrecheckFailedFinal Trigger = "precheck_failed_final"
	TrigPrecheckPassed      Trigger = "precheck_passed"
	TrigPrecheckSkipped     Trigger = "precheck_skipped"
	TrigAccept              Trigger = "accept"
	TrigAutoAccept          Trigger = "auto_accept"
	TrigReject              Trigger = "reject"
	TrigAcceptResult        Trigger = "accept_result"
	TrigAutoAcceptResult    Trigger = "auto_accept_result"
	TrigRequestArbitration  Trigger = "request_arbitration"
	TrigArbitratedTaker     Trigger = "arbitrated_taker"
	TrigArbitratedPoster    Trigger = "arbitrated_poster"
	TrigMediated            Trigger = "mediated"
	TrigForceRefund         Trigger = "force_refund"
	TrigForceComplete       Trigger = "force_complete"
	// TrigAIFailed: the AI verifier could not deliver (B3b, from open or in_progress), or the pre-check returned the
	// AI's submission a third time (B8b, from ai_precheck, replacing B8). mode=ai only (FR-BT-11).
	TrigAIFailed Trigger = "ai_failed"
)

// AllTriggers lists every trigger.
var AllTriggers = []Trigger{
	TrigPublish, TrigTake, TrigDeadlinePassed, TrigCancel, TrigSubmit, TrigPrecheckFailed, TrigPrecheckFailedFinal,
	TrigPrecheckPassed, TrigPrecheckSkipped, TrigAccept, TrigAutoAccept, TrigReject, TrigAcceptResult,
	TrigAutoAcceptResult, TrigRequestArbitration, TrigArbitratedTaker, TrigArbitratedPoster, TrigMediated,
	TrigForceRefund, TrigForceComplete, TrigAIFailed,
}

// Actor is bounty_events.actor_type.
type Actor string

// Actors.
const (
	ActorUser   Actor = "user"
	ActorSystem Actor = "system"
	ActorAdmin  Actor = "admin"
)

// Posting names the ledger postings of docs/state-machines.md §7 that a transition makes.
type Posting string

// Postings.
const (
	PPublish    Posting = "P-PUBLISH"
	PSettle     Posting = "P-SETTLE"
	PRefund     Posting = "P-REFUND"
	PMediate    Posting = "P-MEDIATE"
	PRelease    Posting = "P-RELEASE"
	PCompensate Posting = "P-COMPENSATE"
)

// Rule is one row of the transition table.
type Rule struct {
	ID       string // B1 … B17
	From     Status
	Trigger  Trigger
	To       Status
	Reason   string // bounty_events.reason and the telemetry reason code
	Actor    Actor
	Postings []Posting
}

type ruleKey struct {
	from Status
	trig Trigger
}

var (
	refundRelease             = []Posting{PRefund, PRelease}
	nonTerminalButArbitrating = []Status{
		StatusOpen, StatusInProgress, StatusAIPrecheck, StatusPendingAcceptance, StatusRejected,
	}
)

// Rules is the transition table, in the order of docs/state-machines.md §1.
var Rules = func() []Rule {
	rs := []Rule{
		{"B1", StatusNone, TrigPublish, StatusOpen, "published", ActorUser, []Posting{PPublish}},
		{"B2", StatusOpen, TrigTake, StatusInProgress, "taken", ActorUser, nil},
		{"B3", StatusOpen, TrigDeadlinePassed, StatusRefunded, "no_taker", ActorSystem, refundRelease},
		// B3b and B8b (mode=ai, FR-BT-11): the contract names P-REFUND only. P-RELEASE is listed as on every refund
		// and builds nothing, because an AI bounty never holds anything (hold_state 'none', postingsFor).
		{"B3b", StatusOpen, TrigAIFailed, StatusRefunded, "ai_failed", ActorSystem, refundRelease},
		{"B3b", StatusInProgress, TrigAIFailed, StatusRefunded, "ai_failed", ActorSystem, refundRelease},
		{"B4", StatusOpen, TrigCancel, StatusCancelled, "cancelled", ActorUser, refundRelease},
		{"B5", StatusInProgress, TrigSubmit, StatusAIPrecheck, "submitted", ActorUser, nil},
		{"B6", StatusInProgress, TrigDeadlinePassed, StatusRefunded, "deadline_missed", ActorSystem, refundRelease},
		{"B7", StatusAIPrecheck, TrigPrecheckFailed, StatusInProgress, "precheck_failed", ActorSystem, nil},
		{"B8", StatusAIPrecheck, TrigPrecheckFailedFinal, StatusOpen, "reopened", ActorSystem, nil},
		{"B8b", StatusAIPrecheck, TrigAIFailed, StatusRefunded, "ai_failed", ActorSystem, refundRelease},
		{"B9", StatusAIPrecheck, TrigPrecheckPassed, StatusPendingAcceptance, "precheck_passed", ActorSystem, nil},
		{"B9b", StatusAIPrecheck, TrigPrecheckSkipped, StatusPendingAcceptance, "precheck_skipped", ActorSystem, nil},
		{"B10", StatusPendingAcceptance, TrigAccept, StatusCompleted, "accepted", ActorUser, []Posting{PSettle, PRelease}},
		{"B10", StatusPendingAcceptance, TrigAutoAccept, StatusCompleted, "auto_accepted", ActorSystem, []Posting{PSettle, PRelease}},
		{"B11", StatusPendingAcceptance, TrigReject, StatusRejected, "rejected", ActorUser, nil},
		{"B12", StatusRejected, TrigAcceptResult, StatusRefunded, "result_accepted", ActorUser, refundRelease},
		{"B12", StatusRejected, TrigAutoAcceptResult, StatusRefunded, "auto_result_accepted", ActorSystem, refundRelease},
		{"B13", StatusRejected, TrigRequestArbitration, StatusArbitrating, "arbitration_requested", ActorUser, nil},
		{"B14", StatusArbitrating, TrigArbitratedTaker, StatusCompleted, "arbitrated", ActorSystem, []Posting{PSettle, PCompensate}},
		{"B15", StatusArbitrating, TrigArbitratedPoster, StatusRefunded, "arbitrated", ActorSystem, refundRelease},
		{"B16", StatusArbitrating, TrigMediated, StatusCompleted, "mediated", ActorSystem, []Posting{PMediate, PRelease}},
	}
	for _, s := range nonTerminalButArbitrating {
		rs = append(rs,
			Rule{"B17", s, TrigForceRefund, StatusRefunded, "forced", ActorAdmin, refundRelease},
			Rule{"B17", s, TrigForceComplete, StatusCompleted, "forced", ActorAdmin, []Posting{PSettle, PRelease}},
		)
	}
	return rs
}()

var ruleIndex = func() map[ruleKey]Rule {
	m := make(map[ruleKey]Rule, len(Rules))
	for _, r := range Rules {
		m[ruleKey{r.From, r.Trigger}] = r
	}
	return m
}()

// Lookup returns the rule for trigger t in state from; ok is false for an illegal transition.
func Lookup(from Status, t Trigger) (Rule, bool) {
	r, ok := ruleIndex[ruleKey{from, t}]
	return r, ok
}
