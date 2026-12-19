// Package outbox writes outbox_events rows in the caller's transaction (events/README.md rule 1). Owner: agent A.
//
// Write side only (M1). The row's payload column holds the complete domain envelope (events/schemas/envelope.v1.json),
// so the relay (M5) publishes it unchanged with key = partition_key and copies headers into Kafka headers. The
// topic column holds the plain topic name from events/topics.yaml; the relay maps it through platform/ns.
package outbox
