# Phase 10 — Dashboard (`live` API + `static-demo` GitHub Pages Mode)

## Scope

Build Faultline's React + TypeScript + Tailwind v4 investigation dashboard in `web/`, supporting two honest data modes with zero fabricated metrics:

1. **Static CI Snapshot mode (`snapshot`, default):** Loads `web/public/demo-snapshot.json`, generated via `faultline snapshot` from **20 real GitHub Actions E2E `report.json` artifacts** across Phases 2–8 (11 `PASS`, 9 `FAIL`: `smoke: 3`, `crash: 10`, `duplicate: 4`, `deploy: 3`). Designed for zero-cost (`$0`) hosting on GitHub Pages via `actions/deploy-pages`.
2. **Live Control-Plane API mode (`live`):** Connects to `cmd/api` using the Phase 9 REST contract documented in `docs/api.md` (`/health/ready`, `/api/v1/projects`, `/api/v1/runs`, `/api/v1/runs/{id}/cancel`, `/api/v1/runs/{id}/replay`, `/api/v1/workers`), keeping the Bearer token strictly in browser `sessionStorage`.

## Architecture & Key Decisions

- **Relative base (`base: './'`):** `vite.config.ts` emits relative asset paths and `fetchSnapshot()` fetches `./demo-snapshot.json`, so the same build works identically at `/` (`vite preview`) and `/faultline-backend-reliability/` (GitHub Pages).
- **Custom interactive SVG swimlane timeline (`src/components/TimelineSwimlane.tsx`):** Renders monotonic `offset_ns` event lanes (`driver`, `payment_proxy`, `postgres_proxy`, `fault-engine`, `deploy`, `checker`, `runner`) with red diamond fault/shutdown markers, `1x`–`8x` zoom, component/correlation/event-type/`Faults only` filters, and keyboard-accessible (`tabIndex={0}`, `Enter`/`Space`) click-to-inspect redacted event payloads.
- **No `dangerouslySetInnerHTML` or external CDN fonts:** All values render through React text nodes; `sanitizeBaseUrl` restricts Live API URLs strictly to `http://` or `https://`; download filenames are sanitized.
- **Honest empty/snapshot states:** `WorkersPage` explicitly reports that live worker telemetry is unavailable in Static CI Snapshot mode rather than inventing worker rows. `ProjectsPage` shows per-project run counts in `snapshot` mode only (matching the Phase 9 API response without fabricating counts in `live` mode).
- **GitHub Pages deployment:** `.github/workflows/pages.yml` uses SHA-pinned `actions/configure-pages`, `actions/upload-pages-artifact`, and `actions/deploy-pages` (artifact deployment — never bot-committed `gh-pages` branch pushes).
- **CI Playwright verification:** `.github/workflows/phase10-web.yml` runs `npm ci`, `typecheck`, `vitest`, `vite build`, snapshot integrity & XSS/secret checks, and Chromium Playwright E2E tests (`web/tests/dashboard.spec.ts`) on `ubuntu-latest` to preserve local `D:` disk space, uploading screenshots and reports as artifacts.

## Verification

- Local: `npm.cmd run typecheck` (`tsc --noEmit`), `npm.cmd test` (`vitest run`: 5/5 passed), `npm.cmd run build` (`vite build`), `npx.cmd playwright test --list` (2 tests), XSS/secret/AI-attribution scan clean.
- Independent read-only review: 0 Critical, 6 Important (all fixed before/in `64c7a5d` and `fd53b10`), key Minor polish items addressed (concurrent swimlane marker vertical fanning, instant Recharts bars, sticky desktop sidebar, single-line deploy latency metric).
- Verified CI & Pages on `fd53b10`:
  - `CI` (`52078914822`): `success` (38s wall / 31s job)
  - `Deploy GitHub Pages` (`52078914813`): `success` (38s)
  - `Phase 10 Web Dashboard` (`52078914776`): `success` (42s — Chromium Playwright desktop + mobile E2E + security/snapshot checks)
- Live GitHub Pages verified HTTP `200`:
  - Dashboard: `https://pratyush122.github.io/faultline-backend-reliability/` (`536` bytes, assets `index-h8QXLs4s.js` / `index-BvMqaf9-.css`)
  - Snapshot: `https://pratyush122.github.io/faultline-backend-reliability/demo-snapshot.json` (`311,984` bytes, `schema_version: "1"`, `20` runs: `11 PASS`, `9 FAIL`)

## Known Limitations

- Live API mode currently fetches up to 100 runs/projects per request without pagination UI controls or automatic polling timer (manual Refresh button provided).
- Live API replay/cancel/project-create actions rely on the operator configuring valid CORS (`FAULTLINE_CORS_ORIGINS` / `-cors-origins`) on `cmd/api` when serving the dashboard from a different origin.
- Browser-side `clipboard.writeText` falls back to displaying a manual copy message when clipboard permissions are unavailable.
- `demo-snapshot.json` is a static point-in-time capture of verified Phase 2–8 CI artifacts; refreshing it is an explicit step using `faultline snapshot`.
- GitHub Pages `live` mode is intended for local/private `cmd/api` connections (or temporary `cloudflared` quick tunnels using polling, not SSE).
