package invariants

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
)

func TestOverallVerdictPrecedence(t *testing.T) {
	cases := []struct {
		name     string
		results  []domain.InvariantResult
		wantV    domain.Verdict
		wantCode int
	}{
		{
			name:     "empty is inconclusive",
			results:  nil,
			wantV:    domain.VerdictInconclusive,
			wantCode: domain.ExitInconclusive,
		},
		{
			name: "error beats fail",
			results: []domain.InvariantResult{
				{Name: "a", Verdict: domain.VerdictFail},
				{Name: "b", Verdict: domain.VerdictError},
			},
			wantV:    domain.VerdictError,
			wantCode: domain.ExitInfraError,
		},
		{
			name: "fail beats inconclusive and pass",
			results: []domain.InvariantResult{
				{Name: "a", Verdict: domain.VerdictPass},
				{Name: "b", Verdict: domain.VerdictInconclusive},
				{Name: "c", Verdict: domain.VerdictFail},
			},
			wantV:    domain.VerdictFail,
			wantCode: domain.ExitInvariant,
		},
		{
			name: "pass with skipped passes",
			results: []domain.InvariantResult{
				{Name: "a", Verdict: domain.VerdictPass},
				{Name: "b", Verdict: domain.VerdictSkipped},
			},
			wantV:    domain.VerdictPass,
			wantCode: domain.ExitPass,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, code := domain.OverallVerdict(tc.results)
			if v != tc.wantV || code != tc.wantCode {
				t.Fatalf("got (%s, %d), want (%s, %d)", v, code, tc.wantV, tc.wantCode)
			}
		})
	}
}

func TestValidateSingleStatement(t *testing.T) {
	if err := ValidateSingleStatement("SELECT ';' FROM orders;"); err != nil {
		t.Fatalf("expected valid quoted semicolon query, got %v", err)
	}
	if err := ValidateSingleStatement("SELECT $$a;b$$ FROM orders;"); err != nil {
		t.Fatalf("expected valid dollar-quoted semicolon query, got %v", err)
	}
	if err := ValidateSingleStatement("SELECT 1 -- comment;\n"); err != nil {
		t.Fatalf("expected comment semicolon to be ignored, got %v", err)
	}
	if err := ValidateSingleStatement(`SELECT E'a\''; SELECT 2`); err == nil {
		t.Fatal("expected E-string bypass multi-statement SQL to be rejected")
	}
	if err := ValidateSingleStatement(`SELECT "a$$" ; SELECT 2`); err == nil {
		t.Fatal("expected double-quoted dollar-tag bypass multi-statement SQL to be rejected")
	}
	if err := ValidateSingleStatement(`SELECT /* /* */ $$ */ ; SELECT 2`); err == nil {
		t.Fatal("expected nested block comment bypass multi-statement SQL to be rejected")
	}
	if err := ValidateSingleStatement(`SELECT a$b$c; SELECT 2`); err == nil {
		t.Fatal("expected mid-identifier dollar sign not to open dollar-quoted block")
	}
	if err := ValidateSingleStatement("SELECT 1; DROP TABLE orders"); err == nil {
		t.Fatal("expected multi-statement SQL to be rejected")
	}
}

func TestReconcileOrdersAndCharges(t *testing.T) {
	okOrder := OrderRow{ID: "o1", IdempotencyKey: "k1", AmountMinor: 50000, Currency: "INR", ChargeID: "c1", Status: "COMPLETED"}
	okCharge := ChargeRow{ID: "c1", ReferenceID: "k1", AmountMinor: 50000, Currency: "INR", Status: "succeeded"}

	if res := ReconcileOrdersAndCharges([]OrderRow{okOrder}, []ChargeRow{okCharge}); res.Verdict != domain.VerdictPass {
		t.Fatalf("expected PASS, got %+v", res)
	}

	swappedOrder := OrderRow{ID: "o1", IdempotencyKey: "k1", AmountMinor: 50000, Currency: "INR", ChargeID: "c1", Status: "COMPLETED"}
	swappedCharge := ChargeRow{ID: "c1", ReferenceID: "k-other", AmountMinor: 50000, Currency: "INR", Status: "succeeded"}
	if res := ReconcileOrdersAndCharges([]OrderRow{swappedOrder}, []ChargeRow{swappedCharge}); res.Verdict != domain.VerdictFail {
		t.Fatalf("expected FAIL for mismatched reference_id, got %+v", res)
	}

	orphan := ChargeRow{ID: "c2", ReferenceID: "k1", AmountMinor: 50000, Currency: "INR", Status: "succeeded"}
	res := ReconcileOrdersAndCharges([]OrderRow{okOrder}, []ChargeRow{okCharge, orphan})
	if res.Verdict != domain.VerdictFail || !strings.Contains(res.Message, "orphan") {
		t.Fatalf("expected orphan FAIL, got %+v", res)
	}

	mismatch := OrderRow{ID: "o1", IdempotencyKey: "k1", AmountMinor: 40000, Currency: "INR", ChargeID: "c1", Status: "COMPLETED"}
	res = ReconcileOrdersAndCharges([]OrderRow{mismatch}, []ChargeRow{okCharge})
	if res.Verdict != domain.VerdictFail || !strings.Contains(res.Message, "amount/currency") {
		t.Fatalf("expected amount mismatch FAIL, got %+v", res)
	}
}

func TestUnknownInvariantReturnsError(t *testing.T) {
	res := EvaluateWithSettle(context.Background(), DefaultRegistry(), []string{"does_not_exist"}, domain.Evidence{}, 10*time.Millisecond)
	if len(res) != 1 || res[0].Verdict != domain.VerdictError {
		t.Fatalf("expected ERROR for unknown invariant, got %+v", res)
	}
}

func TestErrorResultRedactsDSNPassword(t *testing.T) {
	res := errorResult("one_order_per_checkout", time.Now(), errors.New("connect failed: postgres://ro:secretpw@db:5432/app"))
	if strings.Contains(res.Message, "secretpw") {
		t.Fatalf("DSN password leaked in invariant error result: %q", res.Message)
	}
}

func TestEvaluateWithSettleFailsFastOnPoolInitError(t *testing.T) {
	start := time.Now()
	res := EvaluateWithSettle(context.Background(), DefaultRegistry(), []string{"one_order_per_checkout"}, domain.Evidence{
		CheckoutDBURL: "postgres://ro:badsecret@127.0.0.1:invalidport/db",
	}, 2*time.Second)
	if len(res) != 1 || res[0].Verdict != domain.VerdictError {
		t.Fatalf("expected immediate ERROR verdict, got %+v", res)
	}
	if strings.Contains(res[0].Message, "badsecret") {
		t.Fatalf("password leaked in pool init error: %q", res[0].Message)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("expected fail-fast without settle retry storm, took %s", time.Since(start))
	}
}
