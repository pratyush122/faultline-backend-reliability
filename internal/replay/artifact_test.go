package replay

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"gopkg.in/yaml.v3"
)

const testRepoDigest = "ghcr.io/example/checkout@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func validReplayConfig() config.Config {
	return config.Config{
		Version: "1",
		Project: config.Project{
			Name: "checkout-demo",
			Application: config.Application{
				Image:          "faultline/checkout:buggy-race",
				Port:           8000,
				HealthPath:     "/health",
				ReadinessPath:  "/ready",
				StartupTimeout: "30s",
			},
		},
		Dependencies: config.Dependencies{
			Database: config.DatabaseDependency{
				Type:          "postgres",
				Version:       "18",
				EnvVar:        "DATABASE_URL",
				ResetStrategy: "template_clone",
			},
		},
		Sandbox: config.Sandbox{
			CPULimit:    1,
			MemoryLimit: "512MiB",
			PIDsLimit:   128,
			Timeout:     "120s",
			Network:     "isolated",
			Privileged:  false,
		},
		Scenario: config.Scenario{
			Name: "duplicate-checkout",
			Type: "smoke",
			Request: config.RequestSpec{
				Method: "POST",
				Path:   "/checkout",
			},
			Verification: config.Verification{
				SettleTimeout: "5s",
				Invariants:    []string{"one_order_per_checkout", "one_charge_per_checkout"},
			},
		},
	}
}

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

func TestBuildArtifactNotifyOnlyIsBestEffort(t *testing.T) {
	cfg := &config.Config{
		Version:  "1",
		Project:  config.Project{Name: "demo", Application: config.Application{Image: "app:v1"}},
		Scenario: config.Scenario{Name: "notify", Type: "duplicate"},
	}
	rep := &domain.RunReport{
		RunID:    "run-notify",
		AppImage: "app:v1",
		Verdict:  domain.VerdictFail,
		Events: []domain.Event{
			{Sequence: 1, Component: "payment_proxy", Type: "fault_triggered", OffsetNS: 1000, Payload: []byte(`{"action":"notify_only"}`)},
		},
	}
	art := BuildArtifact(cfg, rep, "")
	if art.ReplayMode != "best_effort" {
		t.Fatalf("expected best_effort for notify_only action, got %q", art.ReplayMode)
	}

	// Real fault action still yields exact_boundary.
	rep.Events[0].Payload = []byte(`{"action":"drop_response"}`)
	art2 := BuildArtifact(cfg, rep, "")
	if art2.ReplayMode != "exact_boundary" {
		t.Fatalf("expected exact_boundary for drop_response action, got %q", art2.ReplayMode)
	}
}

func TestLoadYAMLRoundTripAndRejectsInvalid(t *testing.T) {
	dir := t.TempDir()
	art := testArtifact("one_charge_per_checkout", testRepoDigest)
	artPath := filepath.Join(dir, "replay.yaml")

	if err := WriteYAML(artPath, art); err != nil {
		t.Fatalf("WriteYAML failed: %v", err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(artPath)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("expected 0600 perms, got %o", fi.Mode().Perm())
		}
	}

	// Overwrite atomically and verify round-trip via LoadYAML.
	art.Seed = 99
	if err := WriteYAML(artPath, art); err != nil {
		t.Fatalf("atomic overwrite WriteYAML failed: %v", err)
	}
	loaded, err := LoadYAML(artPath)
	if err != nil {
		t.Fatalf("LoadYAML failed: %v", err)
	}
	if loaded.RunID != art.RunID || loaded.Seed != 99 || loaded.AppImageDigest != art.AppImageDigest {
		t.Fatalf("round-trip mismatch: %+v", loaded)
	}

	// Verify ErrArtifactIO on WriteYAML failure (target path is a directory).
	dirAsFile := filepath.Join(dir, "existing-dir")
	if err := os.Mkdir(dirAsFile, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := WriteYAML(dirAsFile, art); !errors.Is(err, ErrArtifactIO) {
		t.Fatalf("expected ErrArtifactIO writing over directory, got %v", err)
	}

	// Verify ErrArtifactIO on LoadYAML missing file.
	if _, err := LoadYAML(filepath.Join(dir, "missing.yaml")); !errors.Is(err, ErrArtifactIO) {
		t.Fatalf("expected ErrArtifactIO for missing file, got %v", err)
	}

	// Verify WriteYAML rejects nil artifact.
	if err := WriteYAML(filepath.Join(dir, "nil.yaml"), nil); err == nil {
		t.Fatal("expected error writing nil artifact")
	}

	// Build a valid base YAML map string for negative tests.
	baseValid := `schema_version: "1"
run_id: run-1
app_image: app:v1
failure_signature: none
config:
  version: "1"
  project:
    name: checkout-demo
    application:
      image: app:v1
      port: 8000
      health_path: /health
      readiness_path: /ready
      startup_timeout: 30s
  dependencies:
    database:
      type: postgres
      version: "18"
      env_var: DATABASE_URL
      reset_strategy: template_clone
  sandbox:
    cpu_limit: 1
    memory_limit: 512MiB
    pids_limit: 128
    timeout: 120s
    network: isolated
    privileged: false
  scenario:
    name: basic-checkout
    type: smoke
    request:
      method: POST
      path: /checkout
    verification:
      settle_timeout: 10s
      invariants:
        - one_order_per_checkout
`

	cases := []struct {
		name    string
		content []byte
		wantErr string
	}{
		{"empty", []byte("   \n\t "), "empty"},
		{"unknown_field", []byte(baseValid + "unknown_key: surprise\n"), "unknown_key"},
		{"multi_doc", []byte(baseValid + "---\nschema_version: \"1\"\n"), "multi-document"},
		{"bad_schema_version", []byte("schema_version: \"2\"\nrun_id: run-1\napp_image: app:v1\n"), "schema_version"},
		{"empty_run_id", []byte("schema_version: \"1\"\nrun_id: \"\"\napp_image: app:v1\n"), "run_id"},
		{"empty_app_image", []byte("schema_version: \"1\"\nrun_id: run-1\napp_image: \"\"\n"), "app_image"},
		{"malformed_yaml", []byte("schema_version: [unclosed\n"), "decode"},
		{"ssrf_request_path", []byte(baseValid + "requests:\n  - index: 1\n    correlation_id: c\n    method: POST\n    path: \"@evil.example/hook\"\n"), "path"},
		{"invalid_config_privileged", []byte(strings.Replace(baseValid, "privileged: false", "privileged: true", 1)), "invalid replay artifact config"},
		{"invalid_config_forbidden_env", []byte(strings.Replace(baseValid, "env_var: DATABASE_URL", "env_var: LD_PRELOAD", 1)), "invalid replay artifact config"},
		{"too_many_requests", func() []byte {
			var b bytes.Buffer
			b.WriteString(baseValid)
			b.WriteString("requests:\n")
			for i := 1; i <= 501; i++ {
				b.WriteString("  - index: 1\n    correlation_id: c\n    method: POST\n    path: /x\n")
			}
			return b.Bytes()
		}(), "500"},
		{"exceeds_max_bytes", bytes.Repeat([]byte("a"), MaxArtifactBytes+1), "exceeds"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".yaml")
			if err := os.WriteFile(p, tc.content, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadYAML(p)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantErr)) {
				t.Fatalf("expected error containing %q, got %q", tc.wantErr, err.Error())
			}
			if errors.Is(err, ErrArtifactIO) {
				t.Fatalf("validation error should not wrap ErrArtifactIO: %v", err)
			}
		})
	}

	t.Run("schema_version_redacts_password", func(t *testing.T) {
		p := filepath.Join(dir, "schema_secret.yaml")
		content := []byte("schema_version: \"postgres://u:supersecret@db/app\"\nrun_id: run-1\napp_image: app:v1\n")
		if err := os.WriteFile(p, content, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadYAML(p)
		if err == nil {
			t.Fatal("expected error for DSN in schema_version")
		}
		if strings.Contains(err.Error(), "supersecret") {
			t.Fatalf("password leaked in LoadYAML error: %q", err.Error())
		}
	})
}

func TestBuildArtifactRedactsCorrIDAndIdempotencyKeyAndClonesDeploy(t *testing.T) {
	ka := true
	seed := int64(7)
	cfg := validReplayConfig()
	cfg.Dependencies.Payment = &config.PaymentDependency{Type: "fake", Image: "pay:v1", EnvVar: "PAY_URL"}
	cfg.Scenario.Seed = &seed
	cfg.Scenario.Deploy = &config.DeploySpec{Duration: "5s", Workers: 2, KeepAlive: &ka}
	rep := &domain.RunReport{
		SchemaVersion: "1",
		RunID:         "r1",
		AppImage:      "app:v1",
		Requests: []domain.RequestRecord{
			{Index: 1, CorrelationID: "postgres://u:corrpw@db/x", IdempotencyKey: "password=idempw", Method: "POST", Path: "/x"},
		},
	}
	art := BuildArtifact(&cfg, rep, "")
	if strings.Contains(art.Requests[0].CorrelationID, "corrpw") || strings.Contains(art.Requests[0].IdempotencyKey, "idempw") {
		t.Fatalf("secrets leaked in artifact request fields: %+v", art.Requests[0])
	}
	*art.Config.Scenario.Deploy.KeepAlive = false
	art.Config.Dependencies.Payment.Image = "mutated"
	*art.Config.Scenario.Seed = 999
	if !*cfg.Scenario.Deploy.KeepAlive || cfg.Dependencies.Payment.Image != "pay:v1" || *cfg.Scenario.Seed != 7 {
		t.Fatalf("BuildArtifact did not deep-copy Payment/Seed/Deploy")
	}
}
