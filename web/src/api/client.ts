import type {
  ApiQueueStats,
  AuthPrincipal,
  DataMode,
  DemoSnapshot,
  InvariantDefinition,
  LiveConnectionConfig,
  LiveTestRun,
  ProjectSummary,
  RunReport,
  WorkerRecord,
} from '../types';
import { sanitizeBaseUrl } from '../lib/format';

const SESSION_KEY = 'faultline_dashboard_connection_v1';

let inMemoryToken = '';

export function loadConnectionConfig(): LiveConnectionConfig {
  try {
    const raw = sessionStorage.getItem(SESSION_KEY);
    if (!raw) {
      return {
        mode: 'snapshot',
        apiBaseUrl: 'http://127.0.0.1:8080',
        apiToken: '',
        persistToken: false,
      };
    }
    const parsed = JSON.parse(raw) as Partial<LiveConnectionConfig>;
    const mode: DataMode = parsed.mode === 'live' ? 'live' : 'snapshot';
    const persistToken = mode === 'live' && parsed.persistToken === true;
    const apiToken =
      mode === 'live'
        ? persistToken && typeof parsed.apiToken === 'string'
          ? parsed.apiToken
          : inMemoryToken
        : '';
    return {
      mode,
      apiBaseUrl: typeof parsed.apiBaseUrl === 'string' ? parsed.apiBaseUrl : 'http://127.0.0.1:8080',
      apiToken,
      persistToken,
    };
  } catch {
    return {
      mode: 'snapshot',
      apiBaseUrl: 'http://127.0.0.1:8080',
      apiToken: '',
      persistToken: false,
    };
  }
}

export function saveConnectionConfig(cfg: LiveConnectionConfig): void {
  const persistToken = cfg.mode === 'live' && cfg.persistToken === true;
  inMemoryToken = cfg.mode === 'live' ? cfg.apiToken : '';
  try {
    const toStore: LiveConnectionConfig =
      cfg.mode === 'snapshot'
        ? { mode: 'snapshot', apiBaseUrl: cfg.apiBaseUrl, apiToken: '', persistToken: false }
        : {
            mode: 'live',
            apiBaseUrl: cfg.apiBaseUrl,
            apiToken: persistToken ? cfg.apiToken : '',
            persistToken,
          };
    sessionStorage.setItem(SESSION_KEY, JSON.stringify(toStore));
  } catch {
    // Ignore storage errors in restricted browser contexts.
  }
}

export class ApiError extends Error {
  status: number;
  code: string;

  constructor(status: number, code: string, message: string) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

async function fetchLiveJSON<T>(
  cfg: LiveConnectionConfig,
  path: string,
  init?: RequestInit,
  auth = true,
): Promise<T> {
  const base = sanitizeBaseUrl(cfg.apiBaseUrl);
  if (!base) {
    throw new ApiError(0, 'invalid_url', 'API base URL must be a valid http:// or https:// URL.');
  }
  const headers = new Headers(init?.headers);
  if (auth && cfg.apiToken.trim()) {
    headers.set('Authorization', `Bearer ${cfg.apiToken.trim()}`);
  }
  if (init?.body && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }
  const resp = await fetch(`${base}${path}`, { ...init, headers });
  if (!resp.ok) {
    let code = 'http_error';
    let msg = `API returned HTTP ${resp.status}`;
    try {
      const errBody = (await resp.json()) as { error?: { code?: string; message?: string } };
      if (errBody?.error?.code) code = errBody.error.code;
      if (errBody?.error?.message) msg = errBody.error.message;
    } catch {
      // Keep generic HTTP error message.
    }
    throw new ApiError(resp.status, code, msg);
  }
  if (resp.status === 204) {
    return undefined as T;
  }
  return (await resp.json()) as T;
}

export async function fetchSnapshot(signal?: AbortSignal): Promise<DemoSnapshot> {
  const resp = await fetch('./demo-snapshot.json', { cache: 'no-cache', signal });
  if (!resp.ok) {
    throw new Error(`Failed to load demo-snapshot.json (HTTP ${resp.status})`);
  }
  const data = (await resp.json()) as DemoSnapshot;
  if (!data || data.schema_version !== '1' || !Array.isArray(data.runs)) {
    throw new Error('Snapshot JSON has unexpected schema_version or shape.');
  }
  return data;
}

export async function testLiveConnection(
  cfg: LiveConnectionConfig,
): Promise<{ status: string; queue: ApiQueueStats }> {
  // /health/ready is public; never send the Bearer token to an unverified probe URL.
  const res = await fetchLiveJSON<{ status: string; queue: ApiQueueStats }>(
    cfg,
    '/health/ready',
    undefined,
    false,
  );
  if (
    !res ||
    typeof res !== 'object' ||
    res.status !== 'ready' ||
    !res.queue ||
    typeof res.queue !== 'object' ||
    typeof res.queue.queued !== 'number'
  ) {
    throw new ApiError(
      0,
      'invalid_health_response',
      'Endpoint did not return a valid Faultline /health/ready response (expected status "ready" and numeric queue stats).',
    );
  }
  return res;
}

function mapLiveRun(r: LiveTestRun): RunReport {
  if (r.result) {
    return {
      ...r.result,
      run_id: r.id,
      requests: r.result.requests ?? [],
      invariants: r.result.invariants ?? [],
      events: r.result.events ?? [],
      containers: r.result.containers ?? [],
      live_status: r.status,
      live_cancel_requested: r.cancel_requested,
      commit_sha: r.commit_sha || undefined,
    };
  }
  const fallbackVerdict =
    r.verdict ?? (r.status === 'failed' ? 'ERROR' : r.status === 'cancelled' ? 'SKIPPED' : 'INCONCLUSIVE');
  return {
    schema_version: '1',
    faultline_version: 'live',
    run_id: r.id,
    project: r.project_id,
    scenario: r.scenario_name,
    scenario_type: r.scenario_type,
    app_image: 'pending',
    seed: r.seed,
    started_at: r.started_at || r.created_at,
    finished_at: r.finished_at || r.created_at,
    duration_ms:
      r.started_at && r.finished_at
        ? Math.max(0, new Date(r.finished_at).getTime() - new Date(r.started_at).getTime())
        : 0,
    verdict: fallbackVerdict,
    exit_code: r.exit_code ?? 0,
    infra_error: r.infra_error || undefined,
    requests: [],
    invariants: [],
    events: [],
    containers: [],
    live_status: r.status,
    live_cancel_requested: r.cancel_requested,
    commit_sha: r.commit_sha || undefined,
  };
}

export async function loadLiveRuns(
  cfg: LiveConnectionConfig,
  projectNames?: Map<string, string>,
  signal?: AbortSignal,
): Promise<RunReport[]> {
  const data = await fetchLiveJSON<{ runs: LiveTestRun[] }>(
    cfg,
    '/api/v1/runs?limit=100',
    { signal },
  );
  return (data.runs ?? []).map((r) => {
    const mapped = mapLiveRun(r);
    mapped.project = projectNames?.get(r.project_id) ?? mapped.project;
    return mapped;
  });
}

export async function loadLiveRun(
  cfg: LiveConnectionConfig,
  runId: string,
  projectNames?: Map<string, string>,
  signal?: AbortSignal,
): Promise<RunReport> {
  const r = await fetchLiveJSON<LiveTestRun>(
    cfg,
    `/api/v1/runs/${encodeURIComponent(runId)}`,
    { signal },
  );
  const mapped = mapLiveRun(r);
  mapped.project = projectNames?.get(r.project_id) ?? mapped.project;
  return mapped;
}

export async function loadLiveProjects(
  cfg: LiveConnectionConfig,
  signal?: AbortSignal,
): Promise<ProjectSummary[]> {
  const data = await fetchLiveJSON<{
    projects: Array<{
      id: string;
      name: string;
      repository_url: string;
      default_branch: string;
      created_at: string;
    }>;
  }>(cfg, '/api/v1/projects?limit=100', { signal });
  return (data.projects ?? []).map((p) => ({
    ...p,
    run_count: 0,
    pass_count: 0,
    fail_count: 0,
  }));
}

export async function createLiveProject(
  cfg: LiveConnectionConfig,
  payload: { name: string; repository_url: string; default_branch: string },
): Promise<void> {
  await fetchLiveJSON(cfg, '/api/v1/projects', {
    method: 'POST',
    body: JSON.stringify({ ...payload, config: {} }),
  });
}

export async function loadLiveWorkers(
  cfg: LiveConnectionConfig,
  signal?: AbortSignal,
): Promise<WorkerRecord[]> {
  const data = await fetchLiveJSON<{ workers: WorkerRecord[] }>(
    cfg,
    '/api/v1/workers',
    { signal },
  );
  return data.workers ?? [];
}

export async function cancelLiveRun(cfg: LiveConnectionConfig, runId: string): Promise<void> {
  await fetchLiveJSON(cfg, `/api/v1/runs/${encodeURIComponent(runId)}/cancel`, { method: 'POST' });
}

export async function replayLiveRun(cfg: LiveConnectionConfig, runId: string): Promise<{ id: string }> {
  const res = await fetchLiveJSON<{ run: { id: string } }>(
    cfg,
    `/api/v1/runs/${encodeURIComponent(runId)}/replay`,
    { method: 'POST' },
  );
  return { id: res.run.id };
}

export async function fetchAuthMe(cfg: LiveConnectionConfig): Promise<AuthPrincipal> {
  return fetchLiveJSON<AuthPrincipal>(cfg, '/api/v1/auth/me');
}

export async function loadProjectInvariants(
  cfg: LiveConnectionConfig,
  projectId: string,
  signal?: AbortSignal,
): Promise<InvariantDefinition[]> {
  const data = await fetchLiveJSON<{ invariants: InvariantDefinition[] }>(
    cfg,
    `/api/v1/projects/${encodeURIComponent(projectId)}/invariants`,
    { signal },
  );
  return data.invariants ?? [];
}

export async function suggestDemoSchemaInvariants(
  cfg: LiveConnectionConfig,
  projectId: string,
  useLLM = false,
): Promise<InvariantDefinition[]> {
  const data = await fetchLiveJSON<{ invariants: InvariantDefinition[] }>(
    cfg,
    `/api/v1/projects/${encodeURIComponent(projectId)}/invariants/suggest`,
    {
      method: 'POST',
      body: JSON.stringify({
        use_llm: useLLM,
        schema: {
          tables: [
            {
              schema: 'public',
              name: 'inventory',
              columns: [
                { name: 'product_id', data_type: 'text', is_primary: true },
                { name: 'stock', data_type: 'integer' },
                { name: 'unit_price_minor', data_type: 'bigint' },
              ],
            },
            {
              schema: 'public',
              name: 'checkout_requests',
              columns: [
                { name: 'idempotency_key', data_type: 'text', is_primary: true },
                { name: 'status', data_type: 'text' },
                { name: 'order_id', data_type: 'uuid', is_nullable: true },
                { name: 'charge_id', data_type: 'uuid', is_nullable: true },
                { name: 'amount_minor', data_type: 'bigint' },
              ],
            },
            {
              schema: 'public',
              name: 'orders',
              columns: [
                { name: 'id', data_type: 'uuid', is_primary: true },
                { name: 'idempotency_key', data_type: 'text', is_nullable: true },
                { name: 'amount_minor', data_type: 'bigint' },
                { name: 'quantity', data_type: 'integer' },
              ],
            },
          ],
        },
      }),
    },
  );
  return data.invariants ?? [];
}

export async function reviewLiveInvariant(
  cfg: LiveConnectionConfig,
  invariantId: string,
  approve: boolean,
  note: string,
): Promise<InvariantDefinition> {
  const action = approve ? 'approve' : 'reject';
  return fetchLiveJSON<InvariantDefinition>(
    cfg,
    `/api/v1/invariants/${encodeURIComponent(invariantId)}/${action}`,
    {
      method: 'POST',
      body: JSON.stringify({ note }),
    },
  );
}

export function modeLabel(mode: DataMode): string {
  return mode === 'live' ? 'Live API' : 'Static CI Snapshot';
}
