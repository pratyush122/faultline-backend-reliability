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

func TestRenderDeploySummaryTerminalAndHTML(t *testing.T) {
	rep := &domain.RunReport{
		SchemaVersion:    "1",
		FaultlineVersion: "0.8.0-phase8",
		RunID:            "run-deploy",
		Project:          "checkout-demo",
		Scenario:         "deploy-sigterm",
		ScenarioType:     "deploy",
		AppImage:         "faultline/checkout:correct",
		Verdict:          domain.VerdictPass,
		ExitCode:         domain.ExitPass,
		Deploy: &domain.DeploySummary{
			Signal:               "SIGTERM",
			AppExitCode:          137,
			AppOOMKilled:         false,
			DrainDurationMS:      10010,
			DrainTimeoutExceeded: true,
			ReadinessGapMS:       1250,
			RecoveryTimeMS:       11400,
			RequestsAttempted:    10,
			RequestsCompleted:    8,
			RequestsFailed:       2,
			InFlightAtShutdown:   2,
			InFlightInterrupted:  1,
			InFlightCompleted:    1,
			RequestsRecovered:    3,
			AvailabilityPct:      80,
			LatencyP50MS:         120,
			LatencyP95MS:         850,
			LatencyP99MS:         900,
			DataViolations:       0,
			OutcomeCounts:        map[string]int{"completed": 8, "in_flight_interruption": 1, "readiness_gap": 1},
		},
	}

	var term bytes.Buffer
	FormatTerminal(&term, rep)
	if !strings.Contains(term.String(), "signal=SIGTERM") || !strings.Contains(term.String(), "drain_timeout=true") || !strings.Contains(term.String(), "data_violations=0") {
		t.Fatalf("unexpected deploy terminal summary:\n%s", term.String())
	}

	outDir := filepath.Join(t.TempDir(), "deploy")
	if _, err := WriteArtifacts(outDir, rep); err != nil {
		t.Fatal(err)
	}
	htmlBytes, err := os.ReadFile(filepath.Join(outDir, "report.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(htmlBytes), "Deploy Summary") || !strings.Contains(string(htmlBytes), "DRAIN TIMEOUT") {
		t.Fatalf("expected Deploy Summary and DRAIN TIMEOUT badge in report.html")
	}

	// Verify new HTML fields: ReadinessUnrestored, Outcome, and event Payload.
	rep.Deploy.ReadinessUnrestored = true
	rep.Requests = []domain.RequestRecord{{Index: 1, Method: "POST", Path: "/checkout", Outcome: "readiness_gap", InFlightAtShutdown: true}}
	rep.Events = []domain.Event{{Sequence: 1, Component: "driver", Type: "req", Payload: []byte(`{"k":"<script>x</script>"}`)}}
	if _, err := WriteArtifacts(outDir, rep); err != nil {
		t.Fatal(err)
	}
	htmlBytes, err = os.ReadFile(filepath.Join(outDir, "report.html"))
	if err != nil {
		t.Fatal(err)
	}
	htmlStr := string(htmlBytes)
	if !strings.Contains(htmlStr, "UNRESTORED") || !strings.Contains(htmlStr, "readiness_gap") || strings.Contains(htmlStr, "<script>x</script>") || !strings.Contains(htmlStr, "&lt;script&gt;x&lt;/script&gt;") {
		t.Fatalf("unexpected rendered HTML:\n%s", htmlStr)
	}
}
