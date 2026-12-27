export function formatDurationMS(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return '0 ms';
  if (ms < 1000) return `${Math.round(ms)} ms`;
  const s = ms / 1000;
  if (s < 60) return `${s.toFixed(s < 10 ? 2 : 1)} s`;
  const m = Math.floor(s / 60);
  const rem = Math.round(s % 60);
  return `${m}m ${rem}s`;
}

export function formatOffsetMS(ns: number): string {
  if (!Number.isFinite(ns) || ns < 0) return '0.0';
  return (ns / 1e6).toFixed(ns < 1e8 ? 1 : 0);
}

export function formatTimestamp(iso?: string | null): string {
  if (!iso) return '—';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toISOString().replace('T', ' ').slice(0, 19) + ' UTC';
}

export function buildReplayCommand(runId: string): string {
  const safeId = /^[A-Za-z0-9._-]+$/.test(runId) ? runId : 'run-id';
  return `faultline replay artifacts/${safeId}/replay.yaml`;
}

export function isFaultEvent(evType: string, component?: string): boolean {
  const t = evType.toLowerCase();
  if (
    t.includes('fault_triggered') ||
    t.includes('crash_action') ||
    t.includes('shutdown_started') ||
    t.includes('oom_killed') ||
    t.includes('drain_timeout') ||
    t.includes('readiness_lost') ||
    t.includes('app_exited')
  ) {
    return true;
  }
  return component === 'fault-engine' && !t.includes('recovered') && !t.includes('restarted');
}

export function sanitizeBaseUrl(raw: string): string {
  const trimmed = raw.trim().replace(/\/+$/, '');
  if (!trimmed) return '';
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
      return '';
    }
    return parsed.origin + parsed.pathname.replace(/\/+$/, '');
  } catch {
    return '';
  }
}

export function downloadJSON(filename: string, data: unknown): void {
  const safeName =
    filename.replace(/[^A-Za-z0-9._-]/g, '_').replace(/^[.-]+/, '') || 'faultline-report.json';
  const blob = new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = safeName;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 5000);
}
