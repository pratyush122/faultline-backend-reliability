import { useMemo } from 'react';
import {
  Bar,
  BarChart,
  CartesianGrid,
  Cell,
  Legend,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts';
import { AlertTriangle, CheckCircle2, Clock, GitCompareArrows, Layers } from 'lucide-react';
import type { RunReport } from '../types';
import { pickShowcaseDiffPair } from '../lib/diff';
import { computeOverviewMetrics } from '../lib/metrics';
import { formatDurationMS } from '../lib/format';
import { ScenarioTypePill, VerdictBadge } from '../components/StatusBadge';

interface OverviewPageProps {
  runs: RunReport[];
  onSelectRun: (runId: string) => void;
  onViewAllRuns: () => void;
  onOpenCompare?: (baselineId: string, targetId: string) => void;
}

export function OverviewPage({
  runs,
  onSelectRun,
  onViewAllRuns,
  onOpenCompare,
}: OverviewPageProps) {
  const m = useMemo(() => computeOverviewMetrics(runs), [runs]);
  const showcasePair = useMemo(() => pickShowcaseDiffPair(runs), [runs]);
  const recentFailures = useMemo(
    () =>
      runs
        .filter((r) => r.verdict === 'FAIL' || r.verdict === 'ERROR')
        .slice()
        .sort((a, b) => new Date(b.started_at).getTime() - new Date(a.started_at).getTime())
        .slice(0, 5),
    [runs],
  );
  const otherCount = m.inconclusiveCount + m.errorCount + m.skippedCount;

  if (runs.length === 0) {
    return (
      <div className="rounded-xl border border-[#293548] bg-[#182235] p-12 text-center">
        <Layers className="mx-auto h-8 w-8 text-[#64748B]" />
        <h2 className="mt-3 text-base font-semibold text-[#F1F5F9]">No test runs yet</h2>
        <p className="mt-1 text-sm text-[#94A3B8]">
          Queue a run via the CLI/API or switch to Static CI Snapshot mode in Settings to explore real CI runs.
        </p>
      </div>
    );
  }

  return (
    <div className="space-y-6">
      <div>
        <h1 className="text-xl font-semibold tracking-tight text-[#F1F5F9]">
          Reliability overview
        </h1>
        <p className="mt-1 text-sm text-[#94A3B8]">
          Persistent-data invariant verification across smoke, crash, duplicate, and deploy failure scenarios.
        </p>
      </div>

      {showcasePair && onOpenCompare && (
        <div className="flex flex-wrap items-center justify-between gap-4 rounded-xl border border-[#3B82F6]/35 bg-[#182235] px-4 py-3">
          <div className="min-w-0">
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-xs font-semibold uppercase tracking-wide text-[#93C5FD]">
                Side-by-side diff
              </span>
              <VerdictBadge verdict={showcasePair[0].verdict} />
              <span className="text-xs text-[#94A3B8]" aria-hidden="true">
                vs
              </span>
              <VerdictBadge verdict={showcasePair[1].verdict} />
            </div>
            <p className="mt-1 truncate text-sm text-[#CBD5E1]">
              Compare <span className="font-mono text-[#F1F5F9]">{showcasePair[0].scenario}</span>{' '}
              ({showcasePair[0].app_image} vs {showcasePair[1].app_image}) to inspect invariant regressions and timeline divergence.
            </p>
          </div>
          <button
            type="button"
            onClick={() => onOpenCompare(showcasePair[0].run_id, showcasePair[1].run_id)}
            className="inline-flex shrink-0 items-center gap-1.5 rounded-lg bg-[#3B82F6] px-3.5 py-2 text-xs font-medium text-white transition hover:bg-[#2563EB]"
          >
            <GitCompareArrows className="h-3.5 w-3.5" />
            Compare PASS vs FAIL
          </button>
        </div>
      )}

      {/* KPI Cards */}
      <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
        <KpiCard
          label="Total runs"
          value={String(m.totalRuns)}
          sub={`${m.uniqueScenarios} distinct scenarios`}
          icon={Layers}
          tone="blue"
        />
        <KpiCard
          label="Pass rate"
          value={`${m.passRatePct}%`}
          sub={
            otherCount > 0
              ? `${m.passCount} passed · ${m.failCount} failed · ${otherCount} other`
              : `${m.passCount} passed · ${m.failCount} failed`
          }
          icon={CheckCircle2}
          tone={m.passRatePct >= 75 ? 'green' : 'amber'}
        />
        <KpiCard
          label="Data violations"
          value={String(m.dataViolations)}
          sub={`Across ${m.violatedInvariants.length} invariant rule(s)`}
          icon={AlertTriangle}
          tone={m.dataViolations > 0 ? 'red' : 'green'}
        />
        <KpiCard
          label="Avg duration"
          value={formatDurationMS(m.avgDurationMS)}
          sub="Per isolated sandbox run"
          icon={Clock}
          tone="slate"
        />
      </div>

      {/* Charts */}
      <div className="grid gap-4 lg:grid-cols-2">
        <div className="rounded-xl border border-[#293548] bg-[#182235] p-4">
          <h2 className="text-sm font-semibold text-[#F1F5F9]">Outcomes by scenario type</h2>
          <p className="mt-0.5 text-xs text-[#94A3B8]">
            Deliberate buggy variants fail invariants; hardened variants pass.
          </p>
          <div className="mt-4 h-60">
            <ResponsiveContainer width="100%" height="100%">
              <BarChart data={m.typeBreakdown}>
                <CartesianGrid strokeDasharray="3 3" stroke="#293548" />
                <XAxis dataKey="type" stroke="#94A3B8" fontSize={12} />
                <YAxis allowDecimals={false} stroke="#94A3B8" fontSize={12} />
                <Tooltip
                  contentStyle={{
                    backgroundColor: '#0B1020',
                    borderColor: '#293548',
                    borderRadius: 8,
                    fontSize: 12,
                  }}
                />
                <Legend wrapperStyle={{ fontSize: 12 }} />
                <Bar
                  dataKey="pass"
                  name="PASS"
                  stackId="a"
                  fill="#22C55E"
                  isAnimationActive={false}
                />
                <Bar
                  dataKey="fail"
                  name="FAIL"
                  stackId="a"
                  fill="#EF4444"
                  isAnimationActive={false}
                />
                <Bar
                  dataKey="other"
                  name="OTHER"
                  stackId="a"
                  fill="#94A3B8"
                  radius={[4, 4, 0, 0]}
                  isAnimationActive={false}
                />
              </BarChart>
            </ResponsiveContainer>
          </div>
        </div>

        <div className="rounded-xl border border-[#293548] bg-[#182235] p-4">
          <h2 className="text-sm font-semibold text-[#F1F5F9]">Verdict distribution</h2>
          <p className="mt-0.5 text-xs text-[#94A3B8]">
            Totals computed directly from verified run reports.
          </p>
          <div className="mt-4 h-60">
            <ResponsiveContainer width="100%" height="100%">
              <BarChart data={m.verdictBreakdown}>
                <CartesianGrid strokeDasharray="3 3" stroke="#293548" />
                <XAxis dataKey="name" stroke="#94A3B8" fontSize={12} />
                <YAxis allowDecimals={false} stroke="#94A3B8" fontSize={12} />
                <Tooltip
                  contentStyle={{
                    backgroundColor: '#0B1020',
                    borderColor: '#293548',
                    borderRadius: 8,
                    fontSize: 12,
                  }}
                />
                <Bar dataKey="count" name="Runs" radius={[6, 6, 0, 0]} isAnimationActive={false}>
                  {m.verdictBreakdown.map((entry) => (
                    <Cell key={entry.name} fill={entry.color} />
                  ))}
                </Bar>
              </BarChart>
            </ResponsiveContainer>
          </div>
        </div>
      </div>

      {/* Bottom grid */}
      <div className="grid gap-4 lg:grid-cols-3">
        {/* Most violated invariants */}
        <div className="rounded-xl border border-[#293548] bg-[#182235] p-4">
          <h2 className="text-sm font-semibold text-[#F1F5F9]">Violated invariants</h2>
          <div className="mt-3 space-y-2.5">
            {m.violatedInvariants.length === 0 ? (
              <p className="text-xs text-[#94A3B8]">Zero invariant violations in dataset.</p>
            ) : (
              m.violatedInvariants.map((inv) => {
                const pct = Math.max(8, Math.round((inv.count / m.dataViolations) * 100));
                return (
                  <div key={inv.name}>
                    <div className="flex items-center justify-between text-xs">
                      <span className="font-mono text-[#CBD5E1]">{inv.name}</span>
                      <span className="font-semibold text-[#EF4444]">{inv.count}</span>
                    </div>
                    <div className="mt-1 h-1.5 overflow-hidden rounded-full bg-[#0B1020]">
                      <div className="h-full rounded-full bg-[#EF4444]" style={{ width: `${pct}%` }} />
                    </div>
                  </div>
                );
              })
            )}
          </div>
        </div>

        {/* Recent failures */}
        <div className="rounded-xl border border-[#293548] bg-[#182235] p-4 lg:col-span-2">
          <div className="flex items-center justify-between">
            <h2 className="text-sm font-semibold text-[#F1F5F9]">Detected failures to investigate</h2>
            <button
              type="button"
              onClick={onViewAllRuns}
              className="text-xs font-medium text-[#60A5FA] hover:underline"
            >
              View all runs →
            </button>
          </div>
          <div className="mt-3 divide-y divide-[#293548]">
            {recentFailures.map((r) => {
              const firstFail = r.invariants.find((i) => i.verdict === 'FAIL');
              return (
                <button
                  key={r.run_id}
                  type="button"
                  onClick={() => onSelectRun(r.run_id)}
                  className="flex w-full flex-wrap items-center justify-between gap-2 py-2.5 text-left transition hover:bg-[#1e2a42]/60"
                >
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                      <VerdictBadge verdict={r.verdict} />
                      <span className="font-medium text-[#F1F5F9]">{r.scenario}</span>
                      <ScenarioTypePill type={r.scenario_type} />
                    </div>
                    <p className="mt-0.5 truncate font-mono text-[11px] text-[#94A3B8]">
                      {r.app_image}
                      {firstFail ? ` · violated ${firstFail.name}` : ''}
                    </p>
                  </div>
                  <span className="font-mono text-xs text-[#94A3B8]">
                    {formatDurationMS(r.duration_ms)}
                  </span>
                </button>
              );
            })}
          </div>
        </div>
      </div>
    </div>
  );
}

function KpiCard({
  label,
  value,
  sub,
  icon: Icon,
  tone,
}: {
  label: string;
  value: string;
  sub: string;
  icon: typeof Layers;
  tone: 'blue' | 'green' | 'red' | 'amber' | 'slate';
}) {
  const colors = {
    blue: 'text-[#3B82F6] bg-[#3B82F6]/15',
    green: 'text-[#22C55E] bg-[#22C55E]/15',
    red: 'text-[#EF4444] bg-[#EF4444]/15',
    amber: 'text-[#F59E0B] bg-[#F59E0B]/15',
    slate: 'text-[#94A3B8] bg-[#94A3B8]/15',
  }[tone];

  return (
    <div className="rounded-xl border border-[#293548] bg-[#182235] p-4">
      <div className="flex items-center justify-between">
        <span className="text-xs font-medium text-[#94A3B8]">{label}</span>
        <div className={`rounded-lg p-1.5 ${colors}`}>
          <Icon className="h-4 w-4" />
        </div>
      </div>
      <div className="mt-2 text-2xl font-semibold tracking-tight text-[#F1F5F9]">{value}</div>
      <div className="mt-1 text-xs text-[#94A3B8]">{sub}</div>
    </div>
  );
}
