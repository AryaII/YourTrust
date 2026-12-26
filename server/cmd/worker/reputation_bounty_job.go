package main

// Agent B: the reputation-bounty consumer group of events/topics.yaml (docs/state-machines.md §8 bounty_accepted,
// CI-B-016): +5 domain reputation for the taker when a bounty is accepted, auto-accepted or won in arbitration.
// Registered from init; main.go is not edited.

import (
	"context"

	"github.com/AryaII/yourtrust/server/cmd/internal/adapters"
	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

func init() {
	register(Job{Name: account.GroupReputationBounty, Run: runReputationBounty})
}

// newReputationBountyHandler is the production handler: the taker and domain come from adapters.BountyTakers.
func newReputationBountyHandler(d Deps, clk clock.Clock) *account.BountyAcceptedHandler {
	return &account.BountyAcceptedHandler{DB: d.Pool, Params: params.New(d.Pool, clk), Takers: adapters.BountyTakers{},
		Clock: clk, Log: d.Log.With("job", account.GroupReputationBounty)}
}

// runReputationBounty consumes bounty.events as group reputation-bounty. The handler keeps processed_events and the
// reputation change in one transaction; failures retry and then go to bounty.events.dlq (Deps.DLQ).
func runReputationBounty(ctx context.Context, d Deps) error {
	n := ns.NS(d.Cfg.NS)
	f := kafka.NewReader(d.Cfg.KafkaBrokers, n.Topic(topicBountyEvents), n.Group(account.GroupReputationBounty))
	defer func() { _ = f.Close() }()
	h := newReputationBountyHandler(d, clock.Real{})
	c := &kafka.Consumer{Group: account.GroupReputationBounty, Fetcher: f, Handle: h.Handle, Log: h.Log, DLQ: d.DLQ}
	return c.Run(ctx)
}
