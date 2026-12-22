package reports

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
)

func TestFormatTerminalAndWriteArtifacts(t *testing.T) {
	rep := &domain.RunReport{
		SchemaVersion:    "1",
		FaultlineVersion: "0.2.0-phase2",
		RunID:            "run-test",
		Project:          "checkout-demo",
		Scenario:         "smoke-<script>alert(1)</script>",
		ScenarioType:     "smoke",
		AppImage:         "faultline/checkout:correct",
		Seed:             42,
		StartedAt:        time.Now(),
		FinishedAt:       time.Now(),
		DurationMS:       125,
		Verdict:          domain.VerdictFail,
		ExitCode:         domain.ExitInvariant,
		Invariants: []domain.InvariantResult{
			{Name: "one_charge_per_checkout", Verdict: domain.VerdictFail, Expected: "1", Actual: "2"},
		},
		Events: []domain.Event{
			{RunID: "run-test", Sequence: 1, Component: "runner", Type: "run_started", OffsetNS: 1_500_000},
		},
	}

	var buf bytes.Buffer
	FormatTerminal(&buf, rep)
	if !strings.Contains(buf.String(), "[FAIL") || !strings.Contains(buf.String(), "RESULT: FAIL (exit 1)") {
		t.Fatalf("unexpected terminal output:\n%s", buf.String())
	}

	outDir := filepath.Join(t.TempDir(), "run-test")
	files, err := WriteArtifacts(outDir, rep)
	if err != nil || len(files) != 3 {
		t.Fatalf("WriteArtifacts failed: files=%v err=%v", files, err)
	}
	htmlBytes, err := os.ReadFile(filepath.Join(outDir, "report.html"))
	if err != nil {
		t.Fatal(err)
	}
	htmlStr := string(htmlBytes)
	if strings.Contains(htmlStr, "<script>alert(1)</script>") {
		t.Fatal("HTML report must escape untrusted strings")
	}
	if !strings.Contains(htmlStr, "&lt;script&gt;") {
		t.Fatal("expected escaped script tag in HTML report")
	}
}
