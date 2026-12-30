import type { InvariantResult, RunReport, Verdict } from '../types';
import { isFaultEvent } from './format';

export type InvariantDiffStatus =
  | 'MATCH'
  | 'FIXED'
  | 'REGRESSED'
  | 'CHANGED'
  | 'ADDED'
  | 'REMOVED';

export interface InvariantDiff {
  name: string;
  status: InvariantDiffStatus;
  baselineVerdict?: Verdict;
  targetVerdict?: Verdict;
  baselineActual?: string;
  targetActual?: string;
  baselineExpected?: string;
  targetExpected?: string;
}

export interface RunDiff {
  baseline: RunReport;
  target: RunReport;
  verdictChanged: boolean;
  durationDeltaMS: number;
  durationDeltaPct: number | null;
  violationDelta: number;
  requestCountDelta: number;
  eventCountDelta: number;
  faultEventDelta: number;
  invariantDiffs: InvariantDiff[];
}

export interface DiffPreset {
  label: string;
  baselineId: string;
  targetId: string;
}

const SAFE_ID_RE = /^[A-Za-z0-9._-]+$/;

const STATUS_SORT_ORDER: Record<InvariantDiffStatus, number> = {
  REGRESSED: 0,
  FIXED: 1,
  CHANGED: 2,
  ADDED: 3,
  REMOVED: 4,
  MATCH: 5,
};

const SHOWCASE_PRIORITY = [
  'crash-after-payment',
  'duplicate-checkout',
  'commit-ack-dropped',
  'payment-response-dropped',
  'concurrent-last-item',
];

export function isValidRunId(id: string): boolean {
  return id.length > 0 && id.length <= 128 && SAFE_ID_RE.test(id);
}

export function countViolations(run: RunReport): number {
  return (run.invariants ?? []).reduce((sum, inv) => sum + (inv.verdict === 'FAIL' ? 1 : 0), 0);
}

export function countFaultEvents(run: RunReport): number {
  return (run.events ?? []).reduce(
    (sum, ev) => sum + (isFaultEvent(ev.type, ev.component) ? 1 : 0),
    0,
  );
}

function normText(v?: string): string {
  return (v ?? '').trim();
}

function actualText(inv?: InvariantResult): string | undefined {
  if (!inv) return undefined;
  const primary = normText(inv.actual);
  if (primary) return primary;
  const fallback = normText(inv.message);
  return fallback || undefined;
}

function expectedText(inv?: InvariantResult): string | undefined {
  if (!inv) return undefined;
  const value = normText(inv.expected);
  return value || undefined;
}

function classifyInvariant(
  baseline?: InvariantResult,
  target?: InvariantResult,
): InvariantDiffStatus {
  if (!baseline && target) return 'ADDED';
  if (baseline && !target) return 'REMOVED';
  if (!baseline || !target) return 'MATCH';

  if (baseline.verdict === 'FAIL' && target.verdict === 'PASS') return 'FIXED';
  if (baseline.verdict === 'PASS' && target.verdict === 'FAIL') return 'REGRESSED';
  if (baseline.verdict !== target.verdict) return 'CHANGED';

  if (
    normText(actualText(baseline)) !== normText(actualText(target)) ||
    normText(expectedText(baseline)) !== normText(expectedText(target))
  ) {
    return 'CHANGED';
  }
  return 'MATCH';
}

export function computeRunDiff(baseline: RunReport, target: RunReport): RunDiff {
  const baseMap = new Map<string, InvariantResult>();
  for (const inv of baseline.invariants ?? []) {
    baseMap.set(inv.name, inv);
  }
  const targetMap = new Map<string, InvariantResult>();
  for (const inv of target.invariants ?? []) {
    targetMap.set(inv.name, inv);
  }

  const allNames = new Set<string>([...baseMap.keys(), ...targetMap.keys()]);
  const invariantDiffs: InvariantDiff[] = [];

  for (const name of allNames) {
    const b = baseMap.get(name);
    const t = targetMap.get(name);
    invariantDiffs.push({
      name,
      status: classifyInvariant(b, t),
      baselineVerdict: b?.verdict,
      targetVerdict: t?.verdict,
      baselineActual: actualText(b),
      targetActual: actualText(t),
      baselineExpected: expectedText(b),
      targetExpected: expectedText(t),
    });
  }

  invariantDiffs.sort(
    (a, b) => STATUS_SORT_ORDER[a.status] - STATUS_SORT_ORDER[b.status] || a.name.localeCompare(b.name),
  );

  const baseDuration = Number.isFinite(baseline.duration_ms) ? baseline.duration_ms : 0;
  const targetDuration = Number.isFinite(target.duration_ms) ? target.duration_ms : 0;
  const durationDeltaMS = targetDuration - baseDuration;
  const durationDeltaPct =
    baseDuration > 0 ? Math.round((durationDeltaMS / baseDuration) * 1000) / 10 : null;

  return {
    baseline,
    target,
    verdictChanged: baseline.verdict !== target.verdict,
    durationDeltaMS,
    durationDeltaPct,
    violationDelta: countViolations(target) - countViolations(baseline),
    requestCountDelta: (target.requests?.length ?? 0) - (baseline.requests?.length ?? 0),
    eventCountDelta: (target.events?.length ?? 0) - (baseline.events?.length ?? 0),
    faultEventDelta: countFaultEvents(target) - countFaultEvents(baseline),
    invariantDiffs,
  };
}

function preferCorrectRun(candidates: RunReport[]): RunReport | undefined {
  return candidates.find((r) => r.app_image.includes(':correct')) ?? candidates[0];
}

function findSameScenarioPair(runs: RunReport[], scenario: string): [RunReport, RunReport] | null {
  const passing = runs.filter((r) => r.scenario === scenario && r.verdict === 'PASS');
  const failing = runs.filter((r) => r.scenario === scenario && r.verdict === 'FAIL');
  const baseline = preferCorrectRun(passing);
  const target = failing[0];
  if (!baseline || !target) return null;
  return [baseline, target];
}

function findDeploySigtermPair(runs: RunReport[]): [RunReport, RunReport] | null {
  const graceful = preferCorrectRun(
    runs.filter((r) => r.scenario === 'deploy-sigterm-graceful' && r.verdict === 'PASS'),
  );
  const buggy = runs.find((r) => r.scenario === 'deploy-sigterm-buggy' && r.verdict === 'FAIL');
  if (graceful && buggy) return [graceful, buggy];

  const passing = runs.filter(
    (r) => r.scenario.includes('deploy-sigterm') && r.verdict === 'PASS',
  );
  const failing = runs.filter(
    (r) => r.scenario.includes('deploy-sigterm') && r.verdict === 'FAIL',
  );
  const base = preferCorrectRun(passing);
  const tgt = failing[0];
  if (!base || !tgt) return null;
  return [base, tgt];
}

export function pickShowcaseDiffPair(runs: RunReport[]): [RunReport, RunReport] | null {
  if (runs.length < 2) return null;

  for (const name of SHOWCASE_PRIORITY) {
    const pair = findSameScenarioPair(runs, name);
    if (pair) return pair;
  }

  const seen = new Set<string>();
  for (const r of runs) {
    if (seen.has(r.scenario)) continue;
    seen.add(r.scenario);
    const pair = findSameScenarioPair(runs, r.scenario);
    if (pair) return pair;
  }

  const deployPair = findDeploySigtermPair(runs);
  if (deployPair) return deployPair;

  const firstPass = preferCorrectRun(runs.filter((r) => r.verdict === 'PASS'));
  const firstFail = runs.find((r) => r.verdict === 'FAIL');
  if (firstPass && firstFail) return [firstPass, firstFail];
  return null;
}

export function buildDiffPresets(runs: RunReport[]): DiffPreset[] {
  const presets: DiffPreset[] = [];

  const crashPair = findSameScenarioPair(runs, 'crash-after-payment');
  if (crashPair) {
    presets.push({
      label: 'crash-after-payment: PASS vs FAIL',
      baselineId: crashPair[0].run_id,
      targetId: crashPair[1].run_id,
    });
  }

  const dupPair = findSameScenarioPair(runs, 'duplicate-checkout');
  if (dupPair) {
    presets.push({
      label: 'duplicate-checkout: PASS vs FAIL',
      baselineId: dupPair[0].run_id,
      targetId: dupPair[1].run_id,
    });
  }

  const deployPair = findDeploySigtermPair(runs);
  if (deployPair) {
    presets.push({
      label: 'deploy-sigterm: PASS vs FAIL',
      baselineId: deployPair[0].run_id,
      targetId: deployPair[1].run_id,
    });
  }

  return presets;
}
