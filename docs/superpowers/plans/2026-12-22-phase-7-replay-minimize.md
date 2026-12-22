# Phase 7 — Digest-Pinned Replay & Causal-Preserving Delta Debugging (`ddmin`) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use Swarm parallel workers for disjoint packages (`replay-eng`, `minimize-eng`, `phase7-reviewer`) with TDD (RED → GREEN) and strict contract freeze before parallel edits. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Implement digest-pinned failure reproduction (`faultline replay`) with honest `m/k` flakiness reporting and causal-preserving delta debugging (`faultline minimize`) that shrinks multi-request failing artifacts into locally 1-minimal reproducers while preserving the exact invariant failure signature.

**Architecture:**
- `internal/replay/`: Exports `ComputeFailureSignature`, `RunFunc`, `LoadYAML` (bounded, strict single-document YAML decoding, `schema_version == "1"`), and `Reproduce` (repo `@sha256:` digest pinning vs local image ID honesty, `--image` fix-verification override, `m/k` flakiness classification, separate `InfraErrors` tracking). Avoids any import cycle with `internal/runner` by accepting `RunFunc`.
- `internal/minimize/`: Implements Zeller delta debugging (`Minimize`) over `art.Requests` with causal preservation (retains at least one request matching any `fault_triggered` `CorrelationID`, preserves subsequence order), subset memoization cache, bounded attempt/time budgets, `ConfirmRuns` `m/k` verification on the minimized artifact, and `Config.Scenario.Concurrency` resizing for `duplicate` scenarios.
- `internal/runner/`: Adds optional `RequestsOverride []replay.ReplayRequest` on `runner.Options`, skips any header whose value equals `telemetry.RedactedValue` (`"[REDACTED]"`), and supports both `duplicate` and sequential replay.
- `cmd/faultline/` (`0.7.0-phase7`): Adds `faultline replay` and `faultline minimize` subcommands with CI-friendly exit codes and JSON/terminal output.
- `.github/workflows/phase7-e2e.yml`: Captures real 10-request `buggy-race` and `crash-after-payment` `replay.yaml` artifacts on `ubuntu-latest`, reproduces both via `faultline replay`, minimizes `buggy-race` from 10 requests down to 2 via `faultline minimize`, replays the minimized artifact (confirming identical failure signature) and verifies `--image faultline/checkout:correct` exits `0`.

**Tech Stack:** Go 1.27 standard library, `gopkg.in/yaml.v3`, existing `internal/{config,domain,driver,faults,invariants,replay,reports,runner,sandbox,telemetry}`, GitHub Actions (`ubuntu-latest`).

**Spec:** `AGENTS.md`, `docs/setup-log.md` (recording `a62c68d` 7/7 green run IDs alongside Phase 7).

## Global Constraints
- Sole authorship: `Pratyush Mishra <135117986+pratyush122@users.noreply.github.com>`, zero AI attribution or `Co-authored-by:` trailers.
- Keep all local toolchains/caches/temp files on `D:`; real Docker E2E runs on `ubuntu-latest` GitHub Actions (`$0`).
- Zero import cycles (`internal/replay` and `internal/minimize` must NOT import `internal/runner`).
- Never send literal `"[REDACTED]"` header values over HTTP during replay.
- Never fabricate test output, determinism claims, or reproduction counts — report `exact_boundary` vs `best_effort`, local image ID vs `@sha256:` repo digest, and `m/k` flakiness rate honestly.
- Stop cleanly at the Phase 7 milestone boundary.

## Review Focus
1. `LoadYAML`: rejects empty, missing, `> 16 MiB`, multi-document YAML, unknown fields, non-`"1"` `schema_version`, empty `run_id`, and malformed fields without leaking secrets.
2. Digest pinning honesty: repo digest (`@sha256:`) sets `DigestPinned: true`; local Docker ID (`sha256:...`) or empty digest falls back to `AppImage` with `DigestPinned: false` (and returns an explicit error when `RequireDigest: true`).
3. Infra errors during replay (`VerdictError` / `VerdictInconclusive`) are NOT counted as reproduced invariant bugs — reported via `InfraErrors` and classified `"inconclusive"` when `Reproduced == 0 && InfraErrors > 0`.
4. `ddmin` causal preservation: never emits an empty request slice, never removes the last request matching a `fault_triggered` event's `CorrelationID`, deduplicates identical candidate index sets, honors `MaxAttempts`/`MaxDuration`/`ctx`, and adjusts `Config.Scenario.Concurrency` for `duplicate` replays.
5. `faultline replay` against `--image faultline/checkout:correct` exits `0` when the bug no longer reproduces; `faultline minimize` rejects `failure_signature: none` with exit `2`.

---

### Task 1: Replay loader & reproduction engine (`internal/replay`, owned by `replay-eng`)
- Files: `internal/replay/artifact.go` (frozen contract + `LoadYAML`), `internal/replay/runner.go`, `internal/replay/artifact_test.go`, `internal/replay/runner_test.go`.
- Interfaces:
  - `ComputeFailureSignature(results []domain.InvariantResult) string`
  - `type RunFunc func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, requests []ReplayRequest) (*domain.RunReport, error)`
  - `LoadYAML(path string) (*Artifact, error)`
  - `Reproduce(ctx context.Context, art *Artifact, opts ReplayOptions, runFn RunFunc) (*ReplayResult, error)`
- Tests: `TestLoadYAMLRoundTripAndRejectsInvalid`, `TestReproduceDeterministicFlakyNonReproducedAndInfra`, `TestReproduceDigestPinningAndRequireDigest`, `TestReproduceContextCancel`.

### Task 2: Causal-preserving delta debugging (`internal/minimize`, owned by `minimize-eng`)
- Files: `internal/minimize/ddmin.go`, `internal/minimize/ddmin_test.go`.
- Interfaces:
  - `Minimize(ctx context.Context, art *replay.Artifact, opts Options, runFn replay.RunFunc) (*Result, error)`
- Tests: `TestMinimizeShrinks10RequestBurstTo2`, `TestMinimizePreservesFaultCorrelatedRequest`, `TestMinimizeMemoizesAndRespectsBudget`, `TestMinimizeReportsFlakyConfirmation`, `TestMinimizeRejectsPassingArtifact`, `TestMinimizeBaselineNotReproduced`, `TestMinimizeAdjustsDuplicateConcurrency`.

### Task 3: Runner override, CLI commands, E2E workflow, & docs (owned by coordinator)
- Files: `internal/runner/runner.go`, `internal/runner/runner_test.go`, `cmd/faultline/main.go`, `cmd/faultline/main_test.go`, `.github/workflows/phase7-e2e.yml`, `docs/phases/phase-7.md`, `docs/setup-log.md`, `README.md`.
- Wire `RequestsOverride`, skip `"[REDACTED]"` headers, add `faultline replay` and `faultline minimize` (`0.7.0-phase7`), update `phase7-e2e.yml` with real `buggy-race` 10→2 minimization + `crash-after-payment` replay + `--image correct` exit `0` check + `if: always()` leak check.

### Task 4: Independent Swarm verification & CI gate (`phase7-reviewer`)
- Run fresh read-only review across the complete Phase 7 diff (`a62c68d..HEAD`).
- Fix all Critical/Important findings via TDD, run `go vet ./...`, `go test -count=1 ./...`, build all 4 binaries, push, and verify ALL 8 GitHub Actions workflows pass.
