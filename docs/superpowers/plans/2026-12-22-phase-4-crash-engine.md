# Phase 4 — Crash Engine & Replay Artifact Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans or superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Trigger deterministic container crash/stop/restart faults (`kill_application`, `stop_application`, `send_sigterm`, `send_sigkill`, `restart_application`) precisely at HTTP/payment boundaries (without giving the proxy a Docker socket), recover and retry the original request, verify persistent-data invariants, and emit a portable `replay.yaml` artifact.

**Architecture:** `httpproxy` adds a `hold_for_trigger` action paired with authenticated management endpoints (`GET /trigger/wait` long-poll and `POST /trigger/release`) on `:19001` (already isolated to `mgmt` network + constant-time Bearer token). When `POST /charges 201` hits occurrence 1, the proxy holds the response, wakes the host runner's `internal/faults` controller in <1 ms, waits for the runner to execute the Docker lifecycle action (`SIGKILL`/`SIGTERM`/stop/restart via `domain.Runtime`), and then aborts the held response before the target app can observe `201`. After readiness recovery and sticky-key retry, `internal/replay` writes a redacted, versioned `replay.yaml` artifact alongside `report.json`, `events.jsonl`, and `report.html`.

**Tech Stack:** Go 1.27, Docker Engine SDK (`github.com/docker/docker/client`), `net/http`, `gopkg.in/yaml.v3`, PostgreSQL 18 (`postgres:18-alpine`), GitHub Actions (`ubuntu-latest`).

**Spec:** `AGENTS.md`, `docs/architecture.md`, `docs/threat-model.md`, `configs/examples/crash-after-payment.yaml`.

## Global Constraints

- Never mount the Docker socket into `httpproxy`, `netrelay`, or target app containers.
- Keep `httpproxy` control port `:19001` bound to `mgmt` interface (`-control-bind-mgmt`) and protected by constant-time `Authorization: Bearer <FAULTLINE_CONTROL_TOKEN>`.
- Redact all secrets (`Authorization`, cookies, API keys, passwords, tokens, DSN passwords) before writing `replay.yaml`, logs, or events.
- Record every commit solely as `Pratyush Mishra <135117986+pratyush122@users.noreply.github.com>` with zero AI co-author trailers.
- Keep all local toolchains/caches on `D:`; verify Docker E2E on `ubuntu-latest` GitHub Actions (`$0`).

## Review Focus

1. Target app crashes or runner cancels while `httpproxy` is holding a response: the held HTTP handler must unblock via context cancel or bounded `HoldTimeout` (`10s`), never leaking a goroutine forever.
2. Runner retries `GET /trigger/wait` or receives `204 No Content` on long-poll timeout: must exit cleanly without triggering a spurious crash after the scenario ends.
3. App container receives `kill_application` after `POST /charges 201`, then fails to restart or fails `/ready` within `startup_timeout`: runner must record `recovery_failed` and report `ERROR` (exit `3`), never `PASS`.
4. `replay.yaml` contains sensitive request headers (e.g. `Authorization`, `Cookie`, `X-API-Key`): must redact them before serializing to disk.
5. `crash-after-payment.yaml` has `recovery.restart_application: false` or `max_retries: 0`: controller must respect config and still execute the invariant check cleanly against persisted DB/ledger state.

---

### Task 1: Add `hold_for_trigger` and `/trigger/{wait,release}` to `internal/proxy/http`

**Files:**
- Modify: `internal/proxy/http/proxy.go`
- Test: `internal/proxy/http/proxy_test.go`

**Interfaces:**
- Consumes: `Options.ControlToken`, `FaultRule`, `ControlHandler()`
- Produces:
  - `FaultRule.Action` supports `"hold_for_trigger"` and `FaultRule.HoldTimeout string` (default `10s`, max `60s`)
  - `GET /trigger/wait` → `200 JSON TriggerEvent{Rule FaultRule, Event domain.Event}` when a rule fires, or `204 No Content` on timeout (`?timeout=5s`, capped `30s`)
  - `POST /trigger/release` (optional `{"drop": true}`) → releases held request (aborts TCP socket if `drop: true`, else forwards upstream response)

- [ ] **Step 1: Write failing unit tests** in `internal/proxy/http/proxy_test.go`:
  - `TestHoldForTriggerBlocksUntilReleasedAndAborts` (verifies upstream committed `201`, `GET /trigger/wait` unblocks with rule+event, held client stays blocked until `POST /trigger/release` with `{"drop":true}` aborts it)
  - `TestHoldForTriggerUnblocksOnTimeout` (verifies held response terminates cleanly after short `hold_timeout` without hanging)
  - `TestTriggerWaitRequiresBearerToken` (verifies `401` without valid `ControlToken`)
- [ ] **Step 2: Run tests to verify RED**: `go test -count=1 ./internal/proxy/http` → expected FAIL.
- [ ] **Step 3: Implement `hold_for_trigger` + `/trigger/wait` + `/trigger/release` in `internal/proxy/http/proxy.go`**.
- [ ] **Step 4: Run tests to verify GREEN**: `go test -count=1 -v ./internal/proxy/http` → expected PASS.
- [ ] **Step 5: Commit** (only after Milestone A green).

---

### Task 2: Add `internal/faults` Crash Controller

**Files:**
- Create: `internal/faults/controller.go`
- Test: `internal/faults/controller_test.go`

**Interfaces:**
- Consumes: `domain.Runtime`, `httpproxy.TriggerEvent`
- Produces:
  - `IsLifecycleAction(action string) bool` (`kill_application`, `stop_application`, `send_sigterm`, `send_sigkill`, `restart_application`)
  - `ExecuteLifecycleAction(ctx context.Context, rt domain.Runtime, action string) error`
  - `Controller.WatchAndApply(ctx context.Context, controlURL, token, action string, restart bool, onEvent func(component, eventType, corrID string, payload any)) (applied bool, err error)`

- [ ] **Step 1: Write failing unit tests** in `internal/faults/controller_test.go`:
  - Fake `domain.Runtime` recording calls; test `kill_application`, `stop_application`, `send_sigterm`, `send_sigkill`, `restart_application`, unknown action error, and context-canceled wait before trigger fires (`applied == false`, `err == nil` or canceled).
  - Test against real `httptest.NewServer(proxy.ControlHandler())` verifying `WatchAndApply` executes `KillApp` on trigger, then calls `POST /trigger/release {"drop":true}`, and respects `restart=true` calling `StartApp` + `WaitReady`.
- [ ] **Step 2: Run tests to verify RED**: `go test -count=1 ./internal/faults` → expected FAIL.
- [ ] **Step 3: Implement `internal/faults/controller.go`** with bounded HTTP timeouts and `onEvent` emissions (`crash_action_started`, `crash_action_completed`, `app_restarted`, `app_recovered`).
- [ ] **Step 4: Run tests to verify GREEN**: `go test -count=1 -v ./internal/faults` → expected PASS.

---

### Task 3: Add `internal/replay` Artifact Writer

**Files:**
- Create: `internal/replay/artifact.go`
- Test: `internal/replay/artifact_test.go`

**Interfaces:**
- Consumes: `*config.Config`, `*domain.RunReport`
- Produces:
  - `type Artifact struct { SchemaVersion, FaultlineVersion, RunID, Project, Scenario, AppImage, AppImageDigest string; Seed int64; Config *config.Config; Requests []domain.RequestRecord; FaultSchedule []domain.Event; FailureSignature string; Verdict domain.Verdict; ReplayMode string }`
  - `BuildArtifact(cfg *config.Config, report *domain.RunReport, imageDigest string) *Artifact` (redacts `cfg.Scenario.Request.Headers` and `report.Requests[i].Headers`, computes deterministic `FailureSignature` from sorted failed invariant names)
  - `WriteYAML(path string, art *Artifact) error` (0600 permissions)

- [ ] **Step 1: Write failing unit tests** in `internal/replay/artifact_test.go`:
  - Verifies `Authorization`/`Cookie`/`X-API-Key` redacted in both `Config` and `Requests`, `FailureSignature` deterministic across runs, `WriteYAML` produces valid YAML readable back into `Artifact`, and `ReplayMode` is `"exact_boundary"` when deterministic faults triggered else `"best_effort"`.
- [ ] **Step 2: Run tests to verify RED**: `go test -count=1 ./internal/replay`.
- [ ] **Step 3: Implement `internal/replay/artifact.go`**.
- [ ] **Step 4: Run tests to verify GREEN**: `go test -count=1 -v ./internal/replay`.

---

### Task 4: Wire Crash Engine + `replay.yaml` into `internal/runner`, `internal/sandbox`, and CLI

**Files:**
- Modify: `internal/sandbox/docker.go` (add `PaymentProxyToken() string`, `AppImageDigest(ctx) string`, `SendSignal(ctx, sig string) error`)
- Modify: `internal/runner/runner.go` (accept lifecycle actions in `ValidateExecutionSupport`, translate to `hold_for_trigger`, run `faults.Controller` concurrently with attempt 1, wait recovery, retry sticky key, record `replay.yaml` artifact)
- Modify: `cmd/faultline/main.go` (bump `Version` to `0.4.0-phase4`)
- Test: `internal/runner/runner_test.go`

- [ ] **Step 1: Write failing unit test** in `internal/runner/runner_test.go`:
  - `ValidateExecutionSupport` accepts `crash-after-payment.yaml` (`payment_proxy` + `kill_application`), still rejects `postgres_proxy` and `duplicate`.
  - Helper `translateFaultRuleForProxy` maps `kill_application` → `hold_for_trigger` with `HoldTimeout: "10s"`.
- [ ] **Step 2: Run tests to verify RED**.
- [ ] **Step 3: Implement sandbox methods, runner wiring, and `replay.yaml` emission**.
- [ ] **Step 4: Run `go vet ./...`, `go test -count=1 ./...`, and builds (`faultline`, `httpproxy`, `netrelay`)**.

---

### Task 5: Add Real Docker Phase 4 E2E CI & Docs

**Files:**
- Create: `.github/workflows/phase4-e2e.yml`
- Create: `docs/phases/phase-4.md`
- Modify: `README.md`, `docs/setup-log.md`

- [ ] Run real Docker E2E on `ubuntu-latest`:
  - `crash-after-payment.yaml` on `buggy-payment` → **exit `1`**, `one_charge_per_checkout: FAIL`, `fault_triggered` + `crash_action_completed` + `app_recovered` in `events.jsonl`, `replay.yaml` exists and redacted.
  - `crash-after-payment.yaml` on `correct` → **exit `0`**, all 3 invariants `PASS` (1 order, 1 charge, stock 9), `replay.yaml` exists.
  - Zero leaked `faultline.managed=true` Docker containers or networks.
- [ ] Dispatch fresh Senior Code Reviewer subagent on Phase 4 diff before finishing.
