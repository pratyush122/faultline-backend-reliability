package invariants

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateReadOnlyInvariantSQL(t *testing.T) {
	valid := []string{
		`SELECT COUNT(*) FROM orders WHERE amount_minor < 0`,
		`WITH dup AS (SELECT idempotency_key FROM orders GROUP BY 1 HAVING COUNT(*) > 1) SELECT COUNT(*) FROM dup;`,
		`SELECT COUNT(*) FROM orders WHERE status = 'drop; delete from orders'`,
		`/* leading comment */ SELECT COUNT(*) FROM inventory WHERE stock < 0`,
	}
	for _, q := range valid {
		if err := ValidateReadOnlyInvariantSQL(q); err != nil {
			t.Errorf("expected valid read-only SQL %q, got error: %v", q, err)
		}
	}

	invalid := []string{
		``,
		`DELETE FROM orders`,
		`UPDATE inventory SET stock = 10`,
		`SELECT COUNT(*) FROM orders; DROP TABLE orders`,
		`SELECT COUNT(*) FROM orders FOR UPDATE`,
		`SELECT COUNT(*) FROM orders FOR KEY SHARE`,
		`SELECT pg_sleep(10)`,
		`SELECT "pg_sleep"(10)`,
		`SELECT "SET_CONFIG"('statement_timeout','0',false)`,
		`SELECT pg_sleep_for('5 seconds')`,
		`SELECT pg_sleep_until(now())`,
		`SELECT pg_advisory_lock(1)`,
		`SELECT pg_advisory_xact_lock(1)`,
		`SELECT pg_try_advisory_lock(1)`,
		`SELECT query_to_xml('SELECT 1', true, false, '')`,
		`SELECT table_to_xml('orders', true, false, '')`,
		`SELECT database_to_xml(true, false, '')`,
		`SELECT lo_get(1)`,
		`SELECT lo_put(1, 0, '\x00')`,
		`SELECT pg_stat_reset()`,
		`SELECT pg_export_snapshot()`,
		`SELECT pg_read_file('/etc/passwd')`,
		`SELECT "pg_read_file"('/etc/passwd')`,
		`SELECT * INTO backup_orders FROM orders`,
		`SELECT nextval('seq_id')`,
		`SELECT "nextval"('seq_id')`,
		`SELECT a$b$ FROM orders; SELECT "pg_sleep"(10)`,
		`WITH x AS (DELETE FROM orders RETURNING *) SELECT COUNT(*) FROM x`,
		`SELECT dblink('dbname=other', 'select 1')`,
	}
	for _, q := range invalid {
		if err := ValidateReadOnlyInvariantSQL(q); err == nil {
			t.Errorf("expected invalid SQL %q to be rejected", q)
		}
	}
}

func TestEvaluateCustomSQLScalarRefusesUnapproved(t *testing.T) {
	res := EvaluateCustomSQLScalar(context.Background(), "postgresql://127.0.0.1:5432/db", CustomInvariantSpec{
		Name:             "unapproved-check",
		QuerySQL:         "SELECT COUNT(*) FROM orders",
		ExpectedOperator: "eq_zero",
		Status:           "pending_review",
	})
	if res.Verdict != "ERROR" || res.Message != ErrUnapprovedInvariant.Error() {
		t.Fatalf("expected ErrUnapprovedInvariant, got verdict=%s msg=%q", res.Verdict, res.Message)
	}
}

func TestSuggestFromSchemaCheckout(t *testing.T) {
	schema := DatabaseSchema{
		Tables: []SchemaTable{
			{
				Schema: "public",
				Name:   "inventory",
				Columns: []SchemaColumn{
					{Name: "product_id", DataType: "text", IsPrimary: true},
					{Name: "stock", DataType: "integer"},
					{Name: "unit_price_minor", DataType: "bigint"},
				},
			},
			{
				Schema: "public",
				Name:   "checkout_requests",
				Columns: []SchemaColumn{
					{Name: "idempotency_key", DataType: "text", IsPrimary: true},
					{Name: "status", DataType: "text"},
					{Name: "order_id", DataType: "uuid", IsNullable: true},
					{Name: "charge_id", DataType: "uuid", IsNullable: true},
					{Name: "amount_minor", DataType: "bigint"},
				},
			},
			{
				Schema: "public",
				Name:   "orders",
				Columns: []SchemaColumn{
					{Name: "id", DataType: "uuid", IsPrimary: true},
					{Name: "idempotency_key", DataType: "text", IsNullable: true},
					{Name: "amount_minor", DataType: "bigint"},
				},
			},
		},
	}

	got := SuggestFromSchema(schema)
	if len(got) < 6 {
		t.Fatalf("expected at least 6 suggestions, got %d", len(got))
	}
	names := make(map[string]bool)
	for _, s := range got {
		names[s.Name] = true
		if s.Status != "pending_review" {
			t.Fatalf("suggestion %s must start pending_review, got %s", s.Name, s.Status)
		}
		if s.Source != "schema_heuristic" {
			t.Fatalf("unexpected source %s", s.Source)
		}
		if err := ValidateReadOnlyInvariantSQL(s.QuerySQL); err != nil {
			t.Fatalf("suggestion %s emitted invalid SQL: %v", s.Name, err)
		}
	}
	for _, want := range []string{
		"inventory_stock_non_negative",
		"orders_unique_idempotency_key",
		"checkout_requests_completed_has_order",
		"checkout_requests_confirmed_has_charge",
		"checkout_requests_no_orphan_order_id",
	} {
		if !names[want] {
			t.Errorf("missing expected heuristic suggestion %q", want)
		}
	}
}

func TestSuggestWithLLMFiltersUnsafeAndForcesPendingReview(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		payload := map[string]any{
			"choices": []map[string]any{
				{
					"message": map[string]string{
						"content": `[{"name":"safe_orders_check","description":"ok","category":"order","query_sql":"SELECT COUNT(*) FROM orders WHERE amount_minor < 0","expected_operator":"eq_zero","status":"approved","rationale":"no negative orders"},{"name":"evil_drop","description":"bad","category":"integrity","query_sql":"DROP TABLE orders","expected_operator":"eq_zero","status":"approved","rationale":"bad"}]`,
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer srv.Close()

	got, err := SuggestWithLLM(context.Background(), LLMConfig{
		Endpoint: srv.URL,
		Model:    "test-model",
	}, DatabaseSchema{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected exactly 1 safe suggestion, got %d", len(got))
	}
	if got[0].Name != "safe_orders_check" || got[0].Status != "pending_review" || got[0].Source != "llm_suggested" {
		t.Fatalf("unexpected suggestion fields: %+v", got[0])
	}
	if err := ValidateReadOnlyInvariantSQL(got[0].QuerySQL); err != nil {
		t.Fatalf("safe suggestion failed SQL check: %v", err)
	}
}

func TestSuggestFromSchemaMixedCaseAndCrossSchema(t *testing.T) {
	schema := DatabaseSchema{
		Tables: []SchemaTable{
			{
				Schema: "s1",
				Name:   "ledger",
				Columns: []SchemaColumn{
					{Name: "Debit", DataType: "bigint"},
					{Name: "Credit", DataType: "bigint"},
					{Name: "Status", DataType: "text"},
					{Name: "Order_ID", DataType: "uuid"},
					{Name: "Charge_ID", DataType: "uuid"},
				},
			},
			{
				Schema: "s2",
				Name:   "ledger",
				Columns: []SchemaColumn{
					{Name: "debit", DataType: "bigint"},
					{Name: "credit", DataType: "bigint"},
				},
			},
		},
	}
	got := SuggestFromSchema(schema)
	balCount := 0
	for _, s := range got {
		if s.Name == "ledger_double_entry_balanced" {
			balCount++
		}
		if s.Name == "ledger_double_entry_balanced" && strings.Contains(s.QuerySQL, `"s1"."ledger"`) {
			if !strings.Contains(s.QuerySQL, `"Debit"`) || !strings.Contains(s.QuerySQL, `"Credit"`) {
				t.Fatalf("expected actual mixed-case quoted column names, got %s", s.QuerySQL)
			}
		}
		if s.Name == "ledger_completed_has_order" {
			if !strings.Contains(s.QuerySQL, `"Status"`) || !strings.Contains(s.QuerySQL, `"Order_ID"`) {
				t.Fatalf("expected actual mixed-case Status/Order_ID quoting, got %s", s.QuerySQL)
			}
		}
		if s.Name == "ledger_confirmed_has_charge" {
			if !strings.Contains(s.QuerySQL, `"Status"`) || !strings.Contains(s.QuerySQL, `"Charge_ID"`) {
				t.Fatalf("expected actual mixed-case Status/Charge_ID quoting, got %s", s.QuerySQL)
			}
		}
	}
	if balCount != 2 {
		t.Fatalf("expected 2 ledger_double_entry_balanced suggestions across s1 and s2, got %d", balCount)
	}
}

func TestSuggestWithLLMRejectsNonHTTPSNonHTTPAndRedactsErrors(t *testing.T) {
	if _, err := SuggestWithLLM(context.Background(), LLMConfig{Endpoint: "file://localhost/etc/passwd", Model: "m"}, DatabaseSchema{}); err == nil {
		t.Fatal("expected file://localhost to be rejected")
	}
	if _, err := SuggestWithLLM(context.Background(), LLMConfig{Endpoint: "http://example.com/v1/chat", Model: "m"}, DatabaseSchema{}); err == nil {
		t.Fatal("expected non-loopback http:// to be rejected")
	}
	_, err := SuggestWithLLM(context.Background(), LLMConfig{Endpoint: "http://127.0.0.1:1/?api_key=supersecretkey&token=tok", Model: "m"}, DatabaseSchema{})
	if err == nil {
		t.Fatal("expected connection error")
	}
	if strings.Contains(err.Error(), "supersecretkey") {
		t.Fatalf("API key leaked in LLM error: %q", err.Error())
	}
}

func TestEvaluateCustomSQLScalarRedactsDBError(t *testing.T) {
	res := EvaluateCustomSQLScalar(context.Background(), "postgres://ro:mysecretpw@127.0.0.1:bad/db", CustomInvariantSpec{
		Name:             "safe-err",
		QuerySQL:         "SELECT COUNT(*) FROM orders",
		ExpectedOperator: "eq_zero",
		Status:           "approved",
	})
	if res.Verdict != "ERROR" {
		t.Fatalf("expected ERROR, got %+v", res)
	}
	if strings.Contains(res.Message, "mysecretpw") {
		t.Fatalf("DB password leaked in EvaluateCustomSQLScalar error: %q", res.Message)
	}
}
