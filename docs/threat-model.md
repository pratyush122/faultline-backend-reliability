# Faultline — Threat Model

## 1. Assets to Protect

- Host Docker daemon and host filesystem
- Developer credentials, GitHub tokens, webhook secrets, cloud credentials
- Control-plane metadata database and audit history
- Sensitive fields in captured HTTP/DB traffic (headers, passwords, tokens, payment fields)

## 2. Trust Boundaries

- **Untrusted:** Target application images/code, PR commits, user-supplied YAML configs, imported replay artifacts, incoming webhook payloads.
- **Trusted:** Faultline control plane, read-only invariant checker DB role, CI reporting job (kept strictly separate from PR code execution).

## 3. Threats & Mitigations

| Threat | Mitigation |
| --- | --- |
| Privileged container escape / host takeover | Schema enforces `privileged: false` and `network: isolated`; Phase 2 adds `cap_drop: ["ALL"]`, `no-new-privileges:true`, `pids_limit`, bounded `tmpfs`, non-root user, no Docker socket, no host mounts |
| Malicious YAML / resource exhaustion | 1 MiB file limit, multi-document rejection, Draft 2020-12 schema with `additionalProperties: false`, bounded CPU (`<= 4`), memory (`<= 4 GiB`), PIDs (`16..1024`), and timeouts; forbidden env vars (`LD_PRELOAD`, `PATH`, `DOCKER_HOST`, `GITHUB_TOKEN`, `AWS_*`, `FAULTLINE_*`) |
| Path traversal in config or replay files | Rejects `..`, `\`, and `//` in configured paths; replay loader (Phase 7) validates digest pins and rejects host overrides |
| Secret leakage in logs/artifacts | `internal/telemetry` redacts `Authorization`, `Cookie`, `Set-Cookie`, API keys, tokens, passwords, card fields, and URL/DSN passwords before logging |
| Invariant SQL tampering | Dedicated read-only PostgreSQL role (`default_transaction_read_only = on`, `statement_timeout = '5s'`, single-statement queries); errors report `ERROR`/`INCONCLUSIVE`, never `PASS` |
| Untrusted PR code accessing GitHub secrets | Separate execution from reporting (`.github/workflows/faultline-pr.yml` runs tests with `contents: read` only; `pr-comment` executes zero PR code/binaries and holds job-scoped `pull-requests: write` for same-repo PRs only); never use privileged `pull_request_target` with untrusted checkout; SHA-pin all third-party GitHub Actions |
| Forged/replayed GitHub webhooks & fork abuse | `POST /webhooks/github` enforces fail-closed HMAC-SHA256 (`503` when secret unset, `401` on mismatch), `1 MiB` body cap (`413`), strict `X-GitHub-Delivery` PK deduplication, immutable 40-hex commit SHAs, and default-deny auto-execution for fork PRs (including missing `head.repo`) |
| Markdown / HTML injection via untrusted PR reports | `github.RenderMarkdownReport` allowlists verdicts, escapes `\`, `|`, `[`, `]`, `(`, `)`, `!`, `<`, `>`, backticks, newlines, BiDi/control runes, DSNs, Bearer tokens, and spoofed `<!-- faultline-reliability-report -->` markers; `faultline-pr.yml` matches only `github-actions[bot]` comments and rejects symlinks |
| Orphaned containers after runner crash | Label every resource (`faultline.managed=true`, `faultline.run_id=<uuid>`) for automatic startup and CLI cleanup |
| Public multi-tenant hosting | Local Docker Compose is **not** a sufficient security boundary for arbitrary untrusted public workloads; stronger VM/microVM isolation is required before public hosted execution |
