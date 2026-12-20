package ledger

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/ledger/ledgerdb"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

type poster struct{ out outbox.Writer }

// Validate checks the shape of a posting before anything is written: a key, at least one leg, positive integer
// amounts and no leg from an account to itself. Every posting is balanced by construction (each leg is one debit and
// one credit of the same amount); the deferred trigger trg_ledger_entries_balanced re-checks it at commit.
func (p Posting) Validate() error {
	if p.Key == "" || p.BizType == "" || p.RefType == "" || !ids.ValidULID(p.RefID) {
		return fmt.Errorf("posting %q: key, biz_type, ref_type and a ULID ref_id are required", p.Key)
	}
	if len(p.Legs) == 0 {
		return fmt.Errorf("posting %q: no legs", p.Key)
	}
	for i, l := range p.Legs {
		if l.Amount <= 0 {
			return fmt.Errorf("posting %q leg %d: amount must be > 0, got %d", p.Key, i, l.Amount)
		}
		if l.From == l.To {
			return fmt.Errorf("posting %q leg %d: from and to are the same account %s", p.Key, i, l.From)
		}
		for _, a := range []Account{l.From, l.To} {
			if a.IsUser() != (a.Kind == KindAvailable || a.Kind == KindFrozen) {
				return fmt.Errorf("posting %q leg %d: bad account %s", p.Key, i, a)
			}
		}
	}
	return nil
}

// Deltas returns the net balance change per account (credit +, debit −) and the gross amount taken out of each.
func (p Posting) Deltas() (net, out map[Account]int64) {
	net, out = map[Account]int64{}, map[Account]int64{}
	for _, l := range p.Legs {
		net[l.From] -= l.Amount
		out[l.From] += l.Amount
		net[l.To] += l.Amount
	}
	return net, out
}

// Post writes p in tx. Order of work, all in the caller's transaction:
//  1. insert ledger_txns(biz_key) ON CONFLICT DO NOTHING — a repeat of the key is a no-op returning the first txn
//     (after checking that the stored entries are the same legs: a key reused with other amounts is an error);
//  2. make sure the user accounts exist, then lock every touched account FOR UPDATE in ascending id order;
//  3. refuse if a user account would go negative (the CHECK constraint is the backstop);
//  4. update balances, insert two entries per leg, insert the ledger.posted outbox row.
//
// All of it runs inside a savepoint: on any error Post rolls the savepoint back, so even a caller that ignores the
// error and commits cannot leave a ledger_txns row without entries (which would turn every retry into a no-op).
func (ps *poster) Post(ctx context.Context, tx pgx.Tx, p Posting) (Result, error) {
	if err := p.Validate(); err != nil {
		return Result{}, err
	}
	sp, err := tx.Begin(ctx) // pgx: a nested Begin is a SAVEPOINT
	if err != nil {
		return Result{}, fmt.Errorf("posting %q savepoint: %w", p.Key, err)
	}
	res, err := ps.post(ctx, sp, p)
	if err != nil {
		_ = sp.Rollback(ctx)
		return Result{}, err
	}
	if err := sp.Commit(ctx); err != nil { // RELEASE SAVEPOINT
		return Result{}, fmt.Errorf("posting %q release savepoint: %w", p.Key, err)
	}
	return res, nil
}

// PostAll: see Poster. One savepoint around the whole step; each Post inside it nests its own savepoint and locks
// accounts this transaction already holds, so it never waits.
func (ps *poster) PostAll(ctx context.Context, tx pgx.Tx, list []Posting) ([]Result, error) {
	if len(list) == 0 {
		return nil, nil
	}
	var legs []Leg
	for _, p := range list {
		if err := p.Validate(); err != nil {
			return nil, err
		}
		legs = append(legs, p.Legs...)
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("posting %q savepoint: %w", list[0].Key, err)
	}
	out, err := ps.postAll(ctx, sp, list, legs)
	if err != nil {
		_ = sp.Rollback(ctx)
		return nil, err
	}
	if err := sp.Commit(ctx); err != nil {
		return nil, fmt.Errorf("posting %q release savepoint: %w", list[0].Key, err)
	}
	return out, nil
}

func (ps *poster) postAll(ctx context.Context, tx pgx.Tx, list []Posting, legs []Leg) ([]Result, error) {
	q := ledgerdb.New(tx)
	accIDs, err := resolve(ctx, q, Posting{Key: list[0].Key + "+", Legs: legs})
	if err != nil {
		return nil, err
	}
	sorted := make([]string, 0, len(accIDs))
	for _, id := range accIDs {
		sorted = append(sorted, id)
	}
	sort.Strings(sorted)
	if _, err := q.LockAccounts(ctx, sorted); err != nil {
		return nil, fmt.Errorf("posting %q lock: %w", list[0].Key, err)
	}
	out := make([]Result, 0, len(list))
	for _, p := range list {
		r, err := ps.Post(ctx, tx, p)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func (ps *poster) post(ctx context.Context, tx pgx.Tx, p Posting) (Result, error) {
	q := ledgerdb.New(tx)
	txnID, err := q.InsertTxn(ctx, ledgerdb.InsertTxnParams{
		ID: ids.NewULID(), BizKey: p.Key, BizType: p.BizType, RefType: p.RefType, RefID: p.RefID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return replay(ctx, q, p)
	}
	if err != nil {
		return Result{}, fmt.Errorf("posting %q: %w", p.Key, err)
	}

	accIDs, err := resolve(ctx, q, p)
	if err != nil {
		return Result{}, err
	}
	sorted := make([]string, 0, len(accIDs))
	for _, id := range accIDs {
		sorted = append(sorted, id)
	}
	sort.Strings(sorted)
	locked, err := q.LockAccounts(ctx, sorted)
	if err != nil {
		return Result{}, fmt.Errorf("posting %q lock: %w", p.Key, err)
	}
	balance := make(map[string]int64, len(locked))
	for _, r := range locked {
		balance[r.ID] = r.Balance
	}

	net, out := p.Deltas()
	for acc, d := range net {
		if acc.IsUser() && balance[accIDs[acc]]+d < 0 {
			return Result{}, &InsufficientFundsError{Account: acc, Balance: balance[accIDs[acc]], Required: out[acc]}
		}
	}
	byID := make(map[string]int64, len(net))
	for acc, d := range net {
		byID[accIDs[acc]] = d
	}
	for _, id := range sorted { // same ascending order as the locks
		if d := byID[id]; d != 0 {
			if err := q.AddBalance(ctx, ledgerdb.AddBalanceParams{ID: id, Delta: d}); err != nil {
				return Result{}, fmt.Errorf("posting %q balance: %w", p.Key, err)
			}
		}
	}

	type ev struct {
		AccountID string `json:"account_id"`
		Direction string `json:"direction"`
		Amount    int64  `json:"amount"`
	}
	events := make([]ev, 0, 2*len(p.Legs))
	for _, l := range p.Legs {
		for _, e := range []ev{{accIDs[l.From], "debit", l.Amount}, {accIDs[l.To], "credit", l.Amount}} {
			if err := q.InsertEntry(ctx, ledgerdb.InsertEntryParams{
				ID: ids.NewULID(), TxnID: txnID, AccountID: e.AccountID, Direction: e.Direction, Amount: e.Amount,
				RefType: p.RefType, RefID: p.RefID,
			}); err != nil {
				return Result{}, fmt.Errorf("posting %q entry: %w", p.Key, err)
			}
			events = append(events, e)
		}
	}
	if _, err := ps.out.Write(ctx, tx, outbox.Event{
		Topic: outbox.TopicLedger, EventType: "ledger.posted", AggregateType: "ledger_txn", AggregateID: txnID,
		PartitionKey: p.RefID,
		Payload: map[string]any{
			"txn_id": txnID, "biz_key": p.Key, "biz_type": p.BizType, "ref_type": p.RefType, "ref_id": p.RefID,
			"entries": events,
		},
	}); err != nil {
		return Result{}, err
	}
	return Result{TxnID: txnID}, nil
}

// replay returns the first txn of p.Key after checking that it is the same posting: same business reference and
// the same multiset of entries (owner, kind, direction, amount). Anything else is a programming error, never a
// silent no-op.
func replay(ctx context.Context, q *ledgerdb.Queries, p Posting) (Result, error) {
	prev, err := q.GetTxnByBizKey(ctx, p.Key)
	if err != nil {
		return Result{}, fmt.Errorf("posting %q replay: %w", p.Key, err)
	}
	if prev.BizType != p.BizType || prev.RefType != p.RefType || prev.RefID != p.RefID {
		return Result{}, fmt.Errorf("posting %q replay: key already used for %s %s", p.Key, prev.RefType, prev.RefID)
	}
	rows, err := q.TxnEntries(ctx, prev.ID)
	if err != nil {
		return Result{}, fmt.Errorf("posting %q replay entries: %w", p.Key, err)
	}
	want := map[string]int{}
	for _, l := range p.Legs {
		want[entryKey(l.From, "debit", l.Amount)]++
		want[entryKey(l.To, "credit", l.Amount)]++
	}
	for _, r := range rows {
		a := Account{Kind: AccountKind(r.Kind)}
		if r.OwnerID != nil {
			a.UserID = *r.OwnerID
		}
		want[entryKey(a, r.Direction, r.Amount)]--
	}
	for k, n := range want {
		if n != 0 {
			return Result{}, fmt.Errorf("posting %q replay: stored entries differ from this posting (%s)", p.Key, k)
		}
	}
	return Result{TxnID: prev.ID, Replayed: true}, nil
}

func entryKey(a Account, dir string, amount int64) string {
	return fmt.Sprintf("%s|%s|%d", a, dir, amount)
}

// resolve returns the ledger_accounts id of every account the posting touches, creating missing user accounts.
func resolve(ctx context.Context, q *ledgerdb.Queries, p Posting) (map[Account]string, error) {
	want := map[Account]bool{}
	var users []string
	seenUser := map[string]bool{}
	for _, l := range p.Legs {
		for _, a := range []Account{l.From, l.To} {
			want[a] = true
			if a.IsUser() && !seenUser[a.UserID] {
				seenUser[a.UserID] = true
				users = append(users, a.UserID)
			}
		}
	}
	sort.Strings(users)
	for _, u := range users {
		if err := EnsureUserAccounts(ctx, q, u); err != nil {
			return nil, err
		}
	}
	rows, err := q.ResolveAccounts(ctx, users)
	if err != nil {
		return nil, fmt.Errorf("posting %q accounts: %w", p.Key, err)
	}
	got := make(map[Account]string, len(rows))
	for _, r := range rows {
		a := Account{Kind: AccountKind(r.Kind)}
		if r.OwnerID != nil {
			a.UserID = *r.OwnerID
		}
		got[a] = r.ID
	}
	out := make(map[Account]string, len(want))
	for a := range want {
		id, ok := got[a]
		if !ok {
			return nil, fmt.Errorf("posting %q: ledger account %s does not exist", p.Key, a)
		}
		out[a] = id
	}
	return out, nil
}

// EnsureUserAccounts creates the available and frozen accounts of a user if they do not exist yet.
func EnsureUserAccounts(ctx context.Context, q *ledgerdb.Queries, userID string) error {
	for _, k := range []AccountKind{KindAvailable, KindFrozen} {
		if err := q.EnsureUserAccount(ctx, ledgerdb.EnsureUserAccountParams{ID: ids.NewULID(), OwnerID: &userID, Kind: string(k)}); err != nil {
			return fmt.Errorf("ensure account %s.%s: %w", userID, k, err)
		}
	}
	return nil
}
