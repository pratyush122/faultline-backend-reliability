# Reusable GitHub Action & SARIF Output

Faultline ships a root composite GitHub Action (`action.yml`) and native OASIS **SARIF v2.1.0** output so invariant violations appear directly in pull request checks and **Security → Code Scanning**.

## Quickstart (6-line workflow step)

```yaml
- name: Faultline reliability check
  uses: pratyush122/faultline-backend-reliability@v1.2.0
  with:
    config: configs/examples/basic-checkout.yaml
    image: my-org/my-service:${{ github.sha }}
    sarif-file: faultline-artifacts/results.sarif
```

## Full workflow with GitHub Code Scanning (`upload-sarif`)

```yaml
name: Faultline Reliability

on:
  pull_request:
    branches: [main]

permissions:
  contents: read
  security-events: write

jobs:
  reliability:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@<pinned-40-char-sha>
        with:
          persist-credentials: false

      - name: Run Faultline
        id: faultline
        uses: pratyush122/faultline-backend-reliability@v1.2.0
        with:
          config: configs/examples/crash-after-payment.yaml
          image: my-org/my-service:${{ github.sha }}
          out-dir: faultline-artifacts
          sarif-file: faultline-artifacts/results.sarif

      - name: Upload SARIF to Code Scanning
        if: always() && hashFiles(steps.faultline.outputs.sarif-file) != ''
        uses: github/codeql-action/upload-sarif@<pinned-40-char-sha>
        with:
          sarif_file: ${{ steps.faultline.outputs.sarif-file }}
```

Replace `<pinned-40-char-sha>` with the verified 40-character commit SHA of the current action release you trust.

## Inputs

| Input | Required | Default | Description |
| --- | --- | --- | --- |
| `version` | No | `v1.2.0` | Faultline release tag (`vX.Y.Z[-prerelease]`) downloaded and SHA-256 verified from GitHub Releases, or `source` to build from the action checkout. |
| `config` | **Yes** | — | Path to the Faultline YAML scenario configuration. |
| `image` | No | `""` | Optional override for the target application container image. |
| `demo-mode` | No | `"false"` | Pass `--demo-mode` (`FAULTLINE_DEMO_MODE=true`) to the target application container. |
| `out-dir` | No | `faultline-artifacts` | Directory for `report.json`, `events.jsonl`, and `report.html`. |
| `sarif-file` | No | `faultline-artifacts/results.sarif` | Output path for the SARIF v2.1.0 file (refuses directories and symlinks). |
| `fail-on-violation` | No | `"true"` | Exit non-zero when Faultline returns a non-zero exit code. |

## Outputs

| Output | Description |
| --- | --- |
| `exit-code` | Raw exit code from `faultline run` (`0`=PASS, `1`=FAIL, `2`=invalid input, `3`=infra error, `4`=inconclusive, `5`=cancelled). |
| `verdict` | Overall verdict (`PASS`, `FAIL`, `INCONCLUSIVE`, `ERROR`, `SKIPPED`, or `CANCELLED`). |
| `sarif-file` | Path to the generated SARIF v2.1.0 file. |

## CLI SARIF Commands

Emit SARIF alongside normal terminal or JSON output in a single invocation:

```bash
faultline run --out faultline-artifacts --sarif-out faultline-artifacts/results.sarif configs/examples/basic-checkout.yaml
```

Stream SARIF directly to stdout:

```bash
faultline run --format sarif configs/examples/basic-checkout.yaml > results.sarif
```

Convert one or more existing `report.json` files (up to 100 files, 16 MiB each, 64 MiB aggregate, unique `run_id`, `schema_version == "1"`):

```bash
faultline sarif --out results.sarif reports/basic/report.json reports/crash/report.json
```

## Security & SARIF Mapping

- **Command-injection hardening:** `action.yml` passes all inputs strictly through `env:` (no `${{ inputs.* }}` interpolation inside shell scripts), validates release tags and booleans, rejects control characters, and refuses symlink/directory output paths.
- **Release integrity:** Downloaded `faultline_linux_amd64` / `faultline_linux_arm64` binaries are verified over HTTPS (`--proto '=https' --tlsv1.2`) against `checksums.txt` SHA-256 digests before execution.
- **SARIF severity mapping:** `PASS` and `SKIPPED` emit zero results. `FAIL` maps to `"error"`; `ERROR`, `INCONCLUSIVE`, and unknown verdicts map to `"warning"`. An `infra_error` warning is emitted when a report has no invariant results.
- **Redaction & fingerprinting:** All messages, locations, and properties (`run_id`, `scenario`, `scenario_type`, `verdict`, `expected`, `actual`) are redacted via `telemetry.RedactDSN`, host paths are stripped to basenames, and `partialFingerprints.primaryLocationLineHash` hashes the rule, project, scenario, scenario type, and sanitized URI deterministically across re-runs.

## Prerequisite Note

Scenarios that use Faultline's loopback relay or fault proxies expect the corresponding local Docker images (`faultline/netrelay:local`, `faultline/httpproxy:local`, `faultline/pgproxy:local`) to be pre-built or available on the runner before invoking the action.
