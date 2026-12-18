// Package outbox will write outbox_events rows in the caller's transaction and relay them to Kafka from the worker
// (events/README.md rules 1-3). Owner: agent A. Empty in Phase 0.
package outbox
