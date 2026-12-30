package invariants

import (
	"context"
	"fmt"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

// DefaultRegistry returns the built-in read-only invariant checks.
func DefaultRegistry() map[string]domain.Invariant {
	list := []domain.Invariant{
		OneOrderPerCheckout{},
		OneChargePerCheckout{},
		InventoryConsistent{},
		PaymentOrderReconciled{},
	}
	reg := make(map[string]domain.Invariant, len(list))
	for _, inv := range list {
		reg[inv.Name()] = inv
	}
	return reg
}

// SnapshotInventory reads current product stock using the read-only PostgreSQL role.
func SnapshotInventory(ctx context.Context, checkoutDBURL string) (map[string]int64, error) {
	pool, err := OpenReadOnlyPool(ctx, checkoutDBURL)
	if err != nil {
		return nil, err
	}
	defer pool.Close()

	rows, err := pool.Query(ctx, `SELECT product_id, stock FROM inventory ORDER BY product_id`)
	if err != nil {
		return nil, fmt.Errorf("snapshot inventory: %w", err)
	}
	defer rows.Close()

	out := make(map[string]int64)
	for rows.Next() {
		var pid string
		var stock int64
		if err := rows.Scan(&pid, &stock); err != nil {
			return nil, fmt.Errorf("scan inventory row: %w", err)
		}
		out[pid] = stock
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate inventory rows: %w", err)
	}
	return out, nil
}

// EvaluateWithSettle polls all configured invariants until they all PASS or settleTimeout elapses.
// It opens read-only pools once and reuses them across all poll ticks.
func EvaluateWithSettle(
	ctx context.Context,
	reg map[string]domain.Invariant,
	names []string,
	ev domain.Evidence,
	settleTimeout time.Duration,
) []domain.InvariantResult {
	if ev.CheckoutPool == nil && ev.CheckoutDBURL != "" {
		p, err := OpenReadOnlyPool(ctx, ev.CheckoutDBURL)
		if err != nil {
			return poolInitErrorResults(names, "open checkout read-only pool", err)
		}
		ev.CheckoutPool = p
		defer p.Close()
	}
	if ev.PaymentPool == nil && ev.PaymentDBURL != "" {
		p, err := OpenReadOnlyPool(ctx, ev.PaymentDBURL)
		if err != nil {
			return poolInitErrorResults(names, "open payment read-only pool", err)
		}
		ev.PaymentPool = p
		defer p.Close()
	}

	deadline := time.Now().Add(settleTimeout)
	var last []domain.InvariantResult

	for {
		last = evaluateOnce(ctx, reg, names, ev)
		verdict, _ := domain.OverallVerdict(last)
		if verdict == domain.VerdictPass || time.Now().After(deadline) || ctx.Err() != nil {
			return last
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func poolInitErrorResults(names []string, prefix string, err error) []domain.InvariantResult {
	msg := fmt.Sprintf("%s: %s", prefix, telemetry.SafeError(err))
	results := make([]domain.InvariantResult, 0, len(names))
	for _, name := range names {
		results = append(results, domain.InvariantResult{
			Name:    name,
			Verdict: domain.VerdictError,
			Message: msg,
		})
	}
	return results
}

func evaluateOnce(ctx context.Context, reg map[string]domain.Invariant, names []string, ev domain.Evidence) []domain.InvariantResult {
	results := make([]domain.InvariantResult, 0, len(names))
	for _, name := range names {
		inv, ok := reg[name]
		if !ok {
			results = append(results, domain.InvariantResult{
				Name:    name,
				Verdict: domain.VerdictError,
				Message: fmt.Sprintf("unknown invariant %q", name),
			})
			continue
		}
		res, err := inv.Check(ctx, ev)
		if err != nil {
			results = append(results, domain.InvariantResult{
				Name:    name,
				Verdict: domain.VerdictError,
				Message: err.Error(),
			})
			continue
		}
		results = append(results, res)
	}
	return results
}
