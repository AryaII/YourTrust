// Package idempotency implements the Idempotency-Key flow of docs/conventions.md §6. Owner: agent A.
//
//  1. Missing or malformed header → 400 IDEMPOTENCY_KEY_REQUIRED.
//  2. Redis SET NX on yt:<ns>:idem:<user>:<key> rejects a second copy while the first is running (409
//     REQUEST_IN_PROGRESS). Redis is only an accelerator: when it is down the flow goes on with PostgreSQL alone.
//  3. PostgreSQL idempotency_keys is the authority. The key row is inserted in the SAME transaction as the business
//     change and completed with the response before commit, so "key stored" and "points moved" cannot disagree.
//     A concurrent insert of the same key waits on the unique index and then replays the committed response.
//  4. Replay → stored status and body with header Idempotent-Replayed: true; same key with another request hash
//     → 422 IDEMPOTENCY_KEY_REUSED.
//
// Only successful (2xx) responses are stored. An error rolls the whole transaction back, the key included, so a retry
// with the same key runs again (for example after a top-up fixed INSUFFICIENT_BALANCE).
package idempotency
