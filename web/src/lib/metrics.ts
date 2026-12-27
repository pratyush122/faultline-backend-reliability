import type { ProjectSummary, RunReport } from '../types';

export interface OverviewMetrics {
  totalRuns: number;
  passCount: number;
  failCount: number;
  inconclusiveCount: number;
  errorCount: number;
  skippedCount: number;
  passRatePct: number;
  dataViolations: number;
  uniqueScenarios: number;
  avgDurationMS: number;
  verdictBreakdown: Array<{ name: string; count: number; color: string }>;
  typeBreakdown: Array<{ type: string; pass: number; fail: number; other: number }>;
  violatedInvariants: Array<{ name: string; count: number }>;
}

const VERDICT_COLORS: Record<string, string> = {
  PASS: '#22C55E',
  FAIL: '#EF4444',
  INCONCLUSIVE: '#94A3B8',
  ERROR: '#F59E0B',
  SKIPPED: '#64748B',
};

export function computeOverviewMetrics(runs: RunReport[]): OverviewMetrics {
  let passCount = 0;
  let failCount = 0;
  let inconclusiveCount = 0;
  let errorCount = 0;
  let skippedCount = 0;
  let dataViolations = 0;
  let totalDur = 0;

  const scenarios = new Set<string>();
  const byType = new Map<string, { type: string; pass: number; fail: number; other: number }>();
  const violated = new Map<string, number>();

  for (const r of runs) {
    scenarios.add(r.scenario);
    totalDur += Math.max(0, r.duration_ms || 0);

    if (r.verdict === 'PASS') passCount++;
    else if (r.verdict === 'FAIL') failCount++;
    else if (r.verdict === 'INCONCLUSIVE') inconclusiveCount++;
    else if (r.verdict === 'ERROR') errorCount++;
    else if (r.verdict === 'SKIPPED') skippedCount++;

    const tb = byType.get(r.scenario_type) ?? { type: r.scenario_type, pass: 0, fail: 0, other: 0 };
    if (r.verdict === 'PASS') tb.pass++;
    else if (r.verdict === 'FAIL') tb.fail++;
    else tb.other++;
    byType.set(r.scenario_type, tb);

    for (const inv of r.invariants ?? []) {
      if (inv.verdict === 'FAIL') {
        dataViolations++;
        violated.set(inv.name, (violated.get(inv.name) ?? 0) + 1);
      }
    }
  }

  const totalRuns = runs.length;
  const passRatePct = totalRuns > 0 ? Math.round((passCount / totalRuns) * 1000) / 10 : 0;
  const avgDurationMS = totalRuns > 0 ? Math.round(totalDur / totalRuns) : 0;

  const verdictCounts: Record<string, number> = {
    PASS: passCount,
    FAIL: failCount,
    INCONCLUSIVE: inconclusiveCount,
    ERROR: errorCount,
    SKIPPED: skippedCount,
  };
  const verdictBreakdown = (['PASS', 'FAIL', 'INCONCLUSIVE', 'ERROR', 'SKIPPED'] as const)
    .map((k) => ({ name: k, count: verdictCounts[k], color: VERDICT_COLORS[k] }))
    .filter((item) => item.count > 0 || item.name === 'PASS' || item.name === 'FAIL');

  const typeOrder = ['smoke', 'crash', 'duplicate', 'deploy'];
  const typeBreakdown = Array.from(byType.values()).sort((a, b) => {
    const ia = typeOrder.indexOf(a.type);
    const ib = typeOrder.indexOf(b.type);
    return (ia === -1 ? 99 : ia) - (ib === -1 ? 99 : ib);
  });

  const violatedInvariants = Array.from(violated.entries())
    .map(([name, count]) => ({ name, count }))
    .sort((a, b) => b.count - a.count || a.name.localeCompare(b.name));

  return {
    totalRuns,
    passCount,
    failCount,
    inconclusiveCount,
    errorCount,
    skippedCount,
    passRatePct,
    dataViolations,
    uniqueScenarios: scenarios.size,
    avgDurationMS,
    verdictBreakdown,
    typeBreakdown,
    violatedInvariants,
  };
}

export function deriveProjectsFromRuns(runs: RunReport[]): ProjectSummary[] {
  const map = new Map<string, ProjectSummary>();
  for (const r of runs) {
    const existing = map.get(r.project) ?? {
      id: r.project,
      name: r.project,
      repository_url: 'https://github.com/pratyush122/faultline-backend-reliability',
      default_branch: 'main',
      run_count: 0,
      pass_count: 0,
      fail_count: 0,
    };
    existing.run_count++;
    if (r.verdict === 'PASS') existing.pass_count++;
    else if (r.verdict === 'FAIL') existing.fail_count++;
    map.set(r.project, existing);
  }
  return Array.from(map.values()).sort((a, b) => a.name.localeCompare(b.name));
}

export function filterRuns(
  runs: RunReport[],
  query: string,
  verdict: string,
  scenarioType: string,
): RunReport[] {
  const q = query.trim().toLowerCase();
  return runs.filter((r) => {
    if (verdict !== 'ALL' && r.verdict !== verdict) return false;
    if (scenarioType !== 'ALL' && r.scenario_type !== scenarioType) return false;
    if (!q) return true;
    return (
      r.scenario.toLowerCase().includes(q) ||
      r.run_id.toLowerCase().includes(q) ||
      r.app_image.toLowerCase().includes(q) ||
      r.project.toLowerCase().includes(q)
    );
  });
}
