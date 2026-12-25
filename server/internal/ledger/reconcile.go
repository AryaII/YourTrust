package ledger

// reconcile.go: the checks of docs/state-machines.md §7 ("Invariants … run daily by reconcile job"), NFR-CONS. The
// ledger knows its own tables (accounts, entries, txns, top-up orders, tips, shop orders); what other modules' records
// say a user must hold comes in as External, composed by cmd/worker on the same transaction (CI-A-008 (2)).

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/ledger/ledgerdb"
)

// IsConsumption is the rule of docs/state-machines.md §7 (CI-A-008 (3)): a leg is consumption exactly when it credits
// platform_income from a user account. The publish fee, P-SHOP and the platform part of P-COMPENSATE are; a movement
// between users or inside one user (settle, mediate, tip, the taker and arbitrator parts of a compensation, freeze,
// refund, release) is not, and neither is anything from or to source or platform_payable (top-up, adjustment).
func IsConsumption(l Leg) bool { return l.From.IsUser() && l.To.Kind == KindPlatformIncome }

// Consumption is Σ of the legs of p that are consumption (IsConsumption).
func Consumption(p Posting) int64 {
	var n int64
	for _, l := range p.Legs {
		if IsConsumption(l) {
			n += l.Amount
		}
	}
	return n
}

// Diff kinds of a Report (ReconcileResult.diffs[].kind in api/openapi.yaml). Expected is what the rule or the business
// records say, Actual what the ledger holds.
const (
	DiffTotalBalance  = "total_balance_sum"     // ref "all": Σ over all accounts; expected 0
	DiffTxnUnbalanced = "txn_unbalanced"        // ref txn: expected Σ debits, actual Σ credits
	DiffNegative      = "negative_balance"      // ref <user>.<kind>: expected 0, actual the balance
	DiffEntries       = "entries_sum"           // ref <user>.<kind>: expected Σ entries, actual the cached balance
	DiffIncomeDebited = "income_debited"        // ref txn: no posting of §7 takes points out of platform_income
	DiffIncomeSource  = "income_source"         // ref txn: a credit to platform_income that is not one user's consumption
	DiffConsumption   = "consumption"           // ref user: expected from business records, actual from the ledger
	DiffAvailable     = "balance_available"     // ref user: expected rebuilt from business records
	DiffFrozen        = "balance_frozen"        // ref user: expected Σ (reward + hold) of live bounties
	DiffTopupOrder    = "topup_order"           // ref order: expected 1 credit txn when paid, else 0
	DiffTopupOrderTxn = "topup_order_txn"       // ref order: paid with one credit txn, but txn_id names another
	DiffTip           = "tip"                   // ref tip: expected 1 P-TIP txn
	DiffTipReceiver   = "tip_receiver"          // ref tip: expected its P-TIP credits the evidence author once (1), actual 0
	DiffInvariant     = "consumption_invariant" // ref "all": §7, expected top-ups + adjustments − consumption
)

// Diff is one difference the reconciliation found.
type Diff struct {
	Kind     string
	Ref      string
	Expected int64
	Actual   int64
}

func (d Diff) String() string {
	return fmt.Sprintf("%s %s: expected %d, actual %d", d.Kind, d.Ref, d.Expected, d.Actual)
}

// Report is the result of one reconciliation (the shape of ReconcileResult, FR-AD-6).
type Report struct {
	CheckedCount    int   // users whose balances were rebuilt
	TotalBalanceSum int64 // Σ over all accounts; 0
	Diffs           []Diff
	RanAt           time.Time
}

// DiffCount is ReconcileResult.diff_count.
func (r Report) DiffCount() int { return len(r.Diffs) }

// Add appends diffs found by the caller (for example bounties the bounty module cannot judge yet).
func (r *Report) Add(d ...Diff) { r.Diffs = append(r.Diffs, d...) }

// External is what another module's records say about one user's points (cmd/worker fills it from
// bounty.UserSums). The ledger cannot rebuild these from its own tables.
type External struct {
	Consumption int64 // paid to platform_income: publish fees (the platform part of P-COMPENSATE from M7 on)
	Frozen      int64 // must be frozen now: reward + hold of the user's bounties that have not ended
	In          int64 // received from other users: rewards settled to the user as taker
	Out         int64 // paid to other users: rewards settled from the user as poster
}

// userTerms is one user's line of the rebuild.
type userTerms struct {
	available, frozen int64 // the ledger's cached balances
	topups, adjust    int64 // paid top-up orders; net of P-ADJUST (ledger, until FR-AD-7 adds the records)
	tipsIn, tipsOut   int64 // P-TIP credits (ledger; the author is module B's data); tips rows sent (business)
	shop              int64 // paid shop orders (business, consumption)
	ledgerConsumption int64 // Σ credits to platform_income from this user's accounts (the §7 rule on the entries)
	ext               External
}

// Reconcile runs every check of docs/state-machines.md §7 on tx and returns the report; it writes nothing. users nil
// reconciles every user and adds the global §7 line (Σ user balances = top-ups + adjustments − consumption); a list
// rebuilds only those users (a shared test database holds other tests' rows). ext carries the other modules' view
// per user; ev gives the author of each tipped evidence (module B's data), so the receiver of every P-TIP is checked
// (CI-A-019 (2)). Σ over all accounts and balanced txns are always checked over the whole ledger.
//
// tx should be a REPEATABLE READ transaction that also read ext, so that both sides see one snapshot: under READ
// COMMITTED a settle committed between the two reads would show as a difference that does not exist.
func Reconcile(ctx context.Context, tx pgx.Tx, users []string, ext map[string]External, ev Evidences, now time.Time) (Report, error) {
	if ev == nil {
		return Report{}, errNoEvidences
	}
	q := ledgerdb.New(tx)
	rep := Report{RanAt: now, Diffs: []Diff{}}
	var err error
	if rep.TotalBalanceSum, err = q.ReconcileBalanceSum(ctx); err != nil {
		return Report{}, fmt.Errorf("reconcile balance sum: %w", err)
	}
	if rep.TotalBalanceSum != 0 {
		rep.Add(Diff{Kind: DiffTotalBalance, Ref: "all", Expected: 0, Actual: rep.TotalBalanceSum})
	}
	unbalanced, err := q.ReconcileUnbalancedTxns(ctx)
	if err != nil {
		return Report{}, fmt.Errorf("reconcile txns: %w", err)
	}
	for _, r := range unbalanced {
		rep.Add(Diff{Kind: DiffTxnUnbalanced, Ref: r.TxnID, Expected: r.Debits, Actual: r.Credits})
	}

	terms := map[string]*userTerms{}
	term := func(u string) *userTerms {
		t, ok := terms[u]
		if !ok {
			t = &userTerms{}
			terms[u] = t
		}
		return t
	}
	for _, u := range users {
		term(u)
	}
	for u, e := range ext {
		term(u).ext = e
	}

	accts, err := q.ReconcileUserAccounts(ctx, users)
	if err != nil {
		return Report{}, fmt.Errorf("reconcile accounts: %w", err)
	}
	for _, r := range accts {
		ref := r.UserID + "." + r.Kind
		if r.Balance < 0 {
			rep.Add(Diff{Kind: DiffNegative, Ref: ref, Expected: 0, Actual: r.Balance})
		}
		if r.Balance != r.EntriesSum {
			rep.Add(Diff{Kind: DiffEntries, Ref: ref, Expected: r.EntriesSum, Actual: r.Balance})
		}
		switch AccountKind(r.Kind) {
		case KindAvailable:
			term(r.UserID).available += r.Balance
		case KindFrozen:
			term(r.UserID).frozen += r.Balance
		}
	}

	recs, err := q.ReconcileUserRecords(ctx, users)
	if err != nil {
		return Report{}, fmt.Errorf("reconcile records: %w", err)
	}
	for _, r := range recs {
		t := term(r.UserID)
		t.topups, t.tipsOut, t.shop = r.Topups, r.TipsOut, r.Shop
	}
	flows, err := q.ReconcileUserEntryFlows(ctx, users)
	if err != nil {
		return Report{}, fmt.Errorf("reconcile entry flows: %w", err)
	}
	for _, r := range flows {
		t := term(r.UserID)
		t.tipsIn, t.adjust = r.TipsIn, r.Adjust
	}

	income, err := q.ReconcileIncomeTxns(ctx, users)
	if err != nil {
		return Report{}, fmt.Errorf("reconcile income: %w", err)
	}
	for _, r := range income {
		if r.Debited > 0 {
			rep.Add(Diff{Kind: DiffIncomeDebited, Ref: r.TxnID, Expected: 0, Actual: r.Debited})
		}
		if r.Credited == 0 {
			continue
		}
		if r.UserID == "" || r.DebitUsers != 1 || r.OtherDebits != 0 { // "": the txn debits no user
			rep.Add(Diff{Kind: DiffIncomeSource, Ref: r.TxnID, Expected: 0, Actual: r.Credited})
			continue
		}
		if _, inScope := terms[r.UserID]; inScope || users == nil {
			term(r.UserID).ledgerConsumption += r.Credited
		}
	}

	orders, err := q.ReconcileTopupOrders(ctx, users)
	if err != nil {
		return Report{}, fmt.Errorf("reconcile topup orders: %w", err)
	}
	for _, r := range orders {
		var want int64
		if r.Status == "paid" {
			want = 1
		}
		if want == 1 && r.N == 1 && !r.TxnMatches {
			rep.Add(Diff{Kind: DiffTopupOrderTxn, Ref: r.ID, Expected: 1, Actual: 0}) // one credit, not the one it names
			continue
		}
		rep.Add(Diff{Kind: DiffTopupOrder, Ref: r.ID, Expected: want, Actual: r.N})
	}
	tips, err := q.ReconcileTips(ctx, users)
	if err != nil {
		return Report{}, fmt.Errorf("reconcile tips: %w", err)
	}
	for _, r := range tips {
		rep.Add(Diff{Kind: DiffTip, Ref: r.ID, Expected: 1, Actual: r.N})
	}
	receivers, err := q.ReconcileTipReceivers(ctx, users)
	if err != nil {
		return Report{}, fmt.Errorf("reconcile tip receivers: %w", err)
	}
	rd, err := tipReceiverDiffs(ctx, tx, ev, receivers)
	if err != nil {
		return Report{}, err
	}
	rep.Add(rd...)

	rep.CheckedCount = len(terms)
	rep.Add(compareUsers(terms, users == nil)...)
	return rep, nil
}

// authorsChunk bounds the evidence ids of one Evidences.Authors call (one query each).
const authorsChunk = 1000

// tipReceiverDiffs is the receiver side of the tip check (CI-A-019 (2)): each P-TIP must credit exactly one account,
// the available account of the evidence's author (read through ev on the same transaction). Anything else, including
// an evidence ev does not know, is one tip_receiver diff with the tip id as ref (ids and counts only, no user data).
func tipReceiverDiffs(ctx context.Context, tx pgx.Tx, ev Evidences, rows []ledgerdb.ReconcileTipReceiversRow) ([]Diff, error) {
	authors := make(map[string]string, len(rows))
	seen := make(map[string]bool, len(rows))
	var batch []string
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		m, err := ev.Authors(ctx, tx, batch)
		if err != nil {
			return fmt.Errorf("reconcile tip authors: %w", err)
		}
		for k, v := range m {
			authors[k] = v
		}
		batch = batch[:0]
		return nil
	}
	for _, r := range rows {
		if seen[r.EvidenceID] {
			continue
		}
		seen[r.EvidenceID] = true
		if batch = append(batch, r.EvidenceID); len(batch) == authorsChunk {
			if err := flush(); err != nil {
				return nil, err
			}
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	var out []Diff
	for _, r := range rows {
		author, ok := authors[r.EvidenceID]
		if !ok || r.Credits != 1 || r.Receiver != author {
			out = append(out, Diff{Kind: DiffTipReceiver, Ref: r.ID, Expected: 1, Actual: 0})
		}
	}
	return out, nil
}

// compareUsers is the per-user rebuild and, when every user is in scope, the global §7 line. Pure, so the formulas
// have unit tests of their own.
func compareUsers(terms map[string]*userTerms, everyUser bool) []Diff {
	ids := make([]string, 0, len(terms))
	for u := range terms {
		ids = append(ids, u)
	}
	sort.Strings(ids)
	var out []Diff
	var sumBalances, sumTopups, sumAdjust, sumConsumption int64
	for _, u := range ids {
		t := terms[u]
		consumption := t.shop + t.ext.Consumption
		if t.ledgerConsumption != consumption {
			out = append(out, Diff{Kind: DiffConsumption, Ref: u, Expected: consumption, Actual: t.ledgerConsumption})
		}
		wantAvailable := t.topups + t.adjust - consumption + t.tipsIn - t.tipsOut + t.ext.In - t.ext.Out - t.ext.Frozen
		if t.available != wantAvailable {
			out = append(out, Diff{Kind: DiffAvailable, Ref: u, Expected: wantAvailable, Actual: t.available})
		}
		if t.frozen != t.ext.Frozen {
			out = append(out, Diff{Kind: DiffFrozen, Ref: u, Expected: t.ext.Frozen, Actual: t.frozen})
		}
		sumBalances += t.available + t.frozen
		sumTopups += t.topups
		sumAdjust += t.adjust
		sumConsumption += consumption
	}
	if everyUser {
		// §7: Σ(user available + frozen) = Σ top-ups + adjustments − Σ consumption. Movements between users cancel
		// over all users, so they are not in the formula; a scoped run cannot check it (they need not cancel there).
		if want := sumTopups + sumAdjust - sumConsumption; sumBalances != want {
			out = append(out, Diff{Kind: DiffInvariant, Ref: "all", Expected: want, Actual: sumBalances})
		}
	}
	return out
}
