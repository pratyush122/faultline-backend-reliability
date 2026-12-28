# Faultline Control-Plane REST API (`v1`)

Base path: `/api/v1` · Strict JSON (`1 MiB` max body, unknown fields rejected) · Security headers: `X-Request-Id`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `Cache-Control: no-store`.

## Authentication & RBAC (Fail-Closed)

- **API endpoints** accept either:
  - Static `Authorization: Bearer <FAULTLINE_API_TOKEN>` (maps to `admin`), or
  - Optional **OIDC JWT** (`FAULTLINE_OIDC_ISSUER`, `FAULTLINE_OIDC_AUDIENCE`, optional `FAULTLINE_OIDC_JWKS_URL`, `FAULTLINE_OIDC_ROLE_CLAIM`, `FAULTLINE_OIDC_ADMIN_ROLES`, `FAULTLINE_OIDC_OPERATOR_ROLES`, `FAULTLINE_OIDC_VIEWER_ROLES`). Enforces `RS256`/`RS384`/`RS512`/`ES256`/`ES384` only (`alg=none` and `HS*` rejected) and HTTPS issuer/JWKS URLs.
- **RBAC tiers:** `viewer` (read-only `GET` + `/scenarios/validate`), `operator` (create/update projects, scenarios, runs, cancel/replay, invariant suggest/create/approve/reject/execute), `admin` (`DELETE`, GitHub installation mutations, `GET /api/v1/audit-logs`).
- **Internal worker registration/heartbeat endpoints** strictly require the **distinct** `Authorization: Bearer <FAULTLINE_WORKER_TOKEN>` (OIDC user tokens are never accepted).
- Public probes: `GET /health/live`, `GET /health/ready`, `GET /metrics` (low-cardinality Prometheus metrics; no `run_id` labels).
- The API refuses to start if either static token is missing or equal.

## Error Format

```json
{
  "error": {
    "code": "invalid_input",
    "message": "idempotency_key reused with different run payload",
    "request_id": "..."
  }
}
```

## Endpoints

| Method | Path | Auth | Notes |
| --- | --- | --- | --- |
| `GET` | `/health/live` | Public | Liveness check |
| `GET` | `/health/ready` | Public | DB ping + queue depth (`503` if DB unavailable) |
| `GET` | `/metrics` | Public | Prometheus exposition (`faultline_api_requests_total`, `faultline_runs_created_total`, `faultline_job_queue_depth`) |
| `POST` | `/api/v1/projects` | API | Create project (`201`) |
| `GET` | `/api/v1/projects` | API | List projects (`limit`, `offset`) |
| `GET` | `/api/v1/projects/{id}` | API | Get project |
| `PATCH` | `/api/v1/projects/{id}` | API | Update repo URL, branch, config |
| `DELETE` | `/api/v1/projects/{id}` | API | Delete project (`204`) |
| `POST` | `/api/v1/projects/{id}/scenarios` | API | Create validated scenario (`201`) |
| `GET` | `/api/v1/projects/{id}/scenarios` | API | List scenarios |
| `GET` | `/api/v1/scenarios/{id}` | API | Get scenario |
| `PUT` | `/api/v1/scenarios/{id}` | API | Replace validated scenario |
| `DELETE` | `/api/v1/scenarios/{id}` | API | Delete scenario (`204`) |
| `POST` | `/api/v1/scenarios/validate` | API | Schema + runner support validation |
| `POST` | `/api/v1/projects/{id}/runs` | API | Enqueue run (`202` new, `200` idempotent replay, `409` key payload mismatch) |
| `GET` | `/api/v1/runs` | API | List runs (`project_id`, `status`, `verdict`, `limit`, `offset`) |
| `GET` | `/api/v1/runs/{id}` | API | Get run |
| `POST` | `/api/v1/runs/{id}/cancel` | API | Immediate cancel if queued; sets `cancel_requested` for active jobs |
| `POST` | `/api/v1/runs/{id}/replay` | API | Enqueue fresh run with frozen config + seed |
| `GET` | `/api/v1/runs/{id}/events` | API | Paginated timeline (`after_seq`, `component`, `correlation_id`, `limit`) |
| `GET` | `/api/v1/runs/{id}/requests` | API | Sanitized request records from stored report |
| `GET` | `/api/v1/runs/{id}/invariants` | API | Stored invariant results |
| `GET` | `/api/v1/runs/{id}/artifacts` | API | Artifact metadata |
| `GET` | `/api/v1/runs/{id}/artifacts/{filename}` | API | Allowlisted download (`Content-Disposition: attachment`) |
| `GET` | `/api/v1/runs/{id}/report` | API | Stored `report.json` (`404` while pending) |
| `GET` | `/api/v1/workers` | API | List registered workers |
| `GET` | `/api/v1/workers/{id}` | API | Get worker details |
| `POST` | `/api/v1/workers/register` | Worker | Register/refresh worker |
| `POST` | `/api/v1/workers/{id}/heartbeat` | Worker | Update worker status & heartbeat |
| `POST` | `/webhooks/github` | HMAC-SHA256 | Fail-closed (`503` if `GITHUB_WEBHOOK_SECRET` unset, `401` on invalid signature); dedupes `X-GitHub-Delivery`, ignores forks by default, cancels obsolete PR runs |
| `POST` | `/api/v1/github/installations` | API | Create/update repository -> project + optional default scenario mapping |
| `GET` | `/api/v1/github/installations` | API | List GitHub installation mappings |
| `POST` | `/api/v1/github/installations/{id}/sync` | API | Refresh installation status timestamp |
| `GET` | `/api/v1/auth/me` | Viewer+ | Return authenticated `subject`, `email`, `role`, and `auth_method` |
| `POST` | `/api/v1/projects/{id}/invariants/suggest` | Operator+ | Propose read-only SQL invariants from schema JSON (or live DSN when `FAULTLINE_ALLOW_CUSTOM_SQL_DSN=true`); always saved as `pending_review` |
| `GET` | `/api/v1/projects/{id}/invariants` | Viewer+ | List schema-derived/custom invariants (optional `?status=`) |
| `POST` | `/api/v1/invariants` | Operator+ | Create manual read-only SQL invariant (`pending_review`) |
| `POST` | `/api/v1/invariants/{id}/approve` | Operator+ | Record explicit human approval (`reviewed_by`, `approved_at`) after re-validating read-only SQL |
| `POST` | `/api/v1/invariants/{id}/reject` | Operator+ | Reject candidate invariant |
| `POST` | `/api/v1/invariants/{id}/execute` | Operator+ | Run an **approved** read-only invariant against an allowed DSN (`FAULTLINE_ALLOW_CUSTOM_SQL_DSN=true`, `REPEATABLE READ READ ONLY`, `5s` timeout) |
| `GET` | `/api/v1/audit-logs` | Admin | Recent immutable audit trail (`limit`, `offset`) |

Rate limiting: `cmd/api` enables a bounded-memory per-IP token bucket (`-rate-limit-rps`, default `20`, burst `40`, `0` disables). `/health/live` and `/health/ready` remain exempt; throttled callers receive `429 Too Many Requests` with `Retry-After` (`max(1, ceil(1/rps))` seconds). Security headers `X-Request-Id`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, and `Cache-Control: no-store` are set on all responses.
