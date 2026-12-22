# Phase 7 — Digest-Pinned Replay & Causal-Preserving Delta Debugging (`ddmin`)

## Scope

- `internal/replay/`:
  - `artifact.go`: Frozen `RunFunc`, exported `ComputeFailureSignature`, strict `LoadYAML` (`16 MiB` limit, `KnownFields(true)`, single-document check, `schema_version == "1"`), atomic `0o600` `WriteYAML` wrapping filesystem errors in `ErrArtifactIO`, `ResolveReplayImage` (distinguishes pullable `@sha256:` repo digests from local Docker IDs and `--image` overrides), and `notify_only` kept as `best_effort`.
  - `runner.go`: `Reproduce` running `1..50` attempts with honest `m/k` flakiness rate, `exact_boundary` vs `best_effort` mode, separate `InfraErrors` tracking (never counting infra errors as reproduced app bugs), and classification (`reproduced`, `flaky`, `not_reproduced`, `inconclusive`, `passed`, `regressed`).
- `internal/minimize/ddmin.go`: Zeller delta debugging over `art.Requests` with causal preservation (never drops the last request matching a `fault_triggered` `CorrelationID`, preserves subsequence order), subset memoization cache, attempt/duration budgets, post-minimization `ConfirmRuns` `m/k` verification, and `Config.Scenario.Concurrency` resizing for `duplicate` scenarios.
- `internal/runner/runner.go`: Optional `Options.RequestsOverride` supporting replay of both `duplicate` and sequential (`smoke`/`crash`) scenarios while stripping any `"[REDACTED]"` header placeholders so secrets are never sent literally over HTTP.
- `cmd/faultline/` (`0.7.0-phase7`):
  - `faultline replay [--repeat K] [--image ref] [--require-digest] [--format terminal|json] <replay.yaml>`
  - `faultline minimize [--max-attempts N] [--max-duration D] [--confirm K] [--image ref] [--require-digest] [--format terminal|json] --out <minimized.yaml> <replay.yaml>`
- `.github/workflows/phase7-e2e.yml`: Real Docker + PostgreSQL 18 E2E proving `buggy-race` 10-request replay (`2/2`, exit `1`), `ddmin` minimization shrinking 10 requests → 2 requests, replaying the minimized `replay.yaml` (`exit 1`, identical signature), verifying `--image faultline/checkout:correct` exits `0`, and replaying `crash-after-payment` (`exact_boundary`, exit `1`).

## Exit Codes

| Command | Code | Meaning |
| --- | --- | --- |
| `faultline replay` | `0` | Passing artifact stayed passing, or bug artifact did not reproduce |
| `faultline replay` | `1` | Failure signature reproduced (`reproduced` / `flaky` / `regressed`) |
| `faultline replay` | `2` | Invalid CLI usage or artifact YAML |
| `faultline replay` | `3` | Infrastructure error |
| `faultline replay` | `4` | Inconclusive (infra errors prevented verification) |
| `faultline replay` | `5` | Cancelled or timed out |
| `faultline minimize` | `0` | Minimization succeeded (`minimized` or `already_minimal`) |
| `faultline minimize` | `2` | Invalid CLI usage, passing artifact (`none`), or invalid YAML |
| `faultline minimize` | `3` | Filesystem write failure |
| `faultline minimize` | `4` | `baseline_not_reproduced`, `budget_exhausted`, `inconclusive`, or `unconfirmed` |
| `faultline minimize` | `5` | Cancelled or timed out |

## Known Limitations

- Local Docker image IDs (`sha256:...`) are not registry-pullable; `ResolveReplayImage` marks them `digest_pinned: false` honestly and falls back to `app_image`. Only `@sha256:` repo digests set `digest_pinned: true`.
- Random seeds alone cannot guarantee deterministic OS/network/database scheduling for concurrent `duplicate` races; those replays are honestly labeled `best_effort` with `m/k` reproduction rate.
- `ddmin` finds a locally 1-minimal reproducer within the configured attempt/time budget, not necessarily the global minimum.
