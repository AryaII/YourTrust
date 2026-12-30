package ledger

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/ledger/ledgerdb"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/metrics"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// Config parameter keys read by this module (db/migrations/0002_seed_config.up.sql).
const (
	ParamTopupMinCNY       = "topup.min_cny"
	ParamTopupMaxCNY       = "topup.max_cny"
	ParamTopupPointsPerCNY = "topup.points_per_cny"
	ParamTopupCloseMinutes = "topup.close_minutes"
)

// TopupMachine is the machine label of state_transition_failures_total for the top-up order machine
// (docs/state-machines.md §6; platform/metrics, CI-O-010): a callback refused because the order is closed or expired
// counts from=<status>, to="paid".
const TopupMachine = "topup_order"

// Errors of this module. E42 wording follows PRD 13.3 ("提示范围"); the others are drafts (docs/contract-issues.md CI-038).
var (
	errTopupClosed  = yterr.New(http.StatusConflict, oapi.ILLEGALSTATETRANSITION, "充值订单已关闭，请重新下单")
	errBadSignature = yterr.New(http.StatusForbidden, oapi.FORBIDDEN, "回调签名校验失败")
)

// Service implements top-up, wallet and ledger listing (FR-AC-3).
type Service struct {
	Pool          *pgxpool.Pool
	Poster        Poster
	Params        *params.Reader
	Clock         clock.Clock
	Out           outbox.Writer
	GatewaySecret []byte
	PayURL        string    // base of TopupOrder.pay_url; "/<order id>" is appended
	Evidences     Evidences // author of a tipped evidence (module claim's table, passed in by cmd/api)
}

// TopupConfig is the snapshot of config_params that one top-up order uses.
type TopupConfig struct {
	minCNY, maxCNY, pointsPerCNY, closeMinutes int64
}

// TopupConfig reads the parameters of createTopup. Call it BEFORE opening the transaction: params.Reader queries
// the pool on a cache miss, and a request that holds a transaction connection while it waits for a second one can
// exhaust the pool (every concurrent request does the same).
func (s *Service) TopupConfig(ctx context.Context) (c TopupConfig, err error) {
	for _, p := range []struct {
		key string
		dst *int64
	}{
		{ParamTopupMinCNY, &c.minCNY}, {ParamTopupMaxCNY, &c.maxCNY},
		{ParamTopupPointsPerCNY, &c.pointsPerCNY}, {ParamTopupCloseMinutes, &c.closeMinutes},
	} {
		if *p.dst, err = s.Params.Int(ctx, p.key); err != nil {
			return TopupConfig{}, err
		}
	}
	return c, nil
}

// errAmount is E42: amount not an integer, or outside [lo, hi] yuan. No order is created.
func errAmount(lo, hi int64) *yterr.Error {
	msg := fmt.Sprintf("充值金额须为 %d 到 %d 元之间的整数", lo, hi)
	return yterr.Validation(msg, yterr.FieldError{Field: "amount_cny", Rule: "integer_range", Message: msg})
}

// CreateTopup validates amountCNY (E42) and creates a pending order inside tx. raw is the JSON literal of
// amount_cny exactly as sent ("100", "10.5", "\"100\"" …), so a non-integer is rejected instead of truncated.
// cfg comes from TopupConfig, read before tx was opened; nothing here takes a second pool connection.
func (s *Service) CreateTopup(ctx context.Context, tx pgx.Tx, cfg TopupConfig, userID, raw string) (oapi.TopupOrder, error) {
	lo, hi := cfg.minCNY, cfg.maxCNY
	amount, ok := parseIntLiteral(raw)
	if !ok || amount < lo || amount > hi || amount < 0 || amount > math.MaxInt32 {
		return oapi.TopupOrder{}, errAmount(lo, hi)
	}
	now := s.Clock.Now()
	row, err := ledgerdb.New(tx).InsertTopupOrder(ctx, ledgerdb.InsertTopupOrderParams{
		ID: ids.NewULID(), UserID: userID, AmountCny: int32(amount), Points: amount * cfg.pointsPerCNY,
		ExpiresAt: now.Add(time.Duration(cfg.closeMinutes) * time.Minute),
	})
	if err != nil {
		return oapi.TopupOrder{}, fmt.Errorf("insert topup order: %w", err)
	}
	return s.view(topupRow(row)), nil
}

// parseIntLiteral accepts a bare JSON integer literal only (no fraction, no exponent, no quotes).
var parseIntLiteral = jsonx.IntLiteral

// GetTopup returns the caller's order. Another user's order is 404 (not visible to the caller).
func (s *Service) GetTopup(ctx context.Context, userID, orderID string) (oapi.TopupOrder, error) {
	if !ids.ValidULID(orderID) {
		return oapi.TopupOrder{}, yterr.ErrNotFound
	}
	row, err := ledgerdb.New(s.Pool).GetTopupOrder(ctx, orderID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && row.UserID != userID) {
		return oapi.TopupOrder{}, yterr.ErrNotFound
	}
	if err != nil {
		return oapi.TopupOrder{}, err
	}
	return s.view(topupRow(row)), nil
}

// gatewayOrder reads an order for the mock payment page, whoever opens it: a payment page never knows the site's
// user (the website keeps its token in memory). Unknown or malformed id → ErrNotFound.
func (s *Service) gatewayOrder(ctx context.Context, orderID string) (topupOrder, error) {
	if !ids.ValidULID(orderID) {
		return topupOrder{}, yterr.ErrNotFound
	}
	row, err := ledgerdb.New(s.Pool).GetTopupOrder(ctx, orderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return topupOrder{}, yterr.ErrNotFound
	}
	if err != nil {
		return topupOrder{}, err
	}
	return topupRow(row), nil
}

// Signature is the mock gateway's HMAC-SHA256(order_id|gateway_ref|status, secret), lower-case hex.
func Signature(secret []byte, orderID, gatewayRef, status string) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(orderID + "|" + gatewayRef + "|" + status))
	return hex.EncodeToString(m.Sum(nil))
}

// Callback applies the mock gateway callback (E43): pending → paid with P-TOPUP in one transaction. A duplicate or
// late callback for a paid order returns the first result and credits nothing; a closed or expired order → 409.
func (s *Service) Callback(ctx context.Context, orderID string, cb oapi.TopupCallback) (oapi.TopupOrder, error) {
	if len(s.GatewaySecret) == 0 {
		return oapi.TopupOrder{}, errors.New("YT_GATEWAY_SECRET is not set")
	}
	if !ids.ValidULID(orderID) {
		return oapi.TopupOrder{}, yterr.ErrNotFound
	}
	var fields []yterr.FieldError
	if cb.GatewayRef == "" || len(cb.GatewayRef) > 64 {
		fields = append(fields, yterr.FieldError{Field: "gateway_ref", Rule: "length_1_64", Message: "网关流水号长度须为 1 到 64"})
	}
	if cb.Status != "success" {
		fields = append(fields, yterr.FieldError{Field: "status", Rule: "enum", Message: "仅支持 success"})
	}
	if len(fields) > 0 {
		return oapi.TopupOrder{}, yterr.Validation("回调参数不正确", fields...)
	}
	want := Signature(s.GatewaySecret, orderID, cb.GatewayRef, string(cb.Status))
	if !hmac.Equal([]byte(want), []byte(strings.ToLower(cb.Signature))) {
		return oapi.TopupOrder{}, errBadSignature
	}

	var out oapi.TopupOrder
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		q := ledgerdb.New(tx)
		row, err := q.LockTopupOrder(ctx, orderID)
		if errors.Is(err, pgx.ErrNoRows) {
			return yterr.ErrNotFound
		}
		if err != nil {
			return err
		}
		o := topupRow(row)
		now := s.Clock.Now()
		switch {
		case o.Status == "paid": // E43: duplicate or late callback → first result, no second credit
			out = s.view(o)
			return nil
		case o.Status == "closed", !now.Before(o.ExpiresAt):
			metrics.StateTransitionFailure(TopupMachine, o.Status, "paid") // CI-O-010
			return errTopupClosed
		}
		res, err := s.Poster.Post(ctx, tx, TopupPosting(o.ID, o.UserID, o.Points))
		if err != nil {
			return err
		}
		ref := cb.GatewayRef
		n, err := q.MarkTopupPaid(ctx, ledgerdb.MarkTopupPaidParams{ID: o.ID, GatewayRef: &ref, PaidAt: &now, TxnID: &res.TxnID})
		if err != nil {
			if db.HasCode(err, db.CodeUniqueViolation) {
				return yterr.Validation("网关流水号已被使用", yterr.FieldError{Field: "gateway_ref", Rule: "unique", Message: "网关流水号已被使用"})
			}
			return err
		}
		if n != 1 {
			metrics.StateTransitionFailure(TopupMachine, o.Status, "paid") // CI-O-010
			return yterr.ErrIllegalState
		}
		if _, err := s.Out.Write(ctx, tx, outbox.Event{
			Topic: outbox.TopicLedger, EventType: "topup.completed", AggregateType: "topup_order", AggregateID: o.ID,
			PartitionKey: o.ID, Payload: map[string]any{"order_id": o.ID, "user_id": o.UserID, "points": o.Points},
		}); err != nil {
			return err
		}
		o.Status, o.GatewayRef, o.PaidAt, o.TxnID = "paid", &ref, &now, &res.TxnID
		out = s.view(o)
		return nil
	})
	return out, err
}

// CloseExpiredTopups is the E44 timeout scan: pending orders whose close window has passed become closed, without a
// posting. It handles at most limit orders per transaction and loops until none is left; running it twice changes
// nothing. Returns the number of orders closed.
func (s *Service) CloseExpiredTopups(ctx context.Context, limit int32) (int, error) {
	total := 0
	for {
		n := 0
		err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
			q := ledgerdb.New(tx)
			now := s.Clock.Now()
			idsDue, err := q.LockExpiredTopups(ctx, ledgerdb.LockExpiredTopupsParams{Now: now, Lim: limit})
			if err != nil {
				return err
			}
			for _, id := range idsDue {
				c, err := q.CloseTopup(ctx, ledgerdb.CloseTopupParams{ID: id, Now: now})
				if err != nil {
					return err
				}
				n += int(c)
			}
			return nil
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < int(limit) {
			return total, nil
		}
	}
}

// Wallet returns the caller's balances (strongly consistent: read from PostgreSQL, PRD 13.3).
func (s *Service) Wallet(ctx context.Context, userID string) (oapi.Wallet, error) {
	rows, err := ledgerdb.New(s.Pool).UserBalances(ctx, &userID)
	if err != nil {
		return oapi.Wallet{}, err
	}
	w := oapi.Wallet{UpdatedAt: s.Clock.Now().UTC()}
	var latest time.Time
	for _, r := range rows {
		switch AccountKind(r.Kind) {
		case KindAvailable:
			w.Available = oapi.Points(r.Balance)
		case KindFrozen:
			w.Frozen = oapi.Points(r.Balance)
		}
		if r.UpdatedAt.After(latest) {
			latest = r.UpdatedAt
		}
	}
	if !latest.IsZero() {
		w.UpdatedAt = latest.UTC()
	}
	fee, pct, err := s.bountyFees(ctx)
	if err != nil {
		return oapi.Wallet{}, err
	}
	w.BountyFees = alloc(w.BountyFees)
	w.BountyFees.PublishFee, w.BountyFees.CompensationPercent = oapi.Points(fee), int(pct)
	return w, nil
}

// bountyFees reads the publish fee and the compensation hold percent of a mode=human bounty (the sum of the three
// payout shares, 10 + 9 + 1 = 20 by the seed; the hold is floor(reward × percent / 100)). Wallet runs no transaction,
// so the params reads take no second connection inside one.
func (s *Service) bountyFees(ctx context.Context) (fee, pct int64, err error) {
	if fee, err = s.Params.Int(ctx, ParamBountyPublishFee); err != nil {
		return 0, 0, err
	}
	for _, k := range []string{ParamCompensationPctTaker, ParamCompensationPctArbiters, ParamCompensationPctPlatform} {
		v, err := s.Params.Int(ctx, k)
		if err != nil {
			return 0, 0, err
		}
		pct += v
	}
	return fee, pct, nil
}

// alloc returns a new zero value of the type p points to (the generated Wallet.bounty_fees is an anonymous struct).
func alloc[T any](_ *T) *T { return new(T) }

// ListLedger returns the caller's entries, newest first (docs/conventions.md §5 paging).
func (s *Service) ListLedger(ctx context.Context, userID string, page, size int) (oapi.LedgerPage, error) {
	if page < 1 || page > maxPage || size < 1 || size > maxPageSize {
		return oapi.LedgerPage{}, fmt.Errorf("paging out of range: page %d size %d", page, size)
	}
	q := ledgerdb.New(s.Pool)
	total, err := q.CountUserEntries(ctx, &userID)
	if err != nil {
		return oapi.LedgerPage{}, err
	}
	rows, err := q.ListUserEntries(ctx, ledgerdb.ListUserEntriesParams{
		UserID: &userID, Lim: int32(size), Off: (int32(page) - 1) * int32(size), //nolint:gosec // page <= maxPage, checked above
	})
	if err != nil {
		return oapi.LedgerPage{}, err
	}
	items := make([]oapi.LedgerEntryView, 0, len(rows))
	for _, r := range rows {
		items = append(items, oapi.LedgerEntryView{
			Id: r.ID, TxnId: r.TxnID, BizType: r.BizType, RefType: r.RefType, RefId: r.RefID,
			AccountKind: oapi.LedgerEntryViewAccountKind(r.AccountKind), Direction: oapi.LedgerEntryViewDirection(r.Direction),
			Amount: oapi.Points(r.Amount), Description: Describe(r.BizKey), CreatedAt: r.CreatedAt.UTC(),
		})
	}
	t := int(total)
	return oapi.LedgerPage{Items: items, Page: page, PageSize: size, Total: &t, HasMore: int64(page*size) < total}, nil
}

// Paging bounds (docs/conventions.md §5). The handler rejects anything outside them with 400.
const (
	maxPage     = 10000
	maxPageSize = 50
)

// Describe turns a posting key into the Chinese line shown in the wallet.
func Describe(bizKey string) string {
	parts := strings.Split(bizKey, ":")
	if len(parts) != 3 {
		return "积分变动"
	}
	switch parts[0] + ":" + parts[2] {
	case "topup:credit":
		return "充值入账"
	case "bounty:publish":
		return "发布悬赏（冻结赏金和补偿保证金，扣发布费）"
	case "bounty:settle":
		return "悬赏结算"
	case "bounty:refund":
		return "悬赏退款"
	case "tip:pay":
		return "证据打赏"
	case "shop:pay":
		return "积分商城兑换"
	case "bounty:hold_release":
		return "补偿保证金解冻"
	}
	return "积分变动"
}

type topupOrder struct {
	ID, UserID string
	AmountCNY  int32
	Points     int64
	Status     string
	GatewayRef *string
	ExpiresAt  time.Time
	PaidAt     *time.Time
	TxnID      *string
}

func topupRow[T ledgerdb.GetTopupOrderRow | ledgerdb.LockTopupOrderRow | ledgerdb.InsertTopupOrderRow](r T) topupOrder {
	x := ledgerdb.GetTopupOrderRow(r)
	return topupOrder{
		ID: x.ID, UserID: x.UserID, AmountCNY: x.AmountCny, Points: x.Points, Status: x.Status,
		GatewayRef: x.GatewayRef, ExpiresAt: x.ExpiresAt, PaidAt: x.PaidAt, TxnID: x.TxnID,
	}
}

func (s *Service) view(o topupOrder) oapi.TopupOrder {
	return oapi.TopupOrder{
		Id: o.ID, AmountCny: int(o.AmountCNY), Points: oapi.Points(o.Points), Status: oapi.TopupOrderStatus(o.Status),
		PayUrl: strings.TrimRight(s.PayURL, "/") + "/" + o.ID, ExpiresAt: o.ExpiresAt.UTC(),
	}
}
