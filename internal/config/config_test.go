package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestExampleConfigsValid(t *testing.T) {
	examples := []string{
		filepath.Join("..", "..", "configs", "examples", "basic-checkout.yaml"),
		filepath.Join("..", "..", "configs", "examples", "payment-response-dropped.yaml"),
		filepath.Join("..", "..", "configs", "examples", "crash-after-payment.yaml"),
		filepath.Join("..", "..", "configs", "examples", "duplicate-checkout.yaml"),
		filepath.Join("..", "..", "configs", "examples", "concurrent-last-item.yaml"),
		filepath.Join("..", "..", "configs", "examples", "commit-ack-dropped.yaml"),
		filepath.Join("..", "..", "configs", "examples", "before-commit-dropped.yaml"),
		filepath.Join("..", "..", "configs", "examples", "deploy-sigterm-graceful.yaml"),
		filepath.Join("..", "..", "configs", "examples", "deploy-sigterm-buggy.yaml"),
		filepath.Join("..", "..", "configs", "examples", "deploy-sigkill.yaml"),
	}
	for _, p := range examples {
		cfg, err := LoadFile(p)
		if err != nil {
			t.Fatalf("expected %s to be valid, got error: %v", p, err)
		}
		if cfg.Version != "1" {
			t.Fatalf("unexpected version %q in %s", cfg.Version, p)
		}
	}
}

func TestParseAndValidateRejectsUnsafeAndInvalid(t *testing.T) {
	base := func(override string) []byte {
		return []byte(`version: "1"
project:
  name: checkout-demo
  application:
    image: faultline/checkout:correct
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
  payment:
    type: fake
    image: faultline/payment-provider:local
    env_var: PAYMENT_API_URL
sandbox:
  cpu_limit: 1
  memory_limit: 512MiB
  pids_limit: 128
  timeout: 120s
  network: isolated
  privileged: false
` + override)
	}

	cases := []struct {
		name    string
		yaml    []byte
		wantErr string
	}{
		{
			name: "reject privileged true",
			yaml: []byte(strings.ReplaceAll(string(base(`scenario:
  name: smoke-test
  type: smoke
  request:
    method: POST
    path: /checkout
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`)), "privileged: false", "privileged: true")),
			wantErr: "schema validation failed",
		},
		{
			name: "reject host network",
			yaml: []byte(strings.ReplaceAll(string(base(`scenario:
  name: smoke-test
  type: smoke
  request:
    method: POST
    path: /checkout
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`)), "network: isolated", "network: host")),
			wantErr: "schema validation failed",
		},
		{
			name: "reject excessive memory",
			yaml: []byte(strings.ReplaceAll(string(base(`scenario:
  name: smoke-test
  type: smoke
  request:
    method: POST
    path: /checkout
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`)), "memory_limit: 512MiB", "memory_limit: 8GiB")),
			wantErr: "exceeds max",
		},
		{
			name: "reject path traversal",
			yaml: base(`scenario:
  name: smoke-test
  type: smoke
  request:
    method: POST
    path: /../../etc/passwd
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`),
			wantErr: "unsafe path sequence",
		},
		{
			name: "reject deploy block on smoke scenario",
			yaml: base(`scenario:
  name: smoke-test
  type: smoke
  request:
    method: POST
    path: /checkout
  deploy:
    duration: 5s
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`),
			wantErr: "only valid when scenario.type is \"deploy\"",
		},
		{
			name: "reject deploy without fault",
			yaml: base(`scenario:
  name: dep-test
  type: deploy
  request:
    method: POST
    path: /checkout
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`),
			wantErr: "scenario.fault is required for deploy",
		},
		{
			name: "reject deploy trigger_after >= duration",
			yaml: base(`scenario:
  name: dep-test
  type: deploy
  request:
    method: POST
    path: /checkout
  deploy:
    duration: 5s
    trigger_after: 5s
  fault:
    component: app_container
    event: during_shutdown
    action: send_sigterm
    occurrence: 1
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`),
			wantErr: "must be less than",
		},
		{
			name: "reject deploy non-lifecycle fault action",
			yaml: base(`scenario:
  name: dep-test
  type: deploy
  request:
    method: POST
    path: /checkout
  fault:
    component: app_container
    event: during_shutdown
    action: drop_response
    occurrence: 1
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`),
			wantErr: "lifecycle fault action",
		},
		{
			name: "reject app_container outside deploy",
			yaml: base(`scenario:
  name: crash-bad
  type: crash
  request:
    method: POST
    path: /checkout
  fault:
    component: app_container
    event: response_received
    action: kill_application
    occurrence: 1
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`),
			wantErr: "only valid for deploy",
		},
		{
			name: "reject during_shutdown outside deploy",
			yaml: base(`scenario:
  name: crash-bad-ev
  type: crash
  request:
    method: POST
    path: /checkout
  fault:
    component: payment_proxy
    event: during_shutdown
    action: drop_response
    occurrence: 1
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`),
			wantErr: "only valid for deploy",
		},
		{
			name: "reject deploy default trigger_after >= duration",
			yaml: base(`scenario:
  name: dep-short
  type: deploy
  request:
    method: POST
    path: /checkout
  deploy:
    duration: 1s
  fault:
    component: app_container
    event: during_shutdown
    action: send_sigterm
    occurrence: 1
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`),
			wantErr: "must be less than",
		},
		{
			name: "reject deploy drain_timeout below 1s",
			yaml: base(`scenario:
  name: dep-drain
  type: deploy
  request:
    method: POST
    path: /checkout
  deploy:
    duration: 5s
    drain_timeout: 500ms
  fault:
    component: app_container
    event: during_shutdown
    action: send_sigterm
    occurrence: 1
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`),
			wantErr: "at least 1s",
		},
		{
			name: "reject forbidden env var",
			yaml: []byte(strings.ReplaceAll(string(base(`scenario:
  name: smoke-test
  type: smoke
  request:
    method: POST
    path: /checkout
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`)), "env_var: DATABASE_URL", "env_var: LD_PRELOAD")),
			wantErr: "protected environment variable",
		},
		{
			name: "reject duplicate without concurrency",
			yaml: base(`scenario:
  name: dup-test
  type: duplicate
  request:
    method: POST
    path: /checkout
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`),
			wantErr: "scenario.concurrency is required",
		},
		{
			name: "reject crash without fault",
			yaml: base(`scenario:
  name: crash-test
  type: crash
  request:
    method: POST
    path: /checkout
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`),
			wantErr: "scenario.fault is required",
		},
		{
			name: "reject multi-document yaml",
			yaml: append(base(`scenario:
  name: smoke-test
  type: smoke
  request:
    method: POST
    path: /checkout
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`), []byte("\n---\nextra: true\n")...),
			wantErr: "multi-document",
		},
		{
			name: "reject unknown fault action",
			yaml: base(`scenario:
  name: crash-test
  type: crash
  request:
    method: POST
    path: /checkout
  fault:
    component: http_proxy
    event: response_received
    action: exec_host_shell
    occurrence: 1
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`),
			wantErr: "schema validation failed",
		},
		{
			name: "reject empty invariants",
			yaml: base(`scenario:
  name: smoke-test
  type: smoke
  request:
    method: POST
    path: /checkout
  verification:
    settle_timeout: 5s
    invariants: []`),
			wantErr: "schema validation failed",
		},
		{
			name: "reject tiny cpu_limit rounding to zero",
			yaml: []byte(strings.ReplaceAll(string(base(`scenario:
  name: smoke-test
  type: smoke
  request:
    method: POST
    path: /checkout
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`)), "cpu_limit: 1", "cpu_limit: 0.0000000001")),
			wantErr: "cpu_limit",
		},
		{
			name: "reject encoded path traversal",
			yaml: base(`scenario:
  name: smoke-test
  type: smoke
  request:
    method: POST
    path: /%2e%2e/secret
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`),
			wantErr: "unsafe path sequence",
		},
		{
			name: "reject reserved PYTHONPATH env var",
			yaml: []byte(strings.ReplaceAll(string(base(`scenario:
  name: smoke-test
  type: smoke
  request:
    method: POST
    path: /checkout
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`)), "env_var: DATABASE_URL", "env_var: PYTHONPATH")),
			wantErr: "protected environment variable",
		},
		{
			name: "reject reserved PYTHONHOME env var",
			yaml: []byte(strings.ReplaceAll(string(base(`scenario:
  name: smoke-test
  type: smoke
  request:
    method: POST
    path: /checkout
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`)), "env_var: DATABASE_URL", "env_var: PYTHONHOME")),
			wantErr: "protected environment variable",
		},
		{
			name: "reject forbidden transport header te",
			yaml: base(`scenario:
  name: smoke-test
  type: smoke
  request:
    method: POST
    path: /checkout
    headers:
      TE: trailers
  verification:
    settle_timeout: 5s
    invariants: [one_order_per_checkout]`),
			wantErr: "transport header",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseAndValidate(tc.yaml)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %q", tc.wantErr, err.Error())
			}
		})
	}
}

func TestValidateDeployConfigRejectsZeroWorkers(t *testing.T) {
	cfg, err := LoadFile(filepath.Join("..", "..", "configs", "examples", "deploy-sigterm-graceful.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Scenario.Deploy.Workers = 0
	if err := ValidateDeployConfig(cfg); err == nil || !strings.Contains(err.Error(), "between 1 and 32") {
		t.Fatalf("expected workers==0 rejection, got %v", err)
	}
}
