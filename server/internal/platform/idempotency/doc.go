// Package idempotency will implement the Idempotency-Key flow of docs/conventions.md §6 (Redis SET NX in-flight mark,
// PostgreSQL idempotency_keys as the authority, stored-response replay, 422 on a reused key). Owner: agent A. Empty in Phase 0.
package idempotency
