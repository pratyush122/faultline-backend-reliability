import { describe, expect, it } from 'vitest';
import { computeOverviewMetrics, deriveProjectsFromRuns, filterRuns } from './metrics';
import { buildReplayCommand, formatDurationMS, isFaultEvent, sanitizeBaseUrl } from './format';
import type { RunReport } from '../types';

const sampleRuns: RunReport[] = [
  {
    schema_version: '1',
    faultline_version: '0.9.0-phase9',
    run_id: 'run-1',
    project: 'checkout-demo',
    scenario: 'crash-after-payment',
    scenario_type: 'crash',
    app_image: 'faultline/checkout:buggy-payment',
    seed: 42,
    started_at: '2026-12-23T17:18:00Z',
    finished_at: '2026-12-23T17:18:10Z',
    duration_ms: 10000,
    verdict: 'FAIL',
    exit_code: 1,
    requests: [],
    invariants: [
      { name: 'one_charge_per_checkout', verdict: 'FAIL', duration_ms: 10 },
      { name: 'one_order_per_checkout', verdict: 'PASS', duration_ms: 5 },
    ],
    events: [],
  },
  {
    schema_version: '1',
    faultline_version: '0.9.0-phase9',
    run_id: 'run-2',
    project: 'checkout-demo',
    scenario: 'basic-checkout',
    scenario_type: 'smoke',
    app_image: 'faultline/checkout:correct',
    seed: 42,
    started_at: '2026-12-23T17:19:00Z',
    finished_at: '2026-12-23T17:19:05Z',
    duration_ms: 5000,
    verdict: 'PASS',
    exit_code: 0,
    requests: [],
    invariants: [{ name: 'one_order_per_checkout', verdict: 'PASS', duration_ms: 5 }],
    events: [],
  },
];

describe('metrics helpers', () => {
  it('computes honest totals, pass rate, and violated invariants', () => {
    const m = computeOverviewMetrics(sampleRuns);
    expect(m.totalRuns).toBe(2);
    expect(m.passCount).toBe(1);
    expect(m.failCount).toBe(1);
    expect(m.passRatePct).toBe(50);
    expect(m.dataViolations).toBe(1);
    expect(m.violatedInvariants).toEqual([{ name: 'one_charge_per_checkout', count: 1 }]);
    expect(m.avgDurationMS).toBe(7500);
  });

  it('handles empty run sets safely', () => {
    const m = computeOverviewMetrics([]);
    expect(m.totalRuns).toBe(0);
    expect(m.passRatePct).toBe(0);
    expect(m.avgDurationMS).toBe(0);
  });

  it('derives projects and filters runs cleanly', () => {
    expect(deriveProjectsFromRuns(sampleRuns)[0].fail_count).toBe(1);
    expect(filterRuns(sampleRuns, 'buggy', 'ALL', 'ALL')).toHaveLength(1);
    expect(filterRuns(sampleRuns, '', 'PASS', 'smoke')).toHaveLength(1);
    expect(filterRuns(sampleRuns, '', 'FAIL', 'smoke')).toHaveLength(0);
  });

  it('tracks SKIPPED and other verdict buckets honestly', () => {
    const withSkipped: RunReport[] = [
      ...sampleRuns,
      {
        ...sampleRuns[1],
        run_id: 'run-3',
        scenario: 'cancelled-run',
        verdict: 'SKIPPED',
        exit_code: 5,
      },
    ];
    const m = computeOverviewMetrics(withSkipped);
    expect(m.skippedCount).toBe(1);
    expect(m.verdictBreakdown.find((v) => v.name === 'SKIPPED')?.count).toBe(1);
    expect(m.typeBreakdown.find((t) => t.type === 'smoke')?.other).toBe(1);
  });
});

describe('format helpers', () => {
  it('formats durations and guards URLs/replay commands', () => {
    expect(formatDurationMS(450)).toBe('450 ms');
    expect(formatDurationMS(2340)).toBe('2.34 s');
    expect(buildReplayCommand('run-abc-123')).toBe('faultline replay artifacts/run-abc-123/replay.yaml');
    expect(buildReplayCommand('../evil')).toBe('faultline replay artifacts/run-id/replay.yaml');
    expect(isFaultEvent('fault_triggered', 'payment_proxy')).toBe(true);
    expect(isFaultEvent('request_sent', 'driver')).toBe(false);
    expect(sanitizeBaseUrl('http://127.0.0.1:8080///')).toBe('http://127.0.0.1:8080');
    expect(sanitizeBaseUrl('javascript:alert(1)')).toBe('');
  });
});
