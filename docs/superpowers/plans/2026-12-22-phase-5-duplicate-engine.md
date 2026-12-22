# Phase 5 — Duplicate-Request Engine & Static Snapshot Export Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans or superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add barrier-synchronized concurrent HTTP execution for `scenario.type: duplicate`, verify `buggy-race`/`buggy-inventory` fail while `correct` passes against real Docker + PostgreSQL 18, and export redacted multi-run `snapshot.json` bundles for the free GitHub Pages dashboard (`static-demo` mode).

**Architecture:** `internal/driver` builds requests before a shared `sync.WaitGroup` + `close(release)` barrier using a tuned `http.Transport` (`MaxConnsPerHost >= workers`). `internal/runner` dispatches `duplicate` scenarios through `driver.RunConcurrent` while writing thread-safely to `EventRecorder`. `internal/reports/snapshot.go` + `faultline snapshot` aggregate real `report.json` runs into a redacted `snapshot.json` artifact ready for Phase 10.

**Tech Stack:** Go 1.27 standard library (`net/http`, `sync`, `encoding/json`), Docker Engine SDK, PostgreSQL 18, GitHub Actions (`ubuntu-latest`).

**Spec:** `AGENTS.md`, `docs/blueprint-review.md`, `docs/architecture.md`.

## Global Constraints

- Keep `MaxConnsPerHost` and `MaxIdleConnsPerHost` sized to `workers` so Go's HTTP transport does not artificially serialize concurrency.
- Record sanitized headers (`telemetry.RedactHeaders`) and double-redact `snapshot.json` payloads before writing public static demo output.
- Commit solely as `Pratyush Mishra <135117986+pratyush122@users.noreply.github.com>` with zero AI co-author trailers.
- Keep all local toolchains/caches on `D:`; run real Docker E2E on `ubuntu-latest` GitHub Actions (`$0`).

## Review Focus

1. Barrier deadlock if `ctx` cancels before all workers reach the gate: barrier wait must select on `<-ctx.Done()` and exit cleanly.
2. `workers > requests`: clamp barrier participant count to `min(workers, requests)`.
3. Unsorted completion order: returned `[]domain.RequestRecord` must be ordered deterministically by `Index` (`1..N`).
4. Snapshot safety: `faultline snapshot` must reject missing/invalid JSON files and double-redact any sensitive headers/DSNs.
5. `duplicate` config with `concurrency.requests > 0`: `ExpectedCheckouts` reflects distinct idempotency keys rather than raw request count.

---

### Task 1: Barrier-synchronized concurrent driver (`internal/driver`)
- Create `internal/driver/concurrent.go` + `internal/driver/concurrent_test.go`.
- Test simultaneous barrier arrival (10 workers reach server concurrently before server releases gate), unsorted completion ordering returned sorted by `Index`, header redaction, and context cancellation unblocking barrier without deadlock.

### Task 2: Static trace snapshot exporter (`internal/reports/snapshot.go`)
- Create `internal/reports/snapshot.go` + `internal/reports/snapshot_test.go`.
- Test bundling multiple `report.json` files into `DemoSnapshot`, double-redaction of headers/event payloads/DSNs, and rejecting invalid JSON inputs.

### Task 3: Runner + CLI + Examples wiring
- Modify `internal/runner/runner.go` (`ValidateExecutionSupport` accepts `"duplicate"`, dispatches via `driver.RunConcurrent`, emits `barrier_released`).
- Modify `cmd/faultline/main.go` (bump `0.5.0-phase5`, add `faultline snapshot --out <file> <report.json>...`).
- Create `configs/examples/duplicate-checkout.yaml` and `configs/examples/concurrent-last-item.yaml`; add both to `config_test.go`, `Makefile`, `ci.yml`, `docs/configuration.md`.

### Task 4: Phase 5 E2E Workflow & Independent Code Review
- Create `.github/workflows/phase5-e2e.yml` testing `duplicate-checkout.yaml` (`correct` exit `0`, `buggy-race` exit `1`), `concurrent-last-item.yaml` (`correct` exit `0`, `buggy-inventory` exit `1`), `faultline snapshot` output integrity, and zero leaked Docker resources.
- Run fresh Senior Code Reviewer on Phase 5 diff and resolve any Critical/Important findings.
