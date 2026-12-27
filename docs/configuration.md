# Faultline — Configuration Reference (v1)

All v1 configurations are validated against [`configs/schemas/faultline-v1.schema.json`](../configs/schemas/faultline-v1.schema.json) (JSON Schema Draft 2020-12) plus semantic and security checks in `internal/config`.

## Top-Level Sections

- `version`: Must be `"1"`.
- `project`: Project slug (`^[a-z0-9][a-z0-9-]{1,62}$`) and target `application` (`image`, `port`, `health_path`, `readiness_path`, `startup_timeout`).
- `dependencies`:
  - `database` (required): `type: postgres`, `version` (`"16"`, `"17"`, or `"18"`), `env_var` (target env var injected with Faultline DB/proxy DSN), `reset_strategy` (`template_clone`, `unlogged_snapshot`, or `fresh_database`).
  - `payment` (optional): `type: fake`, `image`, `env_var` (must differ from database `env_var`).
- `sandbox`: `cpu_limit` (`0 < x <= 4`), `memory_limit` (`<= 4GiB`), `pids_limit` (`16..1024`), `timeout` (`<= 30m`), `network: isolated`, `privileged: false`.
- `scenario`:
  - `type`: `smoke`, `crash`, `duplicate`, or `deploy`.
  - `request`: `method`, `path`, optional `headers` (supports `{{run_id}}` and `{{request_index}}` placeholders starting in Phase 2), optional `body`.
  - `concurrency` (required for `duplicate`): `requests`, `workers` (`<= requests`), `use_barrier`.
  - `fault` (required for `crash`): `component`, strict `event` enum, optional `match`, `action`, `occurrence`, optional `delay` (required for `delay_response`), optional `http_status` (required for `synthetic_http_error`).
  - `recovery`: `restart_application`, `retry_same_request`, `max_retries`.
  - `verification`: `settle_timeout` (`<= 5m`), unique non-empty `invariants` list.

## Examples

- [`configs/examples/basic-checkout.yaml`](../configs/examples/basic-checkout.yaml)
- [`configs/examples/payment-response-dropped.yaml`](../configs/examples/payment-response-dropped.yaml)
- [`configs/examples/crash-after-payment.yaml`](../configs/examples/crash-after-payment.yaml)
- [`configs/examples/duplicate-checkout.yaml`](../configs/examples/duplicate-checkout.yaml)
- [`configs/examples/concurrent-last-item.yaml`](../configs/examples/concurrent-last-item.yaml)
- [`configs/examples/commit-ack-dropped.yaml`](../configs/examples/commit-ack-dropped.yaml)
- [`configs/examples/before-commit-dropped.yaml`](../configs/examples/before-commit-dropped.yaml)
- [`configs/examples/deploy-sigterm-graceful.yaml`](../configs/examples/deploy-sigterm-graceful.yaml)
- [`configs/examples/deploy-sigterm-buggy.yaml`](../configs/examples/deploy-sigterm-buggy.yaml)
- [`configs/examples/deploy-sigkill.yaml`](../configs/examples/deploy-sigkill.yaml)

Validate any file with:

```powershell
go run ./cmd/faultline validate path/to/faultline.yaml
```
