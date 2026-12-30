package reports

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
)

func writeTempReport(t *testing.T, dir, name string, rep *domain.RunReport) string {
	t.Helper()
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBuildAndWriteDemoSnapshotRedactsAllFieldsAndBundlesMultiple(t *testing.T) {
	dir := t.TempDir()
	rep1 := &domain.RunReport{
		SchemaVersion:    "1",
		FaultlineVersion: "0.5.0-phase5",
		RunID:            "run-dup-fail",
		Project:          "checkout-demo",
		Scenario:         "duplicate-checkout",
		ScenarioType:     "duplicate",
		AppImage:         "registry.example/app:postgres://u:imgpass@db/x",
		StartedAt:        time.Now().UTC(),
		FinishedAt:       time.Now().UTC(),
		Verdict:          domain.VerdictFail,
		ExitCode:         domain.ExitInvariant,
		InfraError:       "connect postgres://u:infrapass@db/app",
		Requests: []domain.RequestRecord{
			{
				Index:          1,
				CorrelationID:  "postgres://u:corrpass@db/app",
				Method:         "POST",
				Path:           "/checkout?token=path-tok&ok=1",
				IdempotencyKey: "password=idemsecret",
				Headers:        map[string]string{"Authorization": "Bearer leak-me"},
				Error:          "dial postgres://u:reqpass@db/app",
			},
		},
		Invariants: []domain.InvariantResult{
			{
				Name:     "one_charge_per_checkout",
				Verdict:  domain.VerdictFail,
				Expected: "1",
				Actual:   "password=actualpass",
				Message:  "query failed: postgres://u:invmsgpass@db/app",
				Evidence: map[string]any{"api_key": "ev-secret", "detail": "password=evkwpass"},
			},
		},
		Events: []domain.Event{
			{
				Sequence:      1,
				Component:     "driver",
				Type:          "request_sent",
				CorrelationID: "postgres://u:evcorrpass@db/app",
				Payload:       json.RawMessage(`{"password":"hidden-pw","dsn":"postgres://u:dsnpass@db/app","big_id":9007199254740993}`),
			},
		},
		Artifacts: []string{"/home/runner/work/faultline/artifacts/run-dup-fail/report.json", `D:\projects\secret-dir\replay.yaml`},
	}
	rep2 := &domain.RunReport{
		SchemaVersion:    "1",
		FaultlineVersion: "0.5.0-phase5",
		RunID:            "run-dup-pass",
		Project:          "checkout-demo",
		Scenario:         "duplicate-checkout",
		ScenarioType:     "duplicate",
		AppImage:         "faultline/checkout:correct",
		Verdict:          domain.VerdictPass,
		ExitCode:         domain.ExitPass,
	}

	p1 := writeTempReport(t, dir, "r1.json", rep1)
	p2 := writeTempReport(t, dir, "r2.json", rep2)

	outPath := filepath.Join(dir, "snapshot.json")
	snap, err := WriteDemoSnapshot(outPath, "0.5.0-phase5", []string{p1, p2})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Runs) != 2 || snap.Runs[0].RunID != "run-dup-fail" || snap.Runs[1].RunID != "run-dup-pass" {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(outPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("expected 0600 permissions, got %o", info.Mode().Perm())
		}
	}

	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, secret := range []string{
		"leak-me", "hidden-pw", "dsnpass", "infrapass", "corrpass", "imgpass",
		"path-tok", "idemsecret", "reqpass", "actualpass", "invmsgpass",
		"ev-secret", "evkwpass", "evcorrpass", "/home/runner/work", `secret-dir`,
	} {
		if strings.Contains(text, secret) {
			t.Fatalf("secret or host path %q leaked into public snapshot.json:\n%s", secret, text)
		}
	}
	if !strings.Contains(text, "9007199254740993") {
		t.Fatalf("large int64 lost precision in snapshot.json:\n%s", text)
	}
	if len(snap.Runs[0].Artifacts) != 2 || snap.Runs[0].Artifacts[0] != "report.json" || snap.Runs[0].Artifacts[1] != "replay.yaml" {
		t.Fatalf("expected artifact basenames only, got %+v", snap.Runs[0].Artifacts)
	}
}

func TestWriteDemoSnapshotValidationAndPreservesPriorFileOnError(t *testing.T) {
	dir := t.TempDir()
	outPath := filepath.Join(dir, "snapshot.json")
	const sentinel = `{"keep":"me"}`
	if err := os.WriteFile(outPath, []byte(sentinel), 0o600); err != nil {
		t.Fatal(err)
	}

	badPath := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(badPath, []byte(`{not json`), 0o600)
	unknownField := filepath.Join(dir, "unknown.json")
	_ = os.WriteFile(unknownField, []byte(`{"schema_version":"1","run_id":"r-unk","extra":1}`), 0o600)
	trailingJSON := filepath.Join(dir, "trailing.json")
	_ = os.WriteFile(trailingJSON, []byte(`{"schema_version":"1","run_id":"r-tr"}{}`), 0o600)
	missingID := writeTempReport(t, dir, "missing-id.json", &domain.RunReport{SchemaVersion: "1"})
	badSchema := writeTempReport(t, dir, "bad-schema.json", &domain.RunReport{SchemaVersion: "2", RunID: "r-schema"})
	valid := writeTempReport(t, dir, "valid.json", &domain.RunReport{SchemaVersion: "1", RunID: "r-dup"})

	cases := []struct {
		name  string
		out   string
		paths []string
	}{
		{"empty outPath", "  ", []string{valid}},
		{"empty reportPaths", outPath, nil},
		{"nonexistent file", outPath, []string{filepath.Join(dir, "nope.json")}},
		{"invalid json", outPath, []string{badPath}},
		{"unknown field", outPath, []string{unknownField}},
		{"trailing json", outPath, []string{trailingJSON}},
		{"missing run_id", outPath, []string{missingID}},
		{"unsupported schema_version", outPath, []string{badSchema}},
		{"duplicate run_id", outPath, []string{valid, valid}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := WriteDemoSnapshot(tc.out, "0.5.0-phase5", tc.paths); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}

	after, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != sentinel {
		t.Fatalf("prior snapshot overwritten on error: got %q", string(after))
	}
}
