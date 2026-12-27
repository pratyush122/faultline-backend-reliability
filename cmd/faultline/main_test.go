package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/replay"
)

func TestCLIVersionAndValidate(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := run([]string{"version"}, &out, &errBuf)
	if code != domain.ExitPass || !strings.Contains(out.String(), Version) {
		t.Fatalf("unexpected version result: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	example := filepath.Join("..", "..", "configs", "examples", "basic-checkout.yaml")
	code = run([]string{"validate", example}, &out, &errBuf)
	if code != domain.ExitPass || !strings.Contains(out.String(), "VALID") {
		t.Fatalf("unexpected validate result: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = run([]string{"unknown-cmd"}, &out, &errBuf)
	if code != domain.ExitInvalidInput {
		t.Fatalf("expected ExitInvalidInput (2), got %d", code)
	}
}

func TestCLIInitRefusesOverwrite(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "faultline.yaml")
	var out, errBuf bytes.Buffer
	if code := run([]string{"init", "--out", target}, &out, &errBuf); code != domain.ExitPass {
		t.Fatalf("init failed: code=%d err=%q", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"validate", target}, &out, &errBuf); code != domain.ExitPass {
		t.Fatalf("generated starter config should be valid: code=%d err=%q", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"init", "--out", target}, &out, &errBuf); code != domain.ExitInvalidInput {
		t.Fatalf("expected overwrite refusal, got %d", code)
	}
}

func TestCmdSnapshot(t *testing.T) {
	dir := t.TempDir()
	validPath := filepath.Join(dir, "report.json")
	rep := domain.RunReport{
		SchemaVersion: "1",
		RunID:         "run-cli-1",
		Verdict:       domain.VerdictPass,
	}
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(validPath, b, 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if code := run([]string{"snapshot"}, &stdout, &stderr); code != domain.ExitInvalidInput {
		t.Fatalf("expected exit %d for 0 args, got %d (%s)", domain.ExitInvalidInput, code, stderr.String())
	}

	outPath := filepath.Join(dir, "snapshot.json")
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"snapshot", "--out", outPath, validPath}, &stdout, &stderr); code != domain.ExitPass {
		t.Fatalf("expected exit 0, got %d (%s)", code, stderr.String())
	}

	badPath := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(badPath, []byte(`{bad`), 0o600)
	stderr.Reset()
	if code := run([]string{"snapshot", "--out", outPath, badPath}, &stdout, &stderr); code != domain.ExitInvalidInput {
		t.Fatalf("expected exit %d for invalid JSON, got %d", domain.ExitInvalidInput, code)
	}

	// Writing snapshot onto an existing directory path must fail with ExitInfraError (3).
	dirOut := filepath.Join(dir, "is-a-dir")
	if err := os.Mkdir(dirOut, 0o750); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if code := run([]string{"snapshot", "--out", dirOut, validPath}, &stdout, &stderr); code != domain.ExitInfraError {
		t.Fatalf("expected exit %d for write failure, got %d (%s)", domain.ExitInfraError, code, stderr.String())
	}
}

func TestCmdReplayAndMinimizeValidation(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer

	if code := run([]string{"replay"}, &stdout, &stderr); code != domain.ExitInvalidInput {
		t.Fatalf("expected exit 2 for replay with 0 args, got %d", code)
	}
	if code := run([]string{"minimize"}, &stdout, &stderr); code != domain.ExitInvalidInput {
		t.Fatalf("expected exit 2 for minimize with 0 args, got %d", code)
	}
	if code := run([]string{"replay", filepath.Join(dir, "missing.yaml")}, &stdout, &stderr); code != domain.ExitInfraError {
		t.Fatalf("expected exit 3 for missing replay.yaml, got %d (%s)", code, stderr.String())
	}

	cfg, err := config.LoadFile(filepath.Join("..", "..", "configs", "examples", "basic-checkout.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	passingPath := filepath.Join(dir, "pass-replay.yaml")
	passArt := &replay.Artifact{
		SchemaVersion:    "1",
		RunID:            "run-pass",
		AppImage:         "faultline/checkout:correct",
		ReplayMode:       "best_effort",
		Verdict:          domain.VerdictPass,
		FailureSignature: "none",
		Config:           *cfg,
		Requests:         []replay.ReplayRequest{{Index: 1, Method: "POST", Path: "/checkout"}},
	}
	if err := replay.WriteYAML(passingPath, passArt); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if code := run([]string{"minimize", "--out", filepath.Join(dir, "min.yaml"), passingPath}, &stdout, &stderr); code != domain.ExitInvalidInput {
		t.Fatalf("expected exit 2 minimizing passing artifact, got %d (%s)", code, stderr.String())
	}

	localPath := filepath.Join(dir, "local-id-replay.yaml")
	localArt := *passArt
	localArt.AppImageDigest = "sha256:localonlyid"
	localArt.Verdict = domain.VerdictFail
	localArt.FailureSignature = "one_charge_per_checkout"
	if err := replay.WriteYAML(localPath, &localArt); err != nil {
		t.Fatal(err)
	}

	existingDir := filepath.Join(dir, "out-dir")
	if err := os.Mkdir(existingDir, 0o750); err != nil {
		t.Fatal(err)
	}

	flagCases := []struct {
		name string
		args []string
		want int
	}{
		{"replay_repeat_zero", []string{"replay", "--repeat", "0", localPath}, domain.ExitInvalidInput},
		{"replay_bad_format", []string{"replay", "--format", "xml", localPath}, domain.ExitInvalidInput},
		{"replay_require_digest_local_id", []string{"replay", "--require-digest", localPath}, domain.ExitInvalidInput},
		{"minimize_max_attempts_zero", []string{"minimize", "--max-attempts", "0", "--out", filepath.Join(dir, "m.yaml"), localPath}, domain.ExitInvalidInput},
		{"minimize_max_duration_zero", []string{"minimize", "--max-duration", "0s", "--out", filepath.Join(dir, "m.yaml"), localPath}, domain.ExitInvalidInput},
		{"minimize_confirm_too_high", []string{"minimize", "--confirm", "11", "--out", filepath.Join(dir, "m.yaml"), localPath}, domain.ExitInvalidInput},
		{"minimize_bad_format", []string{"minimize", "--format", "xml", "--out", filepath.Join(dir, "m.yaml"), localPath}, domain.ExitInvalidInput},
		{"minimize_empty_out", []string{"minimize", "--out", "   ", localPath}, domain.ExitInvalidInput},
		{"minimize_out_is_dir", []string{"minimize", "--out", existingDir, localPath}, domain.ExitInfraError},
	}
	for _, tc := range flagCases {
		t.Run(tc.name, func(t *testing.T) {
			stdout.Reset()
			stderr.Reset()
			if got := run(tc.args, &stdout, &stderr); got != tc.want {
				t.Fatalf("%s: got exit %d, want %d (stderr=%s)", tc.name, got, tc.want, stderr.String())
			}
		})
	}
}

func TestCmdPRReport(t *testing.T) {
	dir := t.TempDir()
	repPath := filepath.Join(dir, "report.json")
	rep := domain.RunReport{
		SchemaVersion: "1",
		RunID:         "run-pr-1",
		Scenario:      "crash-after-payment",
		AppImage:      "faultline/checkout:buggy-payment",
		Verdict:       domain.VerdictFail,
		Invariants: []domain.InvariantResult{
			{Name: "one_charge_per_checkout", Verdict: domain.VerdictFail, Actual: "2 charges"},
		},
	}
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(repPath, b, 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if code := run([]string{"pr-report"}, &stdout, &stderr); code != domain.ExitInvalidInput {
		t.Fatalf("expected exit 2 for 0 args, got %d", code)
	}
	if code := run([]string{"pr-report", "--post", repPath}, &stdout, &stderr); code != domain.ExitInvalidInput {
		t.Fatalf("expected exit 2 for --post without --repo/--pr, got %d", code)
	}

	outMD := filepath.Join(dir, "pr-comment.md")
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{
		"pr-report",
		"--out", outMD,
		"--repo", "pratyush122/faultline-backend-reliability",
		"--pr", "42",
		"--commit", "0123456789abcdef0123456789abcdef01234567",
		repPath,
	}, &stdout, &stderr); code != domain.ExitPass {
		t.Fatalf("expected exit 0 even on FAIL report, got %d (stderr=%s)", code, stderr.String())
	}
	data, err := os.ReadFile(outMD)
	if err != nil {
		t.Fatal(err)
	}
	md := string(data)
	if !strings.Contains(md, "<!-- faultline-reliability-report -->") || !strings.Contains(md, "one_charge_per_checkout") {
		t.Fatalf("unexpected generated PR comment:\n%s", md)
	}

	// Exercise --post against loopback httptest.Server using GITHUB_TOKEN env.
	posted := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		case r.Method == http.MethodPost:
			posted = true
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 77, "html_url": "https://example.test/77"})
		default:
			http.Error(w, "unexpected", http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()
	t.Setenv("GITHUB_TOKEN", "test_env_token")
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{
		"pr-report",
		"--post",
		"--github-api-url", srv.URL,
		"--repo", "pratyush122/faultline-backend-reliability",
		"--pr", "42",
		repPath,
	}, &stdout, &stderr); code != domain.ExitPass || !posted {
		t.Fatalf("expected --post success: code=%d posted=%v stderr=%s", code, posted, stderr.String())
	}
}
