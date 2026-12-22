package reports

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
)

func TestBuildAndWriteDemoSnapshotRedactsSecrets(t *testing.T) {
	dir := t.TempDir()
	rep1 := &domain.RunReport{
		SchemaVersion:    "1",
		FaultlineVersion: "0.5.0-phase5",
		RunID:            "run-dup-fail",
		Project:          "checkout-demo",
		Scenario:         "duplicate-checkout",
		ScenarioType:     "duplicate",
		AppImage:         "faultline/checkout:buggy-race",
		StartedAt:        time.Now().UTC(),
		FinishedAt:       time.Now().UTC(),
		Verdict:          domain.VerdictFail,
		ExitCode:         domain.ExitInvariant,
		Requests: []domain.RequestRecord{
			{Index: 1, Method: "POST", Path: "/checkout", Headers: map[string]string{"Authorization": "Bearer leak-me"}},
		},
		Invariants: []domain.InvariantResult{
			{Name: "one_charge_per_checkout", Verdict: domain.VerdictFail, Expected: "1", Actual: "3"},
		},
		Events: []domain.Event{
			{Sequence: 1, Component: "driver", Type: "request_sent", Payload: json.RawMessage(`{"password":"hidden-pw","dsn":"postgres://u:dsnpass@db/app"}`)},
		},
	}

	p1 := filepath.Join(dir, "r1.json")
	b1, err := json.Marshal(rep1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p1, b1, 0o600); err != nil {
		t.Fatal(err)
	}

	outPath := filepath.Join(dir, "snapshot.json")
	snap, err := WriteDemoSnapshot(outPath, "0.5.0-phase5", []string{p1})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Runs) != 1 || snap.Runs[0].RunID != "run-dup-fail" {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, secret := range []string{"leak-me", "hidden-pw", "dsnpass"} {
		if strings.Contains(text, secret) {
			t.Fatalf("secret %q leaked into public snapshot.json:\n%s", secret, text)
		}
	}

	badPath := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(badPath, []byte(`{not json`), 0o600)
	if _, err := WriteDemoSnapshot(outPath, "0.5.0-phase5", []string{badPath}); err == nil {
		t.Fatal("expected error for invalid report JSON")
	}
}
