package replay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"gopkg.in/yaml.v3"
)

func TestBuildArtifactRedactsAndDeterministicSignature(t *testing.T) {
	cfg := &config.Config{
		Version: "1",
		Project: config.Project{Name: "checkout-demo", Application: config.Application{Image: "faultline/checkout:buggy-payment"}},
		Scenario: config.Scenario{
			Name: "crash-after-payment",
			Type: "crash",
			Request: config.RequestSpec{
				Method:  "POST",
				Path:    "/checkout",
				Headers: map[string]string{"Authorization": "Bearer supersecret", "Cookie": "s=1", "Idempotency-Key": "k1"},
			},
			Fault: &config.FaultSpec{Component: "payment_proxy", Event: "response_received", Action: "kill_application", Occurrence: 1},
		},
	}
	rep := &domain.RunReport{
		SchemaVersion:    "1",
		FaultlineVersion: "0.4.0-phase4",
		RunID:            "run-1",
		Project:          "checkout-demo",
		Scenario:         "crash-after-payment",
		AppImage:         "faultline/checkout:buggy-payment",
		Seed:             42,
		Verdict:          domain.VerdictFail,
		Requests: []domain.RequestRecord{
			{Index: 1, Method: "POST", Path: "/checkout", Headers: map[string]string{"X-API-Key": "sk_live_secret"}},
		},
		Invariants: []domain.InvariantResult{
			{Name: "one_order_per_checkout", Verdict: domain.VerdictFail},
			{Name: "one_charge_per_checkout", Verdict: domain.VerdictFail},
			{Name: "inventory_consistent", Verdict: domain.VerdictPass},
		},
		Events: []domain.Event{
			{Sequence: 1, Component: "payment_proxy", Type: "fault_triggered", OffsetNS: 42000000, Payload: []byte(`{"action":"kill_application","upstream_status":201}`)},
		},
	}

	art := BuildArtifact(cfg, rep, "sha256:deadbeef")
	if art.ReplayMode != "exact_boundary" {
		t.Fatalf("expected exact_boundary, got %q", art.ReplayMode)
	}
	wantSig := "one_charge_per_checkout+one_order_per_checkout"
	if art.FailureSignature != wantSig {
		t.Fatalf("got sig %q, want %q", art.FailureSignature, wantSig)
	}

	outPath := filepath.Join(t.TempDir(), "replay.yaml")
	if err := WriteYAML(outPath, art); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, "supersecret") || strings.Contains(text, "sk_live_secret") || strings.Contains(text, "s=1") {
		t.Fatalf("secret leaked in replay.yaml:\n%s", text)
	}
	if !strings.Contains(text, "offset_ns:") || !strings.Contains(text, "upstream_status: 201") {
		t.Fatalf("expected snake_case event keys and decoded payload map in replay.yaml:\n%s", text)
	}
	var roundtrip Artifact
	if err := yaml.Unmarshal(raw, &roundtrip); err != nil {
		t.Fatalf("replay.yaml failed roundtrip parse: %v", err)
	}
	if roundtrip.AppImageDigest != "sha256:deadbeef" {
		t.Fatalf("digest lost in roundtrip: %q", roundtrip.AppImageDigest)
	}
	if len(roundtrip.FaultSchedule) != 1 || roundtrip.FaultSchedule[0].OffsetNS != 42000000 {
		t.Fatalf("event roundtrip failed: %+v", roundtrip.FaultSchedule)
	}
}
