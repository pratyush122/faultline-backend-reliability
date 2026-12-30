import { describe, expect, it } from 'vitest';
import {
  buildDiffPresets,
  computeRunDiff,
  countFaultEvents,
  countViolations,
  isValidRunId,
  pickShowcaseDiffPair,
} from './diff';
import type { RunReport } from '../types';

function makeRun(overrides: Partial<RunReport>): RunReport {
  return {
    schema_version: '1',
    faultline_version: '1.2.0',
    run_id: 'run-base',
    project: 'checkout-demo',
    scenario: 'crash-after-payment',
    scenario_type: 'crash',
    app_image: 'faultline/checkout:correct',
    seed: 42,
    started_at: '2026-12-30T10:00:00Z',
    finished_at: '2026-12-30T10:00:10Z',
    duration_ms: 10000,
    verdict: 'PASS',
    exit_code: 0,
    requests: [],
    invariants: [],
    events: [],
    ...overrides,
  };
}

describe('diff engine', () => {
  it('classifies MATCH, REGRESSED, FIXED, CHANGED, ADDED, and REMOVED invariants', () => {
    const baseline = makeRun({
      run_id: 'run-a',
      verdict: 'PASS',
      invariants: [
        {
          name: 'inv_match',
          verdict: 'PASS',
          expected: '0 duplicates',
          actual: '0 duplicates',
          duration_ms: 5,
        },
        {
          name: 'inv_regress',
          verdict: 'PASS',
          expected: '1 charge',
          actual: '1 charge',
          duration_ms: 5,
        },
        {
          name: 'inv_fix',
          verdict: 'FAIL',
          expected: 'stock >= 0',
          actual: 'stock = -1',
          duration_ms: 5,
        },
        {
          name: 'inv_changed_actual',
          verdict: 'PASS',
          expected: 'orders == charges',
          actual: '1 order(s) reconciled',
          duration_ms: 5,
        },
        {
          name: 'inv_changed_verdict',
          verdict: 'PASS',
          expected: 'ok',
          actual: 'ok',
          duration_ms: 5,
        },
        {
          name: 'inv_removed',
          verdict: 'PASS',
          expected: 'present',
          actual: 'present',
          duration_ms: 5,
        },
      ],
    });

    const target = makeRun({
      run_id: 'run-b',
      verdict: 'FAIL',
      invariants: [
        {
          name: 'inv_match',
          verdict: 'PASS',
          expected: '0 duplicates',
          actual: '0 duplicates',
          duration_ms: 5,
        },
        {
          name: 'inv_regress',
          verdict: 'FAIL',
          expected: '1 charge',
          actual: '2 charges',
          duration_ms: 5,
        },
        {
          name: 'inv_fix',
          verdict: 'PASS',
          expected: 'stock >= 0',
          actual: 'stock = 0',
          duration_ms: 5,
        },
        {
          name: 'inv_changed_actual',
          verdict: 'PASS',
          expected: 'orders == charges',
          actual: '10 order(s) reconciled',
          duration_ms: 5,
        },
        {
          name: 'inv_changed_verdict',
          verdict: 'INCONCLUSIVE',
          expected: 'ok',
          actual: 'query timeout',
          duration_ms: 5,
        },
        {
          name: 'inv_added',
          verdict: 'PASS',
          expected: 'new check',
          actual: 'ok',
          duration_ms: 5,
        },
      ],
    });

    const diff = computeRunDiff(baseline, target);
    const byName = new Map(diff.invariantDiffs.map((d) => [d.name, d]));

    expect(diff.verdictChanged).toBe(true);
    expect(byName.get('inv_match')?.status).toBe('MATCH');
    expect(byName.get('inv_regress')?.status).toBe('REGRESSED');
    expect(byName.get('inv_regress')?.baselineActual).toBe('1 charge');
    expect(byName.get('inv_regress')?.targetActual).toBe('2 charges');
    expect(byName.get('inv_fix')?.status).toBe('FIXED');
    expect(byName.get('inv_changed_actual')?.status).toBe('CHANGED');
    expect(byName.get('inv_changed_verdict')?.status).toBe('CHANGED');
    expect(byName.get('inv_added')?.status).toBe('ADDED');
    expect(byName.get('inv_added')?.baselineVerdict).toBeUndefined();
    expect(byName.get('inv_added')?.targetVerdict).toBe('PASS');
    expect(byName.get('inv_removed')?.status).toBe('REMOVED');
    expect(byName.get('inv_removed')?.baselineVerdict).toBe('PASS');
    expect(byName.get('inv_removed')?.targetVerdict).toBeUndefined();

    // Actionable diffs are sorted before MATCH.
    expect(diff.invariantDiffs[0].status).toBe('REGRESSED');
    expect(diff.invariantDiffs[diff.invariantDiffs.length - 1].status).toBe('MATCH');
  });

  it('computes duration, violation, request, event, and fault event deltas accurately', () => {
    const baseline = makeRun({
      run_id: 'run-pass',
      verdict: 'PASS',
      duration_ms: 8000,
      requests: [{ index: 0, correlation_id: 'c1', method: 'POST', path: '/checkout', duration_ms: 100 }],
      invariants: [{ name: 'one_charge', verdict: 'PASS', duration_ms: 5 }],
      events: [
        {
          run_id: 'run-pass',
          sequence: 1,
          component: 'driver',
          type: 'request_sent',
          offset_ns: 0,
          occurred_at: '2026-12-30T10:00:00Z',
        },
        {
          run_id: 'run-pass',
          sequence: 2,
          component: 'payment_proxy',
          type: 'fault_triggered',
          offset_ns: 1_000_000,
          occurred_at: '2026-12-30T10:00:00Z',
        },
      ],
    });

    const target = makeRun({
      run_id: 'run-fail',
      verdict: 'FAIL',
      duration_ms: 18000,
      requests: [
        { index: 0, correlation_id: 'c1', method: 'POST', path: '/checkout', duration_ms: 100 },
        { index: 1, correlation_id: 'c2', method: 'POST', path: '/checkout', duration_ms: 120 },
        { index: 2, correlation_id: 'c3', method: 'POST', path: '/checkout', duration_ms: 130 },
      ],
      invariants: [
        { name: 'one_charge', verdict: 'FAIL', duration_ms: 5 },
        { name: 'one_order', verdict: 'FAIL', duration_ms: 5 },
      ],
      events: [
        {
          run_id: 'run-fail',
          sequence: 1,
          component: 'driver',
          type: 'request_sent',
          offset_ns: 0,
          occurred_at: '2026-12-30T10:00:00Z',
        },
        {
          run_id: 'run-fail',
          sequence: 2,
          component: 'payment_proxy',
          type: 'fault_triggered',
          offset_ns: 1_000_000,
          occurred_at: '2026-12-30T10:00:00Z',
        },
        {
          run_id: 'run-fail',
          sequence: 3,
          component: 'fault-engine',
          type: 'crash_action',
          offset_ns: 2_000_000,
          occurred_at: '2026-12-30T10:00:00Z',
        },
        {
          run_id: 'run-fail',
          sequence: 4,
          component: 'deploy',
          type: 'shutdown_started',
          offset_ns: 3_000_000,
          occurred_at: '2026-12-30T10:00:00Z',
        },
      ],
    });

    expect(countViolations(baseline)).toBe(0);
    expect(countViolations(target)).toBe(2);
    expect(countFaultEvents(baseline)).toBe(1);
    expect(countFaultEvents(target)).toBe(3);

    const diff = computeRunDiff(baseline, target);
    expect(diff.durationDeltaMS).toBe(10000);
    expect(diff.durationDeltaPct).toBe(125);
    expect(diff.violationDelta).toBe(2);
    expect(diff.requestCountDelta).toBe(2);
    expect(diff.eventCountDelta).toBe(2);
    expect(diff.faultEventDelta).toBe(2);

    const zeroBase = computeRunDiff(makeRun({ duration_ms: 0 }), target);
    expect(zeroBase.durationDeltaPct).toBeNull();
  });

  it('picks showcase pair preferring crash-after-payment PASS vs FAIL, with fallback', () => {
    const basicPass = makeRun({ run_id: 'b-p', scenario: 'basic-checkout', verdict: 'PASS' });
    const basicFail = makeRun({
      run_id: 'b-f',
      scenario: 'basic-checkout',
      verdict: 'FAIL',
      app_image: 'faultline/checkout:buggy-payment',
    });
    const crashPass = makeRun({ run_id: 'c-p', scenario: 'crash-after-payment', verdict: 'PASS' });
    const crashFail = makeRun({
      run_id: 'c-f',
      scenario: 'crash-after-payment',
      verdict: 'FAIL',
      app_image: 'faultline/checkout:buggy-payment',
    });

    const pair = pickShowcaseDiffPair([basicPass, basicFail, crashFail, crashPass]);
    expect(pair?.map((r) => r.run_id)).toEqual(['c-p', 'c-f']);

    // Falls back to first PASS + FAIL pair across different scenarios.
    const fallback = pickShowcaseDiffPair([
      makeRun({ run_id: 'x-p', scenario: 'alpha', verdict: 'PASS' }),
      makeRun({ run_id: 'y-f', scenario: 'beta', verdict: 'FAIL' }),
    ]);
    expect(fallback?.map((r) => r.run_id)).toEqual(['x-p', 'y-f']);

    // Returns null when no PASS + FAIL pair exists.
    expect(pickShowcaseDiffPair([basicPass])).toBeNull();
    expect(pickShowcaseDiffPair([basicPass, crashPass])).toBeNull();
  });

  it('builds presets strictly from real loaded pairs', () => {
    const runs: RunReport[] = [
      makeRun({ run_id: 'crash-p', scenario: 'crash-after-payment', verdict: 'PASS' }),
      makeRun({
        run_id: 'crash-f',
        scenario: 'crash-after-payment',
        verdict: 'FAIL',
        app_image: 'faultline/checkout:buggy-payment',
      }),
      makeRun({ run_id: 'dup-p', scenario: 'duplicate-checkout', verdict: 'PASS' }),
      makeRun({
        run_id: 'dup-f',
        scenario: 'duplicate-checkout',
        verdict: 'FAIL',
        app_image: 'faultline/checkout:buggy-race',
      }),
      makeRun({
        run_id: 'dep-p',
        scenario: 'deploy-sigterm-graceful',
        scenario_type: 'deploy',
        verdict: 'PASS',
      }),
      makeRun({
        run_id: 'dep-f',
        scenario: 'deploy-sigterm-buggy',
        scenario_type: 'deploy',
        verdict: 'FAIL',
        app_image: 'faultline/checkout:buggy-shutdown',
      }),
    ];

    expect(buildDiffPresets(runs)).toEqual([
      {
        label: 'crash-after-payment: PASS vs FAIL',
        baselineId: 'crash-p',
        targetId: 'crash-f',
      },
      {
        label: 'duplicate-checkout: PASS vs FAIL',
        baselineId: 'dup-p',
        targetId: 'dup-f',
      },
      {
        label: 'deploy-sigterm: PASS vs FAIL',
        baselineId: 'dep-p',
        targetId: 'dep-f',
      },
    ]);

    // Missing target omits preset cleanly.
    expect(buildDiffPresets([runs[0], runs[2]])).toEqual([]);
  });

  it('validates run IDs strictly against safe characters', () => {
    expect(isValidRunId('run-c1a7427cdc2e18ef')).toBe(true);
    expect(isValidRunId('abc.123_def')).toBe(true);
    expect(isValidRunId('')).toBe(false);
    expect(isValidRunId('../etc/passwd')).toBe(false);
    expect(isValidRunId('<script>alert(1)</script>')).toBe(false);
  });
});
