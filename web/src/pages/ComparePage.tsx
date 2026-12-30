import { useEffect, useMemo, useRef, useState } from 'react';
import {
  ArrowLeftRight,
  Check,
  Clock,
  ExternalLink,
  GitCompareArrows,
  Link2,
  Loader2,
  ShieldAlert,
  Zap,
} from 'lucide-react';
import type { RunReport } from '../types';
import {
  buildDiffPresets,
  computeRunDiff,
  countFaultEvents,
  countViolations,
  type InvariantDiffStatus,
} from '../lib/diff';
import { formatDurationMS } from '../lib/format';
import { ScenarioTypePill, VerdictBadge } from '../components/StatusBadge';
import { TimelineSwimlane } from '../components/TimelineSwimlane';

interface ComparePageProps {
  runs: RunReport[];
  baselineId: string | null;
  targetId: string | null;
  baselineRun: RunReport | null;
  targetRun: RunReport | null;
  hydrating?: boolean;
  onChangePair: (baselineId: string, targetId: string) => void;
  onSelectRun: (runId: string) => void;
}

const DIFF_BADGE_STYLE: Record<InvariantDiffStatus, string> = {
  FIXED: 'bg-[#22C55E]/15 text-[#4ADE80] border-[#22C55E]/35',
  REGRESSED: 'bg-[#EF4444]/15 text-[#FCA5A5] border-[#EF4444]/40',
  MATCH: 'bg-[#94A3B8]/15 text-[#CBD5E1] border-[#94A3B8]/30',
  CHANGED: 'bg-[#F59E0B]/15 text-[#FCD34D] border-[#F59E0B]/35',
  ADDED: 'bg-[#3B82F6]/15 text-[#93C5FD] border-[#3B82F6]/35',
  REMOVED: 'bg-[#A855F7]/15 text-[#D8B4FE] border-[#A855F7]/35',
};

function formatSignedNumber(n: number): string {
  if (n > 0) return `+${n}`;
  return String(n);
}

function formatSignedDuration(ms: number): string {
  if (ms === 0) return '0 ms';
  const sign = ms > 0 ? '+' : '-';
  return `${sign}${formatDurationMS(Math.abs(ms))}`;
}

function runOptionLabel(r: RunReport): string {
  return `${r.scenario} — ${r.verdict} (${r.app_image}) · ${r.run_id.slice(0, 12)}`;
}

function buildComparePermalink(baselineId: string, targetId: string): string {
  const base = `${window.location.origin}${window.location.pathname}`;
  return `${base}?compare=${encodeURIComponent(baselineId)},${encodeURIComponent(targetId)}`;
}

export function ComparePage({
  runs,
  baselineId,
  targetId,
  baselineRun,
  targetRun,
  hydrating = false,
  onChangePair,
  onSelectRun,
}: ComparePageProps) {
  const [copied, setCopied] = useState(false);
  const [copyStatus, setCopyStatus] = useState<string | null>(null);
  const copyTimerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
    };
  }, []);

  useEffect(() => {
    if (copyTimerRef.current !== null) {
      window.clearTimeout(copyTimerRef.current);
      copyTimerRef.current = null;
    }
    setCopied(false);
    setCopyStatus(null);
  }, [baselineId, targetId]);

  const presets = useMemo(() => buildDiffPresets(runs), [runs]);

  const resolvedBaseline = baselineRun ?? runs[0] ?? null;
  const resolvedTarget = targetRun ?? runs[1] ?? runs[0] ?? null;

  const diff = useMemo(() => {
    if (!resolvedBaseline || !resolvedTarget) return null;
    return computeRunDiff(resolvedBaseline, resolvedTarget);
  }, [resolvedBaseline, resolvedTarget]);

  if (runs.length < 2 || !diff || !resolvedBaseline || !resolvedTarget) {
    return (
      <div className="rounded-xl border border-[#293548] bg-[#182235] p-12 text-center">
        <GitCompareArrows className="mx-auto h-8 w-8 text-[#94A3B8]" />
        <h1 className="mt-3 text-base font-semibold text-[#F1F5F9]">
          Need at least two runs to compare
        </h1>
        <p className="mt-1 text-sm text-[#94A3B8]">
          Load a snapshot or execute two runs in live API mode to compare persistent-data invariants and monotonic timelines side by side.
        </p>
      </div>
    );
  }

  const baseViolations = countViolations(resolvedBaseline);
  const targetViolations = countViolations(resolvedTarget);
  const baseFaults = countFaultEvents(resolvedBaseline);
  const targetFaults = countFaultEvents(resolvedTarget);

  async function handleCopyShareLink() {
    if (!resolvedBaseline || !resolvedTarget) return;
    const url = buildComparePermalink(resolvedBaseline.run_id, resolvedTarget.run_id);
    try {
      await navigator.clipboard.writeText(url);
      setCopied(true);
      setCopyStatus(null);
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
      copyTimerRef.current = window.setTimeout(() => {
        copyTimerRef.current = null;
        setCopied(false);
      }, 1800);
    } catch {
      setCopyStatus('Clipboard unavailable — copy the URL from your browser address bar.');
    }
  }

  const regressedCount = diff.invariantDiffs.filter((d) => d.status === 'REGRESSED').length;
  const fixedCount = diff.invariantDiffs.filter((d) => d.status === 'FIXED').length;

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight text-[#F1F5F9]">
            Trace &amp; invariant diff
          </h1>
          <p className="mt-1 text-sm text-[#94A3B8]">
            Compare a baseline run against a target run to pinpoint invariant regressions and monotonic timeline divergence.
          </p>
        </div>
        {hydrating && (
          <span className="inline-flex items-center gap-1.5 rounded-full border border-[#3B82F6]/30 bg-[#3B82F6]/10 px-2.5 py-1 text-xs font-medium text-[#93C5FD]">
            <Loader2 className="h-3.5 w-3.5 animate-spin" />
            Hydrating live traces…
          </span>
        )}
      </div>

      {/* Controls */}
      <div className="space-y-4 rounded-xl border border-[#293548] bg-[#182235] p-4">
        {presets.length > 0 && (
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-xs font-medium text-[#94A3B8]">Presets:</span>
            {presets.map((preset) => {
              const active =
                resolvedBaseline.run_id === preset.baselineId &&
                resolvedTarget.run_id === preset.targetId;
              return (
                <button
                  key={preset.label}
                  type="button"
                  onClick={() => onChangePair(preset.baselineId, preset.targetId)}
                  className={`rounded-full border px-3 py-1 text-xs font-medium transition ${
                    active
                      ? 'border-[#3B82F6] bg-[#3B82F6]/20 text-[#93C5FD]'
                      : 'border-[#293548] bg-[#0B1020] text-[#CBD5E1] hover:border-[#3B82F6]/60 hover:text-white'
                  }`}
                >
                  {preset.label}
                </button>
              );
            })}
          </div>
        )}

        <div className="grid gap-3 lg:grid-cols-[1fr_auto_1fr_auto] lg:items-end">
          <div className="min-w-0">
            <label
              htmlFor="compare-baseline"
              className="mb-1.5 block text-xs font-medium text-[#CBD5E1]"
            >
              Baseline run
            </label>
            <select
              id="compare-baseline"
              aria-label="Baseline run"
              value={resolvedBaseline.run_id}
              onChange={(e) => onChangePair(e.target.value, resolvedTarget.run_id)}
              className="w-full rounded-lg border border-[#293548] bg-[#0B1020] px-3 py-2 text-xs text-[#F1F5F9]"
            >
              {runs.map((r) => (
                <option key={r.run_id} value={r.run_id}>
                  {runOptionLabel(r)}
                </option>
              ))}
            </select>
          </div>

          <button
            type="button"
            onClick={() => onChangePair(resolvedTarget.run_id, resolvedBaseline.run_id)}
            className="inline-flex h-9 items-center justify-center gap-1.5 rounded-lg border border-[#293548] bg-[#0B1020] px-3 text-xs font-medium text-[#CBD5E1] transition hover:border-[#3B82F6] hover:text-white"
            aria-label="Swap baseline and target runs"
          >
            <ArrowLeftRight className="h-3.5 w-3.5" />
            Swap
          </button>

          <div className="min-w-0">
            <label
              htmlFor="compare-target"
              className="mb-1.5 block text-xs font-medium text-[#CBD5E1]"
            >
              Target run
            </label>
            <select
              id="compare-target"
              aria-label="Target run"
              value={resolvedTarget.run_id}
              onChange={(e) => onChangePair(resolvedBaseline.run_id, e.target.value)}
              className="w-full rounded-lg border border-[#293548] bg-[#0B1020] px-3 py-2 text-xs text-[#F1F5F9]"
            >
              {runs.map((r) => (
                <option key={r.run_id} value={r.run_id}>
                  {runOptionLabel(r)}
                </option>
              ))}
            </select>
          </div>

          <button
            type="button"
            onClick={handleCopyShareLink}
            className="inline-flex h-9 items-center justify-center gap-1.5 rounded-lg bg-[#3B82F6] px-3.5 text-xs font-medium text-white transition hover:bg-[#2563EB]"
          >
            {copied ? <Check className="h-3.5 w-3.5" /> : <Link2 className="h-3.5 w-3.5" />}
            {copied ? 'Link copied' : 'Copy share link'}
          </button>
        </div>

        {copyStatus && (
          <p role="alert" className="text-xs text-[#FCA5A5]">
            {copyStatus}
          </p>
        )}
      </div>

      {/* Delta KPI cards */}
      <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
        <div className="rounded-xl border border-[#293548] bg-[#182235] p-4">
          <div className="flex items-center justify-between">
            <span className="text-xs font-medium text-[#94A3B8]">Verdict shift</span>
            <div className="rounded-lg bg-[#3B82F6]/15 p-1.5 text-[#60A5FA]">
              <GitCompareArrows className="h-4 w-4" />
            </div>
          </div>
          <div className="mt-2 flex flex-wrap items-center gap-2">
            <VerdictBadge verdict={resolvedBaseline.verdict} />
            <span className="text-xs text-[#94A3B8]" aria-hidden="true">
              →
            </span>
            <VerdictBadge verdict={resolvedTarget.verdict} />
          </div>
          <div className="mt-1.5 text-xs text-[#94A3B8]">
            {diff.verdictChanged
              ? regressedCount > 0
                ? `${regressedCount} invariant regression(s)`
                : fixedCount > 0
                  ? `${fixedCount} invariant fix(es)`
                  : 'Outcome changed across runs'
              : `Unchanged (${resolvedTarget.verdict})`}
          </div>
        </div>

        <DeltaKpiCard
          label="Data violations delta"
          value={formatSignedNumber(diff.violationDelta)}
          sub={`${baseViolations} → ${targetViolations} violated invariant(s)`}
          tone={diff.violationDelta > 0 ? 'red' : diff.violationDelta < 0 ? 'green' : 'slate'}
          icon={ShieldAlert}
        />

        <DeltaKpiCard
          label="Duration delta"
          value={formatSignedDuration(diff.durationDeltaMS)}
          sub={
            diff.durationDeltaPct !== null
              ? `${diff.durationDeltaPct > 0 ? '+' : ''}${diff.durationDeltaPct}% (${formatDurationMS(resolvedBaseline.duration_ms)} → ${formatDurationMS(resolvedTarget.duration_ms)})`
              : `${formatDurationMS(resolvedBaseline.duration_ms)} → ${formatDurationMS(resolvedTarget.duration_ms)}`
          }
          tone={diff.durationDeltaMS > 0 ? 'amber' : diff.durationDeltaMS < 0 ? 'green' : 'slate'}
          icon={Clock}
        />

        <DeltaKpiCard
          label="Fault events delta"
          value={formatSignedNumber(diff.faultEventDelta)}
          sub={`${baseFaults} → ${targetFaults} fault · ${formatSignedNumber(diff.eventCountDelta)} events · ${formatSignedNumber(diff.requestCountDelta)} reqs`}
          tone={diff.faultEventDelta !== 0 ? 'amber' : 'slate'}
          icon={Zap}
        />
      </div>

      {/* Invariant comparison table */}
      <section className="rounded-xl border border-[#293548] bg-[#182235]">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#293548] px-4 py-3">
          <div>
            <h2 className="text-sm font-semibold text-[#F1F5F9]">Invariant-by-invariant comparison</h2>
            <p className="mt-0.5 text-xs text-[#94A3B8]">
              Actionable diffs sorted first: regressions, fixes, and changed observed values.
            </p>
          </div>
          <div className="flex flex-wrap gap-2 text-xs text-[#CBD5E1]">
            {regressedCount > 0 && (
              <span className="font-mono text-[#FCA5A5]">{regressedCount} regressed</span>
            )}
            {fixedCount > 0 && <span className="font-mono text-[#4ADE80]">{fixedCount} fixed</span>}
            <span className="font-mono text-[#94A3B8]">{diff.invariantDiffs.length} total</span>
          </div>
        </div>

        <div className="overflow-x-auto">
          <table className="w-full text-left text-xs">
            <thead className="border-b border-[#293548] bg-[#111827] text-[#94A3B8]">
              <tr>
                <th className="px-4 py-2.5 font-medium">Invariant</th>
                <th className="px-4 py-2.5 font-medium">Diff</th>
                <th className="px-4 py-2.5 font-medium">Baseline ({resolvedBaseline.verdict})</th>
                <th className="px-4 py-2.5 font-medium">Target ({resolvedTarget.verdict})</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[#293548]">
              {diff.invariantDiffs.length === 0 ? (
                <tr>
                  <td colSpan={4} className="px-4 py-8 text-center text-[#94A3B8]">
                    Neither run recorded invariant checks.
                  </td>
                </tr>
              ) : (
                diff.invariantDiffs.map((row) => (
                  <tr
                    key={row.name}
                    className={
                      row.status === 'REGRESSED'
                        ? 'bg-[#EF4444]/5'
                        : row.status === 'FIXED'
                          ? 'bg-[#22C55E]/5'
                          : undefined
                    }
                  >
                    <td className="px-4 py-3 align-top font-mono font-medium text-[#F1F5F9]">
                      {row.name}
                    </td>
                    <td className="px-4 py-3 align-top">
                      <span
                        className={`inline-flex items-center rounded-md border px-2 py-0.5 text-[11px] font-semibold tracking-wide ${DIFF_BADGE_STYLE[row.status]}`}
                      >
                        {row.status}
                      </span>
                    </td>
                    <td className="max-w-sm px-4 py-3 align-top">
                      {row.baselineVerdict ? (
                        <div className="space-y-1">
                          <VerdictBadge verdict={row.baselineVerdict} />
                          <div className="text-[#CBD5E1]">
                            <span className="text-[#94A3B8]">Expected: </span>
                            {row.baselineExpected || '—'}
                          </div>
                          <div
                            className={
                              row.baselineVerdict === 'FAIL' ? 'text-[#FCA5A5]' : 'text-[#CBD5E1]'
                            }
                          >
                            <span className="text-[#94A3B8]">Actual: </span>
                            {row.baselineActual || '—'}
                          </div>
                        </div>
                      ) : (
                        <span className="text-[#94A3B8]">Not evaluated</span>
                      )}
                    </td>
                    <td className="max-w-sm px-4 py-3 align-top">
                      {row.targetVerdict ? (
                        <div className="space-y-1">
                          <VerdictBadge verdict={row.targetVerdict} />
                          <div className="text-[#CBD5E1]">
                            <span className="text-[#94A3B8]">Expected: </span>
                            {row.targetExpected || '—'}
                          </div>
                          <div
                            className={
                              row.targetVerdict === 'FAIL' ? 'text-[#FCA5A5]' : 'text-[#CBD5E1]'
                            }
                          >
                            <span className="text-[#94A3B8]">Actual: </span>
                            {row.targetActual || '—'}
                          </div>
                        </div>
                      ) : (
                        <span className="text-[#94A3B8]">Not evaluated</span>
                      )}
                    </td>
                  </tr>
                ))
              )}
            </tbody>
          </table>
        </div>
      </section>

      {/* Stacked full-width monotonic timelines (clear readability on laptop viewports) */}
      <div className="grid gap-4">
        <TimelinePanel
          label="Baseline timeline"
          testId="compare-baseline-panel"
          run={resolvedBaseline}
          faultCount={baseFaults}
          onSelectRun={onSelectRun}
        />
        <TimelinePanel
          label="Target timeline"
          testId="compare-target-panel"
          run={resolvedTarget}
          faultCount={targetFaults}
          onSelectRun={onSelectRun}
        />
      </div>
    </div>
  );
}

function DeltaKpiCard({
  label,
  value,
  sub,
  tone,
  icon: Icon,
}: {
  label: string;
  value: string;
  sub: string;
  tone: 'green' | 'red' | 'amber' | 'slate';
  icon: typeof Clock;
}) {
  const iconTone = {
    green: 'bg-[#22C55E]/15 text-[#4ADE80]',
    red: 'bg-[#EF4444]/15 text-[#FCA5A5]',
    amber: 'bg-[#F59E0B]/15 text-[#FCD34D]',
    slate: 'bg-[#94A3B8]/15 text-[#CBD5E1]',
  }[tone];

  const valueTone = {
    green: 'text-[#4ADE80]',
    red: 'text-[#FCA5A5]',
    amber: 'text-[#FCD34D]',
    slate: 'text-[#F1F5F9]',
  }[tone];

  return (
    <div className="rounded-xl border border-[#293548] bg-[#182235] p-4">
      <div className="flex items-center justify-between">
        <span className="text-xs font-medium text-[#94A3B8]">{label}</span>
        <div className={`rounded-lg p-1.5 ${iconTone}`}>
          <Icon className="h-4 w-4" />
        </div>
      </div>
      <div className={`mt-2 font-mono text-2xl font-semibold tracking-tight ${valueTone}`}>
        {value}
      </div>
      <div className="mt-1 text-xs text-[#94A3B8]">{sub}</div>
    </div>
  );
}

function TimelinePanel({
  label,
  testId,
  run,
  faultCount,
  onSelectRun,
}: {
  label: string;
  testId: string;
  run: RunReport;
  faultCount: number;
  onSelectRun: (runId: string) => void;
}) {
  return (
    <section
      aria-label={label}
      data-testid={testId}
      className="min-w-0 space-y-3 rounded-xl border border-[#293548] bg-[#182235] p-4"
    >
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-xs font-semibold uppercase tracking-wide text-[#94A3B8]">
              {label}
            </span>
            <VerdictBadge verdict={run.verdict} />
            <ScenarioTypePill type={run.scenario_type} />
          </div>
          <h3 className="mt-1 truncate text-sm font-semibold text-[#F1F5F9]">{run.scenario}</h3>
          <p className="mt-0.5 truncate font-mono text-[11px] text-[#94A3B8]">
            {run.app_image} · {run.run_id} · {run.events.length} events · {faultCount} fault(s)
          </p>
        </div>
        <button
          type="button"
          onClick={() => onSelectRun(run.run_id)}
          className="inline-flex items-center gap-1 rounded-lg border border-[#293548] bg-[#0B1020] px-2.5 py-1 text-xs font-medium text-[#CBD5E1] hover:border-[#3B82F6] hover:text-white"
        >
          <ExternalLink className="h-3 w-3" />
          Inspect run
        </button>
      </div>
      <TimelineSwimlane events={run.events} />
    </section>
  );
}
