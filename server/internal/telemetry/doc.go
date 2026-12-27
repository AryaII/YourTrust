// Package telemetry is the telemetry path of PRD chapter 12 (NFR-EVT): POST /api/v1/events validates a client batch
// against events/schemas/telemetry.v1.json and produces the valid events to telemetry.events; the telemetry-writer
// consumer inserts them into the day-partitioned table telemetry_events, idempotent on event_id; the partition job
// creates day partitions ahead of time and drops them after the retention. Owner: agent D (a3). See README.md.
//
// Boundary rule (make lint-deps): other modules may use only what this package declares in api.go (nothing yet);
// this package may import internal/platform/... and the api.go of other modules, nothing else under internal/.
package telemetry
