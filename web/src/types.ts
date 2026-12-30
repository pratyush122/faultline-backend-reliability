export type Verdict = 'PASS' | 'FAIL' | 'INCONCLUSIVE' | 'ERROR' | 'SKIPPED';
export type ScenarioType = 'smoke' | 'crash' | 'duplicate' | 'deploy';
export type DataMode = 'snapshot' | 'live';
export type WorkerStatus = 'ONLINE' | 'BUSY' | 'DRAINING' | 'OFFLINE' | 'UNHEALTHY';

export interface InvariantResult {
  name: string;
  verdict: Verdict;
  expected?: string;
  actual?: string;
  message?: string;
  evidence?: Record<string, unknown>;
  duration_ms: number;
}

export interface RunEvent {
  run_id: string;
  sequence: number;
  component: string;
  type: string;
  correlation_id?: string;
  offset_ns: number;
  occurred_at: string;
  parent_event_id?: number;
  payload?: Record<string, unknown>;
}

export interface RequestRecord {
  index: number;
  correlation_id: string;
  method: string;
  path: string;
  idempotency_key?: string;
  headers?: Record<string, string>;
  status_code?: number;
  duration_ms: number;
  error?: string;
  outcome?: string;
  in_flight_at_shutdown?: boolean;
}

export interface ContainerState {
  name: string;
  role: string;
  status: string;
  exit_code: number;
  oom_killed: boolean;
}

export interface DeploySummary {
  signal: string;
  app_state_observed: boolean;
  app_exit_code: number;
  app_oom_killed: boolean;
  drain_duration_ms: number;
  drain_timeout_exceeded: boolean;
  readiness_gap_ms: number;
  readiness_unrestored?: boolean;
  recovery_time_ms: number;
  requests_attempted: number;
  requests_completed: number;
  requests_failed: number;
  requests_timed_out: number;
  requests_retried: number;
  requests_recovered: number;
  in_flight_at_shutdown: number;
  in_flight_interrupted: number;
  in_flight_completed: number;
  data_violations: number;
  availability_pct: number;
  latency_p50_ms: number;
  latency_p95_ms: number;
  latency_p99_ms: number;
  outcome_counts: Record<string, number>;
}

export interface RunReport {
  schema_version: string;
  faultline_version: string;
  run_id: string;
  project: string;
  scenario: string;
  scenario_type: ScenarioType | string;
  app_image: string;
  seed: number;
  started_at: string;
  finished_at: string;
  duration_ms: number;
  verdict: Verdict;
  exit_code: number;
  infra_error?: string;
  requests: RequestRecord[];
  invariants: InvariantResult[];
  containers?: ContainerState[];
  deploy?: DeploySummary;
  events: RunEvent[];
  artifacts?: string[];
  /** Live API execution lifecycle status (absent in static snapshot mode). */
  live_status?: 'queued' | 'running' | 'completed' | 'failed' | 'cancelled';
  live_cancel_requested?: boolean;
  commit_sha?: string;
}

export interface DemoSnapshot {
  schema_version: string;
  faultline_version: string;
  generated_at: string;
  runs: RunReport[];
}

export interface ProjectSummary {
  id: string;
  name: string;
  repository_url: string;
  default_branch: string;
  run_count: number;
  pass_count: number;
  fail_count: number;
  created_at?: string;
}

export interface WorkerRecord {
  id: string;
  status: WorkerStatus;
  last_heartbeat: string;
  current_job_id?: string | null;
  completed_jobs: number;
  failed_jobs: number;
  version: string;
  capabilities: Record<string, unknown>;
  created_at: string;
}

export interface LiveConnectionConfig {
  mode: DataMode;
  apiBaseUrl: string;
  apiToken: string;
  /** Opt-in: persist apiToken in origin-scoped sessionStorage for the current tab (defaults to false / memory only). */
  persistToken?: boolean;
}

export interface ApiQueueStats {
  queued: number;
  retry_wait: number;
  leased: number;
  running: number;
  succeeded: number;
  failed: number;
  cancelled: number;
}

export interface LiveTestRun {
  id: string;
  project_id: string;
  scenario_id?: string | null;
  commit_sha?: string;
  scenario_name: string;
  scenario_type: string;
  idempotency_key?: string | null;
  status: 'queued' | 'running' | 'completed' | 'failed' | 'cancelled';
  verdict?: Verdict | null;
  exit_code?: number | null;
  seed: number;
  infra_error?: string;
  cancel_requested: boolean;
  result?: RunReport | null;
  started_at?: string | null;
  finished_at?: string | null;
  created_at: string;
}

export type InvariantStatus = 'pending_review' | 'approved' | 'rejected';

export interface InvariantDefinition {
  id: string;
  project_id: string;
  name: string;
  description: string;
  category: string;
  query_sql: string;
  expected_operator: 'eq_zero' | 'gt_zero';
  source: 'schema_heuristic' | 'llm_suggested' | 'manual';
  status: InvariantStatus;
  rationale: string;
  schema_fingerprint: string;
  created_by: string;
  reviewed_by?: string | null;
  review_note?: string;
  reviewed_at?: string | null;
  approved_at?: string | null;
  created_at?: string;
}

export interface AuthPrincipal {
  subject: string;
  email?: string;
  role: 'viewer' | 'operator' | 'admin' | 'none';
  auth_method: string;
}
