package kafka

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// relayLockKey is the pg_try_advisory_xact_lock key of the outbox relay: the ASCII bytes of "yt-outbx". Any constant
// works as long as no other code in the database uses it; namespaces are separate databases.
const relayLockKey int64 = 0x79742d6f75746278 // "yt-outbx"

// produceTimeout bounds one batch's produce call, and with it how long the claim transaction stays open.
const produceTimeout = 30 * time.Second

// Relay publishes outbox_events rows to Kafka (architecture §5 and §8, events/README.md rule 1).
//
// One pass is one transaction: take the relay advisory lock (only one relay works at a time, so two instances can
// never send two rows of one key out of order; a second worker is a hot standby), claim the oldest pending rows
// FOR UPDATE, produce them with acks=all, mark the acknowledged rows sent and count an attempt on the others, commit.
//
// Guarantee: at least once, in order per partition key. A row is marked sent only after the broker acknowledged it,
// so a Kafka outage loses nothing: rows stay pending and the next pass sends them. If the process dies after the
// broker acknowledged a row but before the commit, the row is sent again with the same bytes (same event_id);
// consumers dedupe on event_id (processed_events). kafka-go has no idempotent producer (CI-D-002 (6)).
//
// The SQL is plain pgx, not sqlc: sqlc.yaml is not this package's file (CI-D-002 (4)).
type Relay struct {
	Pool     db.Beginner
	Producer Producer
	NS       ns.NS
	Log      *slog.Logger
	Sleep    Sleep
	Idle     time.Duration // wait when nothing was pending; default 500 ms
	MaxWait  time.Duration // longest wait after repeated failures; default 30 s
	Batch    int           // rows per pass, at most MaxBatchMessages (default)
}

// PassResult is what one pass did.
type PassResult struct {
	Leader bool // false: another relay holds the lock, nothing was claimed
	Sent   int  // rows acknowledged by Kafka and marked sent
	Failed int  // rows Kafka did not acknowledge; still pending, attempts + 1
}

// Run relays until ctx ends. Errors are logged and retried with a growing wait; Run returns only ctx.Err().
func (r *Relay) Run(ctx context.Context) error {
	sleep := r.Sleep
	if sleep == nil {
		sleep = RealSleep
	}
	idle, maxWait := r.Idle, r.MaxWait
	if idle <= 0 {
		idle = 500 * time.Millisecond
	}
	if maxWait <= 0 {
		maxWait = 30 * time.Second
	}
	wait := idle
	for {
		res, err := r.Pass(ctx)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil || res.Failed > 0:
			if err != nil {
				r.Log.ErrorContext(ctx, "outbox relay pass failed", "err", err.Error(), "next_try", wait.String())
			} else {
				r.Log.WarnContext(ctx, "outbox relay: kafka did not acknowledge rows", "sent", res.Sent, "failed", res.Failed,
					"next_try", wait.String())
			}
			if sleep(ctx, wait) != nil {
				return ctx.Err()
			}
			wait = min(wait*2, maxWait)
		case res.Sent > 0:
			wait = idle // a full batch may have more behind it: go again at once
		default:
			wait = idle
			if sleep(ctx, idle) != nil {
				return ctx.Err()
			}
		}
	}
}

type outboxRow struct {
	id      uuid.UUID
	topic   string
	key     string
	payload []byte
	headers []byte
}

// Pass runs one relay transaction.
func (r *Relay) Pass(ctx context.Context) (PassResult, error) {
	var res PassResult
	batch := r.Batch
	if batch <= 0 || batch > MaxBatchMessages {
		batch = MaxBatchMessages
	}
	if err := ctx.Err(); err != nil {
		return PassResult{}, err
	}
	// The transaction ignores cancellation (with its own deadline): when SIGTERM arrives after Kafka acknowledged a
	// batch, the rows are still marked sent and committed instead of being rolled back and sent again on the next
	// start. Only the produce call follows ctx.
	txCtx, txCancel := context.WithTimeout(context.WithoutCancel(ctx), produceTimeout+15*time.Second)
	defer txCancel()
	err := db.InTx(txCtx, r.Pool, func(tx pgx.Tx) error {
		res = PassResult{}
		if err := tx.QueryRow(txCtx, `SELECT pg_try_advisory_xact_lock($1)`, relayLockKey).Scan(&res.Leader); err != nil {
			return fmt.Errorf("relay lock: %w", err)
		}
		if !res.Leader {
			return nil
		}
		rows, err := claim(txCtx, tx, batch, r.Log)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		// A row whose headers do not decode is not sent (it fails alone, the rest of the batch goes on).
		errs := make([]error, len(rows))
		var msgs []Message
		var idx []int
		for i, row := range rows {
			var h map[string]string
			if len(row.headers) > 0 {
				if err := json.Unmarshal(row.headers, &h); err != nil {
					errs[i] = fmt.Errorf("headers do not decode: %w", err)
					continue
				}
			}
			msgs = append(msgs, Message{Topic: r.NS.Topic(row.topic), Key: row.key, Value: row.payload, Headers: h})
			idx = append(idx, i)
		}
		if len(msgs) > 0 {
			pctx, cancel := context.WithTimeout(ctx, produceTimeout)
			for j, e := range r.Producer.Produce(pctx, msgs) {
				errs[idx[j]] = e
			}
			cancel()
		}
		var sent, failed []uuid.UUID
		for i, e := range errs {
			if e == nil {
				sent = append(sent, rows[i].id)
			} else {
				failed = append(failed, rows[i].id)
			}
		}
		if len(sent) > 0 {
			if _, err := tx.Exec(txCtx, `UPDATE outbox_events SET status = 'sent', sent_at = now() WHERE id = ANY($1)`, sent); err != nil {
				return fmt.Errorf("mark sent: %w", err)
			}
		}
		if len(failed) > 0 {
			if _, err := tx.Exec(txCtx, `UPDATE outbox_events SET attempts = attempts + 1 WHERE id = ANY($1)`, failed); err != nil {
				return fmt.Errorf("count attempt: %w", err)
			}
			for i, e := range errs {
				if e != nil {
					r.Log.WarnContext(ctx, "outbox row not acknowledged", "outbox_id", rows[i].id.String(), "topic", rows[i].topic,
						"err", e.Error())
					break // one line per pass is enough; the count is in the caller's log
				}
			}
		}
		res.Sent, res.Failed = len(sent), len(failed)
		return nil
	})
	if err != nil {
		return PassResult{}, err
	}
	return res, nil
}

// claim locks the oldest pending rows. It stops at MaxBatchBytes so the batch fits one produce request per
// partition. A single row larger than MaxBatchBytes can never be sent: it is left pending and logged at ERROR, so it
// does not stall every other row behind it.
//
// Order: seq (migration 0004, CI-D-002 (7)). seq is taken at INSERT, after the writing transaction holds the business
// row lock, so two changes of one aggregate get seq in the order they happened, even when the later transaction
// began first. A lower seq whose transaction has not committed yet is invisible here. That is safe per key only when
// the writers hold an exclusive lock on the aggregate row (bounty: FOR UPDATE or a versioned UPDATE), because the
// later change then waits for that commit. Writers that only take FOR SHARE (vote.cast, evidence.submitted,
// comment.created on the claims row) do not block each other, so their rows go out in commit order, which can differ
// from seq order; those events do not depend on each other's order. (Before 0004 the order was
// created_at, which is now(), the START of the writing transaction, so it could reverse one aggregate.)
// The partial unique index idx_outbox_pending_seq serves this query.
func claim(ctx context.Context, tx pgx.Tx, limit int, log *slog.Logger) ([]outboxRow, error) {
	q, err := tx.Query(ctx, `
		SELECT id, topic, partition_key, payload, headers
		FROM outbox_events
		WHERE status = 'pending'
		ORDER BY seq
		LIMIT $1
		FOR UPDATE SKIP LOCKED`, limit)
	if err != nil {
		return nil, fmt.Errorf("claim outbox: %w", err)
	}
	var out []outboxRow
	bytes := 0
	for q.Next() {
		var row outboxRow
		if err := q.Scan(&row.id, &row.topic, &row.key, &row.payload, &row.headers); err != nil {
			q.Close()
			return nil, fmt.Errorf("claim outbox: %w", err)
		}
		size := len(row.payload) + len(row.key) + len(row.headers)
		if size > MaxBatchBytes {
			log.ErrorContext(ctx, "outbox row too large to relay; left pending", "outbox_id", row.id.String(),
				"topic", row.topic, "bytes", size)
			continue
		}
		if bytes+size > MaxBatchBytes {
			break
		}
		bytes += size
		out = append(out, row)
	}
	q.Close()
	if err := q.Err(); err != nil {
		return nil, fmt.Errorf("claim outbox: %w", err)
	}
	return out, nil
}
