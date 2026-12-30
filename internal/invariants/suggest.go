package invariants

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

// SchemaColumn describes one column observed via information_schema (read-only).
type SchemaColumn struct {
	Name       string `json:"name"`
	DataType   string `json:"data_type"`
	IsNullable bool   `json:"is_nullable"`
	IsPrimary  bool   `json:"is_primary,omitempty"`
	IsUnique   bool   `json:"is_unique,omitempty"`
}

// SchemaTable describes one database table inspected for invariant suggestions.
type SchemaTable struct {
	Schema  string         `json:"schema"`
	Name    string         `json:"name"`
	Columns []SchemaColumn `json:"columns"`
}

// DatabaseSchema is the read-only structural summary passed to the heuristic/LLM suggester.
type DatabaseSchema struct {
	Tables []SchemaTable `json:"tables"`
}

// SuggestedInvariant represents a candidate read-only SQL check awaiting explicit human approval.
type SuggestedInvariant struct {
	Name              string `json:"name"`
	Description       string `json:"description"`
	Category          string `json:"category"`
	QuerySQL          string `json:"query_sql"`
	ExpectedOperator  string `json:"expected_operator"`
	Source            string `json:"source"` // "schema_heuristic" or "llm_suggested"
	Status            string `json:"status"` // Always "pending_review"
	Rationale         string `json:"rationale"`
	SchemaFingerprint string `json:"schema_fingerprint"`
}

// Fingerprint returns a deterministic SHA-256 hash of the sorted table/column metadata.
func (s DatabaseSchema) Fingerprint() string {
	tables := make([]SchemaTable, len(s.Tables))
	for i, t := range s.Tables {
		cols := make([]SchemaColumn, len(t.Columns))
		copy(cols, t.Columns)
		sort.Slice(cols, func(a, b int) bool { return cols[a].Name < cols[b].Name })
		tables[i] = SchemaTable{Schema: t.Schema, Name: t.Name, Columns: cols}
	}
	sort.Slice(tables, func(a, b int) bool {
		if tables[a].Schema != tables[b].Schema {
			return tables[a].Schema < tables[b].Schema
		}
		return tables[a].Name < tables[b].Name
	})
	raw, _ := json.Marshal(tables)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// InspectSchema introspects user tables in the target PostgreSQL schema via a read-only pool.
func InspectSchema(ctx context.Context, dbURL string, schemaName string) (DatabaseSchema, error) {
	if schemaName == "" {
		schemaName = "public"
	}
	if !sqlIdentRe.MatchString(schemaName) {
		return DatabaseSchema{}, fmt.Errorf("invalid schema name %q", schemaName)
	}
	pool, err := OpenReadOnlyPool(ctx, dbURL)
	if err != nil {
		return DatabaseSchema{}, err
	}
	defer pool.Close()

	rows, err := pool.Query(ctx, `
		WITH col_constraints AS (
			SELECT
				con.conrelid,
				att.attname AS column_name,
				BOOL_OR(con.contype = 'p') AS is_pk,
				BOOL_OR(con.contype = 'u') AS is_uq
			FROM pg_constraint con
			JOIN pg_class rel ON rel.oid = con.conrelid
			JOIN pg_namespace nsp ON nsp.oid = rel.relnamespace
			CROSS JOIN LATERAL unnest(con.conkey) AS ck(attnum)
			JOIN pg_attribute att ON att.attrelid = con.conrelid AND att.attnum = ck.attnum
			WHERE nsp.nspname = $1
			  AND con.contype IN ('p', 'u')
			GROUP BY con.conrelid, att.attname
		)
		SELECT
			c.table_schema,
			c.table_name,
			c.column_name,
			c.data_type,
			(c.is_nullable = 'YES') AS is_nullable,
			COALESCE(cc.is_pk, false) AS is_pk,
			COALESCE(cc.is_uq, false) AS is_uq
		FROM information_schema.columns c
		JOIN information_schema.tables t
		  ON t.table_schema = c.table_schema
		 AND t.table_name = c.table_name
		JOIN pg_namespace nsp
		  ON nsp.nspname = c.table_schema
		JOIN pg_class rel
		  ON rel.relnamespace = nsp.oid
		 AND rel.relname = c.table_name
		LEFT JOIN col_constraints cc
		  ON cc.conrelid = rel.oid
		 AND cc.column_name = c.column_name
		WHERE c.table_schema = $1
		  AND t.table_type = 'BASE TABLE'
		ORDER BY c.table_name, c.ordinal_position
	`, schemaName)
	if err != nil {
		return DatabaseSchema{}, fmt.Errorf("inspect schema: %s", telemetry.SafeError(err))
	}
	defer rows.Close()

	byTable := make(map[string]*SchemaTable)
	order := []string{}
	for rows.Next() {
		var sch, tbl string
		var col SchemaColumn
		if err := rows.Scan(&sch, &tbl, &col.Name, &col.DataType, &col.IsNullable, &col.IsPrimary, &col.IsUnique); err != nil {
			return DatabaseSchema{}, fmt.Errorf("scan schema column: %w", err)
		}
		key := sch + "." + tbl
		st, ok := byTable[key]
		if !ok {
			st = &SchemaTable{Schema: sch, Name: tbl}
			byTable[key] = st
			order = append(order, key)
		}
		st.Columns = append(st.Columns, col)
	}
	if err := rows.Err(); err != nil {
		return DatabaseSchema{}, fmt.Errorf("iterate schema columns: %w", err)
	}
	out := DatabaseSchema{Tables: make([]SchemaTable, 0, len(order))}
	for _, k := range order {
		out.Tables = append(out.Tables, *byTable[k])
	}
	return out, nil
}

// SuggestFromSchema deterministically proposes read-only candidate SQL invariants without
// requiring any external API key. Every candidate starts in status="pending_review".
func SuggestFromSchema(schema DatabaseSchema) []SuggestedInvariant {
	fp := schema.Fingerprint()
	var suggestions []SuggestedInvariant
	seen := make(map[string]struct{})
	add := func(schemaKey string, s SuggestedInvariant) {
		if schemaKey == "" {
			schemaKey = "public"
		}
		seenKey := schemaKey + "." + s.Name
		if _, dup := seen[seenKey]; dup {
			return
		}
		if err := ValidateReadOnlyInvariantSQL(s.QuerySQL); err != nil {
			return
		}
		s.Source = "schema_heuristic"
		s.Status = "pending_review"
		s.SchemaFingerprint = fp
		seen[seenKey] = struct{}{}
		suggestions = append(suggestions, s)
	}

	tableSet := make(map[string]SchemaTable, len(schema.Tables))
	for _, tbl := range schema.Tables {
		tblSchema := tbl.Schema
		if tblSchema == "" {
			tblSchema = "public"
		}
		tableSet[strings.ToLower(tbl.Name)] = tbl
		qTbl, ok := safeQuoteIdent(tbl.Name)
		if !ok {
			continue
		}
		if tblSchema != "public" {
			qSch, ok := safeQuoteIdent(tblSchema)
			if !ok {
				continue
			}
			qTbl = qSch + "." + qTbl
		}

		var debitCol, creditCol, orderIDCol, chargeIDCol, statusCol string
		for _, col := range tbl.Columns {
			qCol, ok := safeQuoteIdent(col.Name)
			if !ok {
				continue
			}
			lcName := strings.ToLower(col.Name)
			lcType := strings.ToLower(col.DataType)
			numeric := isNumericType(lcType)

			if numeric && (lcName == "stock" || lcName == "inventory" || lcName == "balance" ||
				strings.HasSuffix(lcName, "_balance") || strings.HasSuffix(lcName, "_stock") ||
				lcName == "amount_minor" || lcName == "quantity" || strings.HasSuffix(lcName, "_minor")) {
				cat := "integrity"
				if strings.Contains(lcName, "stock") || strings.Contains(lcName, "inventory") {
					cat = "inventory"
				} else if strings.Contains(lcName, "amount") || strings.Contains(lcName, "balance") {
					cat = "financial"
				}
				add(tblSchema, SuggestedInvariant{
					Name:             fmt.Sprintf("%s_%s_non_negative", tbl.Name, col.Name),
					Description:      fmt.Sprintf("Ensure %s.%s never becomes negative.", tbl.Name, col.Name),
					Category:         cat,
					QuerySQL:         fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE %s < 0", qTbl, qCol),
					ExpectedOperator: "eq_zero",
					Rationale:        "Numeric stock, balance, quantity, and minor-unit monetary columns should stay non-negative after failures and retries.",
				})
			}

			if !col.IsPrimary && !col.IsUnique && (lcName == "idempotency_key" || lcName == "reference_id" || lcName == "payment_ref") {
				cat := "integrity"
				if strings.Contains(strings.ToLower(tbl.Name), "charge") || strings.Contains(strings.ToLower(tbl.Name), "payment") {
					cat = "payment"
				} else if strings.Contains(strings.ToLower(tbl.Name), "order") {
					cat = "order"
				}
				add(tblSchema, SuggestedInvariant{
					Name:             fmt.Sprintf("%s_unique_%s", tbl.Name, col.Name),
					Description:      fmt.Sprintf("Detect duplicate non-null %s values in %s.", col.Name, tbl.Name),
					Category:         cat,
					QuerySQL:         fmt.Sprintf("SELECT COUNT(*) FROM (SELECT %s FROM %s WHERE %s IS NOT NULL GROUP BY %s HAVING COUNT(*) > 1) dup", qCol, qTbl, qCol, qCol),
					ExpectedOperator: "eq_zero",
					Rationale:        "Column lacks a UNIQUE/PRIMARY KEY constraint and is commonly used for idempotency or external reconciliation.",
				})
			}

			switch lcName {
			case "debit_minor":
				debitCol = col.Name
			case "debit":
				if debitCol == "" {
					debitCol = col.Name
				}
			case "credit_minor":
				creditCol = col.Name
			case "credit":
				if creditCol == "" {
					creditCol = col.Name
				}
			case "order_id":
				orderIDCol = col.Name
			case "charge_id":
				chargeIDCol = col.Name
			case "status":
				statusCol = col.Name
			}
		}

		if debitCol != "" && creditCol != "" {
			qDebit, okD := safeQuoteIdent(debitCol)
			qCredit, okC := safeQuoteIdent(creditCol)
			if okD && okC {
				add(tblSchema, SuggestedInvariant{
					Name:             fmt.Sprintf("%s_double_entry_balanced", tbl.Name),
					Description:      fmt.Sprintf("Verify SUM(%s) equals SUM(%s) across %s.", debitCol, creditCol, tbl.Name),
					Category:         "financial",
					QuerySQL:         fmt.Sprintf("SELECT CASE WHEN COALESCE(SUM(%s), 0) = COALESCE(SUM(%s), 0) THEN 0 ELSE 1 END FROM %s", qDebit, qCredit, qTbl),
					ExpectedOperator: "eq_zero",
					Rationale:        "Double-entry ledger tables must conserve value across all committed entries.",
				})
			}
		}

		if orderIDCol != "" && statusCol != "" {
			qOrderID, okO := safeQuoteIdent(orderIDCol)
			qStatus, okS := safeQuoteIdent(statusCol)
			if okO && okS {
				add(tblSchema, SuggestedInvariant{
					Name:             fmt.Sprintf("%s_completed_has_order", tbl.Name),
					Description:      fmt.Sprintf("Ensure completed %s rows always reference an %s.", tbl.Name, orderIDCol),
					Category:         "order",
					QuerySQL:         fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE %s IN ('ORDER_COMPLETED', 'COMPLETED') AND %s IS NULL", qTbl, qStatus, qOrderID),
					ExpectedOperator: "eq_zero",
					Rationale:        "Durable state machines in completed states must point to the persisted order record.",
				})
			}
		}

		if chargeIDCol != "" && statusCol != "" {
			qChargeID, okCh := safeQuoteIdent(chargeIDCol)
			qStatus, okS := safeQuoteIdent(statusCol)
			if okCh && okS {
				add(tblSchema, SuggestedInvariant{
					Name:             fmt.Sprintf("%s_confirmed_has_charge", tbl.Name),
					Description:      fmt.Sprintf("Ensure confirmed/completed %s rows carry a %s.", tbl.Name, chargeIDCol),
					Category:         "payment",
					QuerySQL:         fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE %s IN ('PAYMENT_CONFIRMED', 'ORDER_COMPLETED', 'COMPLETED') AND %s IS NULL", qTbl, qStatus, qChargeID),
					ExpectedOperator: "eq_zero",
					Rationale:        "Completed or payment-confirmed records without a charge reference indicate broken state transitions or orphaned records.",
				})
			}
		}
	}

	// Cross-table orphan detection when both checkout_requests and orders exist.
	if crTbl, hasCR := tableSet["checkout_requests"]; hasCR {
		if _, hasOrd := tableSet["orders"]; hasOrd {
			add(crTbl.Schema, SuggestedInvariant{
				Name:             "checkout_requests_no_orphan_order_id",
				Description:      "Ensure every non-null checkout_requests.order_id points to an existing orders row.",
				Category:         "order",
				QuerySQL:         `SELECT COUNT(*) FROM "checkout_requests" cr LEFT JOIN "orders" o ON o."id" = cr."order_id" WHERE cr."order_id" IS NOT NULL AND o."id" IS NULL`,
				ExpectedOperator: "eq_zero",
				Rationale:        "Missing foreign-key enforcement can leave durable state rows pointing to rolled-back or deleted orders.",
			})
		}
	}

	return suggestions
}

// LLMConfig configures an optional OpenAI-compatible chat completions endpoint for invariant ideas.
// Suggestions returned by the LLM are strictly validated as read-only SQL and always forced to
// status="pending_review" — never auto-approved or executed.
type LLMConfig struct {
	Endpoint string
	Model    string
	APIKey   string
	Timeout  time.Duration
}

// LoadLLMConfigFromEnv reads optional FAULTLINE_SUGGEST_LLM_* configuration.
// Returns enabled=false when unconfigured (zero-cost default).
func LoadLLMConfigFromEnv() (LLMConfig, bool) {
	ep := strings.TrimSpace(os.Getenv("FAULTLINE_SUGGEST_LLM_URL"))
	model := strings.TrimSpace(os.Getenv("FAULTLINE_SUGGEST_LLM_MODEL"))
	if ep == "" || model == "" {
		return LLMConfig{}, false
	}
	return LLMConfig{
		Endpoint: ep,
		Model:    model,
		APIKey:   strings.TrimSpace(os.Getenv("FAULTLINE_SUGGEST_LLM_API_KEY")),
		Timeout:  15 * time.Second,
	}, true
}

// SuggestWithLLM sends schema metadata (never row data or credentials) to an explicitly configured
// OpenAI-compatible endpoint and returns validated read-only candidates forced to pending_review.
func SuggestWithLLM(ctx context.Context, cfg LLMConfig, schema DatabaseSchema) ([]SuggestedInvariant, error) {
	u, err := url.Parse(strings.TrimSpace(cfg.Endpoint))
	if err != nil || (u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackHost(u.Hostname()))) {
		return nil, errors.New("LLM endpoint must use https:// (or loopback http:// for local testing)")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 15 * time.Second
	}
	schemaJSON, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	reqBody := map[string]any{
		"model":       cfg.Model,
		"temperature": 0,
		"messages": []map[string]string{
			{
				"role":    "system",
				"content": "Propose up to 5 read-only PostgreSQL SELECT COUNT(*) data-integrity invariants as a JSON array of objects with fields: name, description, category (order|payment|inventory|financial|integrity|custom), query_sql, expected_operator (eq_zero|gt_zero), rationale. Return ONLY valid JSON.",
			},
			{
				"role":    "user",
				"content": string(schemaJSON),
			},
		},
	}
	encoded, err := json.Marshal(reqBody)
	if err != nil {
		return nil, err
	}

	reqCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, cfg.Endpoint, bytes.NewReader(encoded))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	hc := &http.Client{
		Timeout:       cfg.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return nil, fmt.Errorf("LLM suggestion request failed: %s %s: %s", ue.Op, telemetry.SanitizePath(ue.URL), telemetry.SafeError(ue.Err))
		}
		return nil, fmt.Errorf("LLM suggestion request failed: %s", telemetry.SafeError(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("LLM suggestion endpoint returned status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}

	var envelope struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || len(envelope.Choices) == 0 {
		return nil, errors.New("unexpected LLM response envelope")
	}
	content := strings.TrimSpace(envelope.Choices[0].Message.Content)
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	content = strings.TrimSpace(content)

	var rawCandidates []SuggestedInvariant
	if err := json.Unmarshal([]byte(content), &rawCandidates); err != nil {
		return nil, fmt.Errorf("parse LLM invariant JSON: %w", err)
	}

	fp := schema.Fingerprint()
	var validated []SuggestedInvariant
	for _, c := range rawCandidates {
		if len(validated) >= 10 {
			break
		}
		if err := ValidateReadOnlyInvariantSQL(c.QuerySQL); err != nil {
			continue
		}
		c.Name = strings.TrimSpace(c.Name)
		if len(c.Name) < 2 || len(c.Name) > 128 {
			continue
		}
		if c.ExpectedOperator != "eq_zero" && c.ExpectedOperator != "gt_zero" {
			c.ExpectedOperator = "eq_zero"
		}
		c.Category = normalizeCategory(c.Category)
		c.Source = "llm_suggested"
		c.Status = "pending_review" // Never auto-approve LLM output.
		c.SchemaFingerprint = fp
		validated = append(validated, c)
	}
	return validated, nil
}

func isNumericType(t string) bool {
	return strings.Contains(t, "int") ||
		strings.Contains(t, "numeric") ||
		strings.Contains(t, "decimal") ||
		strings.Contains(t, "real") ||
		strings.Contains(t, "double")
}

func normalizeCategory(cat string) string {
	switch strings.ToLower(strings.TrimSpace(cat)) {
	case "order", "payment", "inventory", "financial", "integrity", "custom":
		return strings.ToLower(strings.TrimSpace(cat))
	default:
		return "custom"
	}
}

func isLoopbackHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}
