package invariants

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

// OrderRow is the minimal order projection needed for reconciliation checks.
type OrderRow struct {
	ID             string
	IdempotencyKey string
	ProductID      string
	Quantity       int64
	AmountMinor    int64
	Currency       string
	ChargeID       string
	Status         string
}

// ChargeRow is the minimal payment-ledger projection needed for reconciliation checks.
type ChargeRow struct {
	ID          string
	ReferenceID string
	AmountMinor int64
	Currency    string
	Status      string
}

// OneOrderPerCheckout verifies no logical checkout key produces multiple orders.
type OneOrderPerCheckout struct{}

func (OneOrderPerCheckout) Name() string { return "one_order_per_checkout" }

func (OneOrderPerCheckout) Check(ctx context.Context, ev domain.Evidence) (domain.InvariantResult, error) {
	start := time.Now()
	pool, closeFn, err := acquirePool(ctx, ev.CheckoutPool, ev.CheckoutDBURL)
	if err != nil {
		return errorResult("one_order_per_checkout", start, err), nil
	}
	defer closeFn()

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return errorResult("one_order_per_checkout", start, err), nil
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const dupSQL = `
		SELECT COALESCE(idempotency_key, '<missing>'), COUNT(*)
		FROM orders
		GROUP BY idempotency_key
		HAVING COUNT(*) > 1 OR idempotency_key IS NULL
		ORDER BY 1
	`
	rows, err := tx.Query(ctx, dupSQL)
	if err != nil {
		return errorResult("one_order_per_checkout", start, err), nil
	}
	defer rows.Close()

	dups := make(map[string]int64)
	for rows.Next() {
		var key string
		var cnt int64
		if err := rows.Scan(&key, &cnt); err != nil {
			return errorResult("one_order_per_checkout", start, err), nil
		}
		dups[key] = cnt
	}
	if err := rows.Err(); err != nil {
		return errorResult("one_order_per_checkout", start, err), nil
	}
	rows.Close()

	var totalOrders int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM orders`).Scan(&totalOrders); err != nil {
		return errorResult("one_order_per_checkout", start, err), nil
	}

	if len(dups) > 0 {
		keys := make([]string, 0, len(dups))
		for k := range dups {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return domain.InvariantResult{
			Name:       "one_order_per_checkout",
			Verdict:    domain.VerdictFail,
			Expected:   "at most 1 order per idempotency_key",
			Actual:     fmt.Sprintf("%d duplicate idempotency key(s) found", len(dups)),
			Message:    "duplicate orders detected for the same logical checkout key",
			Evidence:   map[string]any{"duplicate_keys": dups, "total_orders": totalOrders, "first_key": keys[0]},
			DurationMS: time.Since(start).Milliseconds(),
		}, nil
	}

	if ev.SucceededHTTPCount > 0 && totalOrders == 0 {
		return domain.InvariantResult{
			Name:       "one_order_per_checkout",
			Verdict:    domain.VerdictInconclusive,
			Expected:   fmt.Sprintf("orders persisted for %d succeeded request(s)", ev.SucceededHTTPCount),
			Actual:     "0 orders in database",
			Message:    "HTTP request reported success but no orders were found",
			DurationMS: time.Since(start).Milliseconds(),
		}, nil
	}

	return domain.InvariantResult{
		Name:       "one_order_per_checkout",
		Verdict:    domain.VerdictPass,
		Expected:   "at most 1 order per idempotency_key",
		Actual:     fmt.Sprintf("%d order(s), 0 duplicate keys", totalOrders),
		Evidence:   map[string]any{"total_orders": totalOrders},
		DurationMS: time.Since(start).Milliseconds(),
	}, nil
}

// OneChargePerCheckout verifies no logical checkout key produces multiple succeeded charges.
type OneChargePerCheckout struct{}

func (OneChargePerCheckout) Name() string { return "one_charge_per_checkout" }

func (OneChargePerCheckout) Check(ctx context.Context, ev domain.Evidence) (domain.InvariantResult, error) {
	start := time.Now()
	pool, closeFn, err := acquirePool(ctx, ev.PaymentPool, ev.PaymentDBURL)
	if err != nil {
		return errorResult("one_charge_per_checkout", start, err), nil
	}
	defer closeFn()

	const dupSQL = `
		SELECT COALESCE(reference_id, '<missing>'), COUNT(*)
		FROM charges
		WHERE status = 'succeeded'
		GROUP BY reference_id
		HAVING COUNT(*) > 1 OR reference_id IS NULL
		ORDER BY 1
	`
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return errorResult("one_charge_per_checkout", start, err), nil
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, dupSQL)
	if err != nil {
		return errorResult("one_charge_per_checkout", start, err), nil
	}
	defer rows.Close()

	dups := make(map[string]int64)
	for rows.Next() {
		var ref string
		var cnt int64
		if err := rows.Scan(&ref, &cnt); err != nil {
			return errorResult("one_charge_per_checkout", start, err), nil
		}
		dups[ref] = cnt
	}
	if err := rows.Err(); err != nil {
		return errorResult("one_charge_per_checkout", start, err), nil
	}
	rows.Close()

	var totalSucceeded int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM charges WHERE status = 'succeeded'`).Scan(&totalSucceeded); err != nil {
		return errorResult("one_charge_per_checkout", start, err), nil
	}

	if len(dups) > 0 {
		return domain.InvariantResult{
			Name:       "one_charge_per_checkout",
			Verdict:    domain.VerdictFail,
			Expected:   "at most 1 succeeded charge per checkout reference_id",
			Actual:     fmt.Sprintf("%d duplicate charge group(s), %d total succeeded charge(s)", len(dups), totalSucceeded),
			Message:    "duplicate successful payment charges detected in independent ledger",
			Evidence:   map[string]any{"duplicate_references": dups, "total_succeeded_charges": totalSucceeded},
			DurationMS: time.Since(start).Milliseconds(),
		}, nil
	}

	if ev.SucceededHTTPCount > 0 && totalSucceeded == 0 {
		return domain.InvariantResult{
			Name:       "one_charge_per_checkout",
			Verdict:    domain.VerdictInconclusive,
			Expected:   fmt.Sprintf("succeeded charge for %d succeeded request(s)", ev.SucceededHTTPCount),
			Actual:     "0 succeeded charges in ledger",
			Message:    "HTTP request reported success but no succeeded charges were found",
			DurationMS: time.Since(start).Milliseconds(),
		}, nil
	}

	return domain.InvariantResult{
		Name:       "one_charge_per_checkout",
		Verdict:    domain.VerdictPass,
		Expected:   "at most 1 succeeded charge per checkout reference_id",
		Actual:     fmt.Sprintf("%d succeeded charge(s), 0 duplicates", totalSucceeded),
		Evidence:   map[string]any{"total_succeeded_charges": totalSucceeded},
		DurationMS: time.Since(start).Milliseconds(),
	}, nil
}

// InventoryConsistent verifies stock is never negative and matches completed order deductions.
type InventoryConsistent struct{}

func (InventoryConsistent) Name() string { return "inventory_consistent" }

func (InventoryConsistent) Check(ctx context.Context, ev domain.Evidence) (domain.InvariantResult, error) {
	start := time.Now()
	if len(ev.InitialInventory) == 0 {
		return domain.InvariantResult{
			Name:       "inventory_consistent",
			Verdict:    domain.VerdictInconclusive,
			Expected:   "initial inventory snapshot available",
			Actual:     "empty initial inventory snapshot",
			Message:    "cannot verify inventory deductions without initial snapshot",
			DurationMS: time.Since(start).Milliseconds(),
		}, nil
	}
	pool, closeFn, err := acquirePool(ctx, ev.CheckoutPool, ev.CheckoutDBURL)
	if err != nil {
		return errorResult("inventory_consistent", start, err), nil
	}
	defer closeFn()

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return errorResult("inventory_consistent", start, err), nil
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const invSQL = `SELECT product_id, stock FROM inventory ORDER BY product_id`
	invRows, err := tx.Query(ctx, invSQL)
	if err != nil {
		return errorResult("inventory_consistent", start, err), nil
	}
	defer invRows.Close()

	currentStock := make(map[string]int64)
	var negative []string
	for invRows.Next() {
		var pid string
		var stock int64
		if err := invRows.Scan(&pid, &stock); err != nil {
			return errorResult("inventory_consistent", start, err), nil
		}
		currentStock[pid] = stock
		if stock < 0 {
			negative = append(negative, fmt.Sprintf("%s=%d", pid, stock))
		}
	}
	if err := invRows.Err(); err != nil {
		return errorResult("inventory_consistent", start, err), nil
	}
	invRows.Close()

	soldRows, err := tx.Query(ctx, `SELECT product_id, COALESCE(SUM(quantity), 0) FROM orders WHERE status = 'COMPLETED' GROUP BY product_id`)
	if err != nil {
		return errorResult("inventory_consistent", start, err), nil
	}
	defer soldRows.Close()

	sold := make(map[string]int64)
	for soldRows.Next() {
		var pid string
		var qty int64
		if err := soldRows.Scan(&pid, &qty); err != nil {
			return errorResult("inventory_consistent", start, err), nil
		}
		sold[pid] = qty
	}
	if err := soldRows.Err(); err != nil {
		return errorResult("inventory_consistent", start, err), nil
	}

	if len(negative) > 0 {
		return domain.InvariantResult{
			Name:       "inventory_consistent",
			Verdict:    domain.VerdictFail,
			Expected:   "inventory >= 0 and matches completed orders",
			Actual:     fmt.Sprintf("negative stock: %v", negative),
			Message:    "inventory oversell detected",
			Evidence:   map[string]any{"current_stock": currentStock, "sold": sold},
			DurationMS: time.Since(start).Milliseconds(),
		}, nil
	}

	mismatches := make(map[string]string)
	for pid, initial := range ev.InitialInventory {
		cur, ok := currentStock[pid]
		if !ok {
			mismatches[pid] = "product missing from inventory"
			continue
		}
		want := initial - sold[pid]
		if cur != want {
			mismatches[pid] = fmt.Sprintf("expected stock %d (initial %d - sold %d), got %d", want, initial, sold[pid], cur)
		}
	}
	for pid := range currentStock {
		if _, ok := ev.InitialInventory[pid]; !ok {
			mismatches[pid] = "product absent from initial inventory snapshot"
		}
	}
	for pid := range sold {
		if _, ok := ev.InitialInventory[pid]; !ok {
			mismatches[pid] = "sold product absent from initial inventory snapshot"
		}
	}
	if len(mismatches) > 0 {
		return domain.InvariantResult{
			Name:       "inventory_consistent",
			Verdict:    domain.VerdictFail,
			Expected:   "current_stock == initial_stock - completed_order_quantity",
			Actual:     fmt.Sprintf("%d product mismatch(es)", len(mismatches)),
			Message:    "inventory deduction does not match completed orders",
			Evidence:   map[string]any{"mismatches": mismatches, "current_stock": currentStock, "sold": sold},
			DurationMS: time.Since(start).Milliseconds(),
		}, nil
	}

	return domain.InvariantResult{
		Name:       "inventory_consistent",
		Verdict:    domain.VerdictPass,
		Expected:   "inventory >= 0 and matches completed orders",
		Actual:     "all product counts consistent",
		Evidence:   map[string]any{"current_stock": currentStock, "sold": sold},
		DurationMS: time.Since(start).Milliseconds(),
	}, nil
}

// PaymentOrderReconciled verifies 1-to-1 consistency between completed orders and succeeded charges.
type PaymentOrderReconciled struct{}

func (PaymentOrderReconciled) Name() string { return "payment_order_reconciled" }

func (PaymentOrderReconciled) Check(ctx context.Context, ev domain.Evidence) (domain.InvariantResult, error) {
	start := time.Now()
	cPool, cClose, err := acquirePool(ctx, ev.CheckoutPool, ev.CheckoutDBURL)
	if err != nil {
		return errorResult("payment_order_reconciled", start, err), nil
	}
	defer cClose()

	pPool, pClose, err := acquirePool(ctx, ev.PaymentPool, ev.PaymentDBURL)
	if err != nil {
		return errorResult("payment_order_reconciled", start, err), nil
	}
	defer pClose()

	cTx, err := cPool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return errorResult("payment_order_reconciled", start, err), nil
	}
	defer func() { _ = cTx.Rollback(ctx) }()

	const ordersSQL = `SELECT id::text, COALESCE(idempotency_key,''), product_id, quantity, amount_minor, currency, COALESCE(charge_id::text,''), status FROM orders`
	oRows, err := cTx.Query(ctx, ordersSQL)
	if err != nil {
		return errorResult("payment_order_reconciled", start, err), nil
	}
	defer oRows.Close()

	var orders []OrderRow
	for oRows.Next() {
		var o OrderRow
		if err := oRows.Scan(&o.ID, &o.IdempotencyKey, &o.ProductID, &o.Quantity, &o.AmountMinor, &o.Currency, &o.ChargeID, &o.Status); err != nil {
			return errorResult("payment_order_reconciled", start, err), nil
		}
		orders = append(orders, o)
	}
	if err := oRows.Err(); err != nil {
		return errorResult("payment_order_reconciled", start, err), nil
	}
	oRows.Close()

	pTx, err := pPool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return errorResult("payment_order_reconciled", start, err), nil
	}
	defer func() { _ = pTx.Rollback(ctx) }()

	pRows, err := pTx.Query(ctx, `SELECT id::text, COALESCE(reference_id,''), amount_minor, currency, status FROM charges WHERE status = 'succeeded'`)
	if err != nil {
		return errorResult("payment_order_reconciled", start, err), nil
	}
	defer pRows.Close()

	var charges []ChargeRow
	for pRows.Next() {
		var c ChargeRow
		if err := pRows.Scan(&c.ID, &c.ReferenceID, &c.AmountMinor, &c.Currency, &c.Status); err != nil {
			return errorResult("payment_order_reconciled", start, err), nil
		}
		charges = append(charges, c)
	}
	if err := pRows.Err(); err != nil {
		return errorResult("payment_order_reconciled", start, err), nil
	}

	res := ReconcileOrdersAndCharges(orders, charges)
	res.DurationMS = time.Since(start).Milliseconds()
	return res, nil
}

// ReconcileOrdersAndCharges performs pure cross-system reconciliation for both runtime and unit tests.
func ReconcileOrdersAndCharges(orders []OrderRow, charges []ChargeRow) domain.InvariantResult {
	chargeByID := make(map[string]ChargeRow, len(charges))
	for _, c := range charges {
		if c.Status == "succeeded" {
			chargeByID[c.ID] = c
		}
	}

	usedCharges := make(map[string]string, len(orders))
	completedOrders := 0
	var problems []string
	for _, o := range orders {
		if o.Status != "COMPLETED" {
			continue
		}
		completedOrders++
		if o.ChargeID == "" {
			problems = append(problems, fmt.Sprintf("order %s has no charge_id", o.ID))
			continue
		}
		c, ok := chargeByID[o.ChargeID]
		if !ok {
			problems = append(problems, fmt.Sprintf("order %s references missing or non-succeeded charge %s", o.ID, o.ChargeID))
			continue
		}
		if o.IdempotencyKey != c.ReferenceID && (o.IdempotencyKey != "" || c.ReferenceID != "") {
			problems = append(problems, fmt.Sprintf("order %s idempotency_key (%s) != charge %s reference_id (%s)", o.ID, o.IdempotencyKey, c.ID, c.ReferenceID))
		}
		if c.AmountMinor != o.AmountMinor || c.Currency != o.Currency {
			problems = append(problems, fmt.Sprintf("order %s amount/currency (%d %s) != charge %s (%d %s)", o.ID, o.AmountMinor, o.Currency, c.ID, c.AmountMinor, c.Currency))
		}
		if prevOrder, dup := usedCharges[c.ID]; dup {
			problems = append(problems, fmt.Sprintf("charge %s linked to multiple orders (%s, %s)", c.ID, prevOrder, o.ID))
		}
		usedCharges[c.ID] = o.ID
	}

	for id := range chargeByID {
		if _, matched := usedCharges[id]; !matched {
			problems = append(problems, fmt.Sprintf("orphan succeeded charge %s has no completed order", id))
		}
	}

	if len(problems) > 0 {
		sort.Strings(problems)
		return domain.InvariantResult{
			Name:     "payment_order_reconciled",
			Verdict:  domain.VerdictFail,
			Expected: "every completed order matches exactly one succeeded charge with equal amount and currency",
			Actual:   fmt.Sprintf("%d reconciliation violation(s)", len(problems)),
			Message:  problems[0],
			Evidence: map[string]any{"violations": problems},
		}
	}
	return domain.InvariantResult{
		Name:     "payment_order_reconciled",
		Verdict:  domain.VerdictPass,
		Expected: "every completed order matches exactly one succeeded charge with equal amount and currency",
		Actual:   fmt.Sprintf("%d completed order(s) reconciled with %d charge(s)", completedOrders, len(chargeByID)),
	}
}

func acquirePool(ctx context.Context, existing any, dsn string) (*pgxpool.Pool, func(), error) {
	if p, ok := existing.(*pgxpool.Pool); ok && p != nil {
		return p, func() {}, nil
	}
	p, err := OpenReadOnlyPool(ctx, dsn)
	if err != nil {
		return nil, func() {}, err
	}
	return p, p.Close, nil
}

func errorResult(name string, start time.Time, err error) domain.InvariantResult {
	return domain.InvariantResult{
		Name:       name,
		Verdict:    domain.VerdictError,
		Message:    telemetry.SafeError(err),
		DurationMS: time.Since(start).Milliseconds(),
	}
}
