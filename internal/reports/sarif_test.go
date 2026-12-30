package reports

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
)

func TestBuildSARIFPassAndSkippedEmitZeroResults(t *testing.T) {
	rep := &domain.RunReport{
		SchemaVersion:    "1",
		FaultlineVersion: "1.1.1",
		RunID:            "run-pass-1",
		Project:          "checkout-demo",
		Scenario:         "basic-checkout",
		ScenarioType:     "smoke",
		Verdict:          domain.VerdictPass,
		ExitCode:         domain.ExitPass,
		Invariants: []domain.InvariantResult{
			{Name: "one_order_per_checkout", Verdict: domain.VerdictPass, Expected: "1", Actual: "1"},
			{Name: "custom_optional", Verdict: domain.VerdictSkipped},
		},
	}

	var buf bytes.Buffer
	if err := WriteSARIF(&buf, []*domain.RunReport{rep}); err != nil {
		t.Fatalf("WriteSARIF failed: %v", err)
	}

	var raw map[string]any
	if err := json.Unmarshal(buf.Bytes(), &raw); err != nil {
		t.Fatalf("invalid SARIF JSON: %v", err)
	}
	if raw["$schema"] != SARIFSchemaURI {
		t.Fatalf("unexpected $schema: %v", raw["$schema"])
	}
	if raw["version"] != "2.1.0" {
		t.Fatalf("unexpected version: %v", raw["version"])
	}
	runs, ok := raw["runs"].([]any)
	if !ok || len(runs) != 1 {
		t.Fatalf("expected 1 run array, got %#v", raw["runs"])
	}
	run0 := runs[0].(map[string]any)
	driver := run0["tool"].(map[string]any)["driver"].(map[string]any)
	if driver["name"] != "Faultline" || driver["version"] != "1.1.1" || driver["informationUri"] != FaultlineInformationURI {
		t.Fatalf("unexpected driver metadata: %#v", driver)
	}
	rules, ok := driver["rules"].([]any)
	if !ok || len(rules) != 0 {
		t.Fatalf("expected empty rules array, got %#v", driver["rules"])
	}
	results, ok := run0["results"].([]any)
	if !ok || len(results) != 0 {
		t.Fatalf("expected empty non-nil results array, got %#v", run0["results"])
	}
}

func TestBuildSARIFFailWarningInfraAndRedaction(t *testing.T) {
	// Split synthetic token prefixes so CI secret-pattern scanners ignore test fixtures.
	ghToken := "ghp_" + "AbCdEf123456"
	bearerTok := "Bea" + "rer " + "supersecretvalue12345"
	dsn := "postgres://" + "appuser" + ":" + "s3cr3tpass" + "@db.internal:5432/checkout"

	failRep := &domain.RunReport{
		SchemaVersion:    "1",
		FaultlineVersion: "1.1.1",
		RunID:            "run-fail-1",
		Project:          "checkout-demo",
		Scenario:         "crash-after-payment",
		ScenarioType:     "crash",
		Verdict:          domain.VerdictFail,
		Artifacts:        []string{`D:\secret-runner\work\report.json`},
		Invariants: []domain.InvariantResult{
			{
				Name:     "one_charge_per_checkout",
				Verdict:  domain.VerdictFail,
				Expected: "1 charge for " + dsn,
				Actual:   "2 charges password=actualpw",
				Message:  "duplicate charge using " + bearerTok + " and " + ghToken,
				Evidence: map[string]any{"raw_secret": "must-not-appear"},
			},
			{
				Name:    "inventory_consistent",
				Verdict: domain.VerdictInconclusive,
				Message: "missing initial snapshot",
			},
			{
				Name:    "payment_order_reconciled",
				Verdict: domain.VerdictError,
				Message: "query failed: " + dsn,
			},
			{
				Name:    "one_order_per_checkout",
				Verdict: domain.VerdictPass,
			},
		},
	}

	infraRep := &domain.RunReport{
		SchemaVersion:    "1",
		FaultlineVersion: "1.1.1",
		RunID:            "run-infra-1",
		Project:          "checkout-demo",
		Scenario:         "deploy-sigterm",
		ScenarioType:     "deploy",
		Verdict:          domain.VerdictError,
		InfraError:       "connect failed: " + dsn,
	}

	// Report with an invariant failure and infra_error must not emit a redundant infra_error result.
	failPlusInfra := &domain.RunReport{
		SchemaVersion: "1",
		RunID:         "run-fail-infra",
		Project:       "checkout-demo",
		Scenario:      "crash-after-payment",
		ScenarioType:  "crash",
		Verdict:       domain.VerdictError,
		InfraError:    "ignored because invariant result present",
		Invariants: []domain.InvariantResult{
			{Name: "custom_check", Verdict: domain.VerdictFail, Message: "broken"},
		},
	}

	var buf bytes.Buffer
	if err := WriteSARIF(&buf, []*domain.RunReport{failRep, infraRep, failPlusInfra}); err != nil {
		t.Fatalf("WriteSARIF failed: %v", err)
	}
	out := buf.String()

	for _, secret := range []string{"s3cr3tpass", "actualpw", "supersecretvalue12345", ghToken, "must-not-appear", "secret-runner"} {
		if strings.Contains(out, secret) {
			t.Fatalf("secret or host path %q leaked into SARIF output:\n%s", secret, out)
		}
	}

	logDoc, err := BuildSARIF([]*domain.RunReport{failRep, infraRep, failPlusInfra})
	if err != nil {
		t.Fatalf("BuildSARIF failed: %v", err)
	}
	if len(logDoc.Runs) != 1 {
		t.Fatalf("expected 1 run, got %d", len(logDoc.Runs))
	}
	results := logDoc.Runs[0].Results
	if len(results) != 5 {
		t.Fatalf("expected 5 results (3 from failRep, 1 infra_error, 1 custom_check), got %d: %+v", len(results), results)
	}

	wantLevels := map[string]string{
		"one_charge_per_checkout":  "error",
		"inventory_consistent":     "warning",
		"payment_order_reconciled": "warning",
		"infra_error":              "warning",
		"custom_check":             "error",
	}
	for _, res := range results {
		want, ok := wantLevels[res.RuleID]
		if !ok {
			t.Fatalf("unexpected ruleId %q", res.RuleID)
		}
		if res.Level != want {
			t.Fatalf("rule %q: got level %q, want %q", res.RuleID, res.Level, want)
		}
		if res.RuleIndex < 0 || res.RuleIndex >= len(logDoc.Runs[0].Tool.Driver.Rules) {
			t.Fatalf("ruleIndex %d out of bounds", res.RuleIndex)
		}
		if logDoc.Runs[0].Tool.Driver.Rules[res.RuleIndex].ID != res.RuleID {
			t.Fatalf("ruleIndex mismatch for %q", res.RuleID)
		}
		if len(res.Locations) != 1 || res.Locations[0].PhysicalLocation.ArtifactLocation.URI == "" {
			t.Fatalf("missing location URI for %q: %+v", res.RuleID, res.Locations)
		}
		fp := res.PartialFingerprints["primaryLocationLineHash"]
		if len(fp) != 64 {
			t.Fatalf("expected 64-hex fingerprint for %q, got %q", res.RuleID, fp)
		}
		if _, hasEv := res.Properties["evidence"]; hasEv {
			t.Fatalf("evidence must not be copied into SARIF properties")
		}
	}
	if results[0].Locations[0].PhysicalLocation.ArtifactLocation.URI != "report.json" {
		t.Fatalf("expected sanitized basename report.json, got %q", results[0].Locations[0].PhysicalLocation.ArtifactLocation.URI)
	}
	if results[3].Locations[0].PhysicalLocation.ArtifactLocation.URI != "faultline.yaml" {
		t.Fatalf("expected default faultline.yaml URI when no artifacts present, got %q", results[3].Locations[0].PhysicalLocation.ArtifactLocation.URI)
	}
}

func TestBuildSARIFMultiReportDedupAndDeterministicFingerprint(t *testing.T) {
	r1 := &domain.RunReport{
		SchemaVersion:    "1",
		FaultlineVersion: "1.1.1",
		RunID:            "run-a",
		Project:          "checkout-demo",
		Scenario:         "duplicate-checkout",
		ScenarioType:     "duplicate",
		Invariants: []domain.InvariantResult{
			{Name: "one_charge_per_checkout", Verdict: domain.VerdictInconclusive, Actual: "0"},
		},
	}
	r2 := &domain.RunReport{
		SchemaVersion:    "1",
		FaultlineVersion: "1.1.1",
		RunID:            "run-b",
		Project:          "checkout-demo",
		Scenario:         "duplicate-checkout",
		ScenarioType:     "duplicate",
		Invariants: []domain.InvariantResult{
			{Name: "one_charge_per_checkout", Verdict: domain.VerdictFail, Actual: "3"},
		},
	}
	r3 := &domain.RunReport{
		SchemaVersion:    "1",
		FaultlineVersion: "1.1.1",
		RunID:            "run-c",
		Project:          "checkout-demo",
		Scenario:         "other-scenario",
		ScenarioType:     "crash",
		Invariants: []domain.InvariantResult{
			{Name: "one_charge_per_checkout", Verdict: domain.VerdictFail, Actual: "2"},
		},
	}

	doc, err := BuildSARIF([]*domain.RunReport{r1, r2, r3})
	if err != nil {
		t.Fatalf("BuildSARIF failed: %v", err)
	}
	rules := doc.Runs[0].Tool.Driver.Rules
	if len(rules) != 1 {
		t.Fatalf("expected 1 deduplicated rule, got %d: %+v", len(rules), rules)
	}
	if rules[0].DefaultConfiguration == nil || rules[0].DefaultConfiguration.Level != "error" {
		t.Fatalf("expected rule default level upgraded to error, got %+v", rules[0].DefaultConfiguration)
	}
	if rules[0].ShortDescription.Text == "" || rules[0].FullDescription.Text == "" {
		t.Fatalf("expected non-empty rule descriptions, got %+v", rules[0])
	}

	res := doc.Runs[0].Results
	if len(res) != 3 {
		t.Fatalf("expected 3 results, got %d", len(res))
	}
	fpA := res[0].PartialFingerprints["primaryLocationLineHash"]
	fpB := res[1].PartialFingerprints["primaryLocationLineHash"]
	fpC := res[2].PartialFingerprints["primaryLocationLineHash"]
	if fpA != fpB {
		t.Fatalf("expected deterministic fingerprint across re-runs of same scenario: %q != %q", fpA, fpB)
	}
	if fpA == fpC {
		t.Fatalf("expected distinct fingerprint across different scenarios: %q == %q", fpA, fpC)
	}
}

func TestBuildSARIFSchemaShapeAndEdgeCases(t *testing.T) {
	if _, err := BuildSARIF([]*domain.RunReport{nil}); err == nil {
		t.Fatal("expected error for nil report entry")
	}
	if err := WriteSARIF(nil, nil); err == nil {
		t.Fatal("expected error for nil writer")
	}

	emptyDoc, err := BuildSARIF(nil)
	if err != nil {
		t.Fatalf("unexpected error for empty reports: %v", err)
	}
	if emptyDoc.Version != "2.1.0" || len(emptyDoc.Runs) != 1 || len(emptyDoc.Runs[0].Results) != 0 {
		t.Fatalf("unexpected empty SARIF doc: %+v", emptyDoc)
	}

	// Verify WriteSARIFFile atomic write and directory/symlink refusal.
	dir := t.TempDir()
	outFile := filepath.Join(dir, "nested", "results.sarif")
	rep := &domain.RunReport{
		SchemaVersion: "1",
		RunID:         "run-file-1",
		Verdict:       domain.VerdictPass,
	}
	if err := WriteSARIFFile(outFile, []*domain.RunReport{rep}); err != nil {
		t.Fatalf("WriteSARIFFile failed: %v", err)
	}
	data, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("written SARIF file is invalid JSON: %v", err)
	}
	if parsed["version"] != "2.1.0" {
		t.Fatalf("unexpected version in written file: %v", parsed["version"])
	}

	if err := WriteSARIFFile(dir, []*domain.RunReport{rep}); !errors.Is(err, ErrSARIFIO) {
		t.Fatalf("expected ErrSARIFIO for directory target, got %v", err)
	}
	if runtime.GOOS != "windows" {
		linkPath := filepath.Join(dir, "link.sarif")
		if err := os.Symlink(outFile, linkPath); err == nil {
			if err := WriteSARIFFile(linkPath, []*domain.RunReport{rep}); !errors.Is(err, ErrSARIFIO) {
				t.Fatalf("expected ErrSARIFIO for symlink target, got %v", err)
			}
		}
	}
}
