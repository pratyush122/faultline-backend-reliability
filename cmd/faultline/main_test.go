package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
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
