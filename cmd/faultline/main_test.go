package main

import (
	"bytes"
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
