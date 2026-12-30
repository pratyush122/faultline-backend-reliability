import { useEffect, useRef, useState } from 'react';
import {
  Bar,
  BarChart,
  CartesianGrid,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts';
import { ArrowLeft, Check, Copy, Download, Link2, Play, StopCircle } from 'lucide-react';
import type { DataMode, RunReport } from '../types';
import { buildReplayCommand, downloadJSON, formatDurationMS, formatTimestamp } from '../lib/format';
import { ScenarioTypePill, VerdictBadge } from '../components/StatusBadge';
import { TimelineSwimlane } from '../components/TimelineSwimlane';

type Tab = 'timeline' | 'invariants' | 'requests' | 'containers' | 'replay';

const TAB_ORDER: Tab[] = ['timeline', 'invariants', 'requests', 'containers', 'replay'];

interface RunDetailsPageProps {
  run: RunReport;
  mode: DataMode;
  onBack: () => void;
  onCancelLive?: (runId: string) => Promise<void>;
  onReplayLive?: (runId: string) => Promise<void>;
}

export function RunDetailsPage({
  run,
  mode,
  onBack,
  onCancelLive,
  onReplayLive,
}: RunDetailsPageProps) {
  const [tab, setTab] = useState<Tab>('timeline');
  const [copied, setCopied] = useState(false);
  const [linkCopied, setLinkCopied] = useState(false);
  const [actionState, setActionState] = useState<{ ok: boolean; text: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const copyTimerRef = useRef<number | null>(null);
  const linkCopyTimerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
      if (linkCopyTimerRef.current !== null) {
        window.clearTimeout(linkCopyTimerRef.current);
      }
    };
  }, []);

  useEffect(() => {
    if (copyTimerRef.current !== null) {
      window.clearTimeout(copyTimerRef.current);
      copyTimerRef.current = null;
    }
    if (linkCopyTimerRef.current !== null) {
      window.clearTimeout(linkCopyTimerRef.current);
      linkCopyTimerRef.current = null;
    }
    setTab('timeline');
    setCopied(false);
    setLinkCopied(false);
    setActionState(null);
  }, [run.run_id]);

  const replayCmd = buildReplayCommand(run.run_id);

  async function handleCopy() {
    try {
      await navigator.clipboard.writeText(replayCmd);
      setCopied(true);
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
      copyTimerRef.current = window.setTimeout(() => {
        copyTimerRef.current = null;
        setCopied(false);
      }, 1800);
    } catch {
      setActionState({
        ok: false,
        text: 'Clipboard unavailable — copy manually from the Replay tab.',
      });
    }
  }

  async function handleCopyLink() {
    const permalink = `${window.location.origin}${window.location.pathname}?run=${encodeURIComponent(run.run_id)}`;
    try {
      await navigator.clipboard.writeText(permalink);
      setLinkCopied(true);
      if (linkCopyTimerRef.current !== null) {
        window.clearTimeout(linkCopyTimerRef.current);
      }
      linkCopyTimerRef.current = window.setTimeout(() => {
        linkCopyTimerRef.current = null;
        setLinkCopied(false);
      }, 1800);
    } catch {
      setActionState({
        ok: false,
        text: 'Clipboard unavailable — copy the URL from your browser address bar.',
      });
    }
  }

  async function runLiveAction(fn: (id: string) => Promise<void>, successText: string) {
    setBusy(true);
    setActionState(null);
    try {
      await fn(run.run_id);
      setActionState({ ok: true, text: successText });
    } catch (err) {
      setActionState({
        ok: false,
        text: err instanceof Error ? err.message : 'Action failed.',
      });
    } finally {
      setBusy(false);
    }
  }

  const deployOutcomeData = run.deploy
    ? Object.entries(run.deploy.outcome_counts ?? {}).map(([outcome, count]) => ({ outcome, count }))
    : [];

  return (
    <div className="space-y-5">
      <button
        type="button"
        onClick={onBack}
        className="inline-flex items-center gap-1.5 text-xs font-medium text-[#94A3B8] hover:text-white"
      >
        <ArrowLeft className="h-3.5 w-3.5" />
        Back to test runs
      </button>

      {/* Header card */}
      <div className="rounded-xl border border-[#293548] bg-[#182235] p-5">
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div>
            <div className="flex flex-wrap items-center gap-2.5">
              <VerdictBadge verdict={run.verdict} />
              {run.live_status && (
                <span className="rounded border border-[#293548] bg-[#0B1020] px-2 py-0.5 font-mono text-[11px] uppercase text-[#94A3B8]">
                  {run.live_status}
                </span>
              )}
              <h1 className="text-xl font-semibold tracking-tight text-[#F1F5F9]">
                {run.scenario}
              </h1>
              <ScenarioTypePill type={run.scenario_type} />
            </div>
            <div className="mt-2 flex flex-wrap gap-x-5 gap-y-1 font-mono text-xs text-[#94A3B8]">
              <span>Run: {run.run_id}</span>
              <span>Image: {run.app_image}</span>
              <span>Seed: {run.seed}</span>
              <span>Duration: {formatDurationMS(run.duration_ms)}</span>
              <span>Started: {formatTimestamp(run.started_at)}</span>
            </div>
            {run.infra_error && (
              <p className="mt-2 rounded-lg border border-[#F59E0B]/30 bg-[#F59E0B]/10 px-3 py-1.5 text-xs text-[#F59E0B]">
                Infrastructure error: {run.infra_error}
              </p>
            )}
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              onClick={handleCopyLink}
              className="inline-flex items-center gap-1.5 rounded-lg border border-[#293548] bg-[#0B1020] px-3 py-1.5 text-xs font-medium text-[#CBD5E1] hover:border-[#3B82F6] hover:text-white"
            >
              {linkCopied ? (
                <Check className="h-3.5 w-3.5 text-[#4ADE80]" />
              ) : (
                <Link2 className="h-3.5 w-3.5" />
              )}
              {linkCopied ? 'Link copied' : 'Copy link'}
            </button>
            <button
              type="button"
              onClick={handleCopy}
              className="inline-flex items-center gap-1.5 rounded-lg border border-[#293548] bg-[#0B1020] px-3 py-1.5 text-xs font-medium text-[#CBD5E1] hover:border-[#3B82F6] hover:text-white"
            >
              {copied ? <Check className="h-3.5 w-3.5 text-[#22C55E]" /> : <Copy className="h-3.5 w-3.5" />}
              {copied ? 'Copied' : 'Copy replay cmd'}
            </button>
            <button
              type="button"
              onClick={() => downloadJSON(`${run.run_id}-report.json`, run)}
              className="inline-flex items-center gap-1.5 rounded-lg border border-[#293548] bg-[#0B1020] px-3 py-1.5 text-xs font-medium text-[#CBD5E1] hover:border-[#3B82F6] hover:text-white"
            >
              <Download className="h-3.5 w-3.5" />
              Download JSON
            </button>
            {mode === 'live' && onReplayLive && (
              <button
                type="button"
                disabled={busy}
                onClick={() => runLiveAction(onReplayLive, 'Replay queued.')}
                className="inline-flex items-center gap-1.5 rounded-lg bg-[#3B82F6] px-3 py-1.5 text-xs font-medium text-white hover:bg-[#2563EB] disabled:opacity-50"
              >
                <Play className="h-3.5 w-3.5" />
                Replay run
              </button>
            )}
            {mode === 'live' &&
              onCancelLive &&
              (run.live_status === 'queued' || run.live_status === 'running') && (
                <button
                  type="button"
                  disabled={busy || !!run.live_cancel_requested}
                  onClick={() =>
                    runLiveAction(
                      onCancelLive,
                      run.live_status === 'queued' ? 'Run cancelled.' : 'Cancel requested.',
                    )
                  }
                  className="inline-flex items-center gap-1.5 rounded-lg border border-[#EF4444]/40 bg-[#EF4444]/15 px-3 py-1.5 text-xs font-medium text-[#EF4444] hover:bg-[#EF4444]/25 disabled:opacity-50"
                >
                  <StopCircle className="h-3.5 w-3.5" />
                  {run.live_cancel_requested ? 'Cancel requested' : 'Cancel'}
                </button>
              )}
          </div>
        </div>
        {actionState && (
          <p
            role={actionState.ok ? 'status' : 'alert'}
            className={`mt-2 text-xs ${actionState.ok ? 'text-[#60A5FA]' : 'text-[#EF4444]'}`}
          >
            {actionState.text}
          </p>
        )}
      </div>

      {/* Deploy summary card */}
      {run.deploy && (
        <div className="grid gap-4 rounded-xl border border-[#293548] bg-[#182235] p-4 lg:grid-cols-3">
          <div className="lg:col-span-2">
            <h2 className="text-sm font-semibold text-[#F1F5F9]">Deploy & shutdown telemetry</h2>
            <div className="mt-3 grid grid-cols-2 gap-3 sm:grid-cols-4">
              <MetricMini label="Signal" value={run.deploy.signal} />
              <MetricMini
                label="App exit"
                value={
                  !run.deploy.app_state_observed
                    ? 'unobserved'
                    : run.deploy.app_oom_killed
                      ? `${run.deploy.app_exit_code} (OOM)`
                      : String(run.deploy.app_exit_code)
                }
                danger={
                  run.deploy.app_state_observed &&
                  (run.deploy.app_exit_code !== 0 || run.deploy.app_oom_killed)
                }
              />
              <MetricMini
                label="Drain"
                value={
                  run.deploy.drain_timeout_exceeded
                    ? `${run.deploy.drain_duration_ms}ms (timeout)`
                    : `${run.deploy.drain_duration_ms} ms`
                }
                danger={run.deploy.drain_timeout_exceeded}
              />
              <MetricMini
                label="Readiness gap"
                value={
                  run.deploy.readiness_unrestored
                    ? 'unrestored'
                    : `${run.deploy.readiness_gap_ms} ms`
                }
                danger={run.deploy.readiness_unrestored}
              />
              <MetricMini
                label="In-flight lost"
                value={`${run.deploy.in_flight_interrupted}/${run.deploy.in_flight_at_shutdown}`}
                danger={run.deploy.in_flight_interrupted > 0}
              />
              <MetricMini label="Availability" value={`${run.deploy.availability_pct}%`} />
              <MetricMini
                label="p50 / p95 / p99"
                value={`${run.deploy.latency_p50_ms}/${run.deploy.latency_p95_ms}/${run.deploy.latency_p99_ms}ms`}
              />
              <MetricMini
                label="Data violations"
                value={String(run.deploy.data_violations)}
                danger={run.deploy.data_violations > 0}
              />
            </div>
          </div>
          {deployOutcomeData.length > 0 && (
            <div className="h-40">
              <ResponsiveContainer width="100%" height="100%">
                <BarChart data={deployOutcomeData} layout="vertical">
                  <CartesianGrid strokeDasharray="3 3" stroke="#293548" />
                  <XAxis type="number" allowDecimals={false} stroke="#94A3B8" fontSize={11} />
                  <YAxis
                    type="category"
                    dataKey="outcome"
                    width={120}
                    stroke="#94A3B8"
                    fontSize={10}
                  />
                  <Tooltip
                    contentStyle={{
                      backgroundColor: '#0B1020',
                      borderColor: '#293548',
                      borderRadius: 8,
                      fontSize: 12,
                    }}
                  />
                  <Bar
                    dataKey="count"
                    fill="#3B82F6"
                    radius={[0, 4, 4, 0]}
                    isAnimationActive={false}
                  />
                </BarChart>
              </ResponsiveContainer>
            </div>
          )}
        </div>
      )}

      {/* Tabs */}
      <div
        role="tablist"
        aria-label="Run investigation tabs"
        className="flex flex-wrap gap-1 border-b border-[#293548]"
      >
        {(
          [
            ['timeline', `Timeline (${run.events.length})`],
            ['invariants', `Invariants (${run.invariants.length})`],
            ['requests', `Requests (${run.requests.length})`],
            ['containers', `Containers (${run.containers?.length ?? 0})`],
            ['replay', 'Replay & JSON'],
          ] as const
        ).map(([id, label]) => {
          const active = tab === id;
          return (
            <button
              key={id}
              id={`tab-${id}`}
              type="button"
              role="tab"
              aria-selected={active}
              aria-controls={`tabpanel-${id}`}
              tabIndex={active ? 0 : -1}
              onClick={() => setTab(id)}
              onKeyDown={(e) => {
                if (e.key === 'ArrowRight' || e.key === 'ArrowLeft') {
                  e.preventDefault();
                  const idx = TAB_ORDER.indexOf(id);
                  const nextIdx =
                    e.key === 'ArrowRight'
                      ? (idx + 1) % TAB_ORDER.length
                      : (idx - 1 + TAB_ORDER.length) % TAB_ORDER.length;
                  const next = TAB_ORDER[nextIdx];
                  setTab(next);
                  document.getElementById(`tab-${next}`)?.focus();
                }
              }}
              className={`border-b-2 px-3.5 py-2 text-xs font-medium transition ${
                active
                  ? 'border-[#3B82F6] text-[#60A5FA]'
                  : 'border-transparent text-[#94A3B8] hover:text-[#F1F5F9]'
              }`}
            >
              {label}
            </button>
          );
        })}
      </div>

      {/* Tab content */}
      <div role="tabpanel" id={`tabpanel-${tab}`} aria-labelledby={`tab-${tab}`}>
      {tab === 'timeline' && <TimelineSwimlane events={run.events} />}

      {tab === 'invariants' && (
        <div className="space-y-3">
          {run.invariants.map((inv) => (
            <div
              key={inv.name}
              className={`rounded-xl border p-4 ${
                inv.verdict === 'FAIL'
                  ? 'border-[#EF4444]/40 bg-[#EF4444]/5'
                  : 'border-[#293548] bg-[#182235]'
              }`}
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2.5">
                  <VerdictBadge verdict={inv.verdict} />
                  <span className="font-mono text-sm font-semibold text-[#F1F5F9]">{inv.name}</span>
                </div>
                <span className="font-mono text-[11px] text-[#94A3B8]">{inv.duration_ms} ms</span>
              </div>
              <div className="mt-2 grid gap-2 text-xs sm:grid-cols-2">
                <div>
                  <span className="text-[#94A3B8]">Expected: </span>
                  <span className="text-[#CBD5E1]">{inv.expected || '—'}</span>
                </div>
                <div>
                  <span className="text-[#94A3B8]">Actual: </span>
                  <span className={inv.verdict === 'FAIL' ? 'text-[#EF4444]' : 'text-[#CBD5E1]'}>
                    {inv.actual || inv.message || '—'}
                  </span>
                </div>
              </div>
              {inv.evidence && (
                <pre className="mt-3 overflow-auto rounded-lg border border-[#293548] bg-[#0B1020] p-3 font-mono text-[11px] text-[#CBD5E1]">
                  {JSON.stringify(inv.evidence, null, 2)}
                </pre>
              )}
            </div>
          ))}
        </div>
      )}

      {tab === 'requests' && (
        <div className="overflow-x-auto rounded-xl border border-[#293548] bg-[#182235]">
          <table className="w-full text-left text-xs">
            <thead className="border-b border-[#293548] bg-[#111827] text-[#94A3B8]">
              <tr>
                <th className="px-3 py-2.5">#</th>
                <th className="px-3 py-2.5">Method</th>
                <th className="px-3 py-2.5">Path</th>
                <th className="px-3 py-2.5">Status</th>
                <th className="px-3 py-2.5">Outcome</th>
                <th className="px-3 py-2.5">Duration</th>
                <th className="px-3 py-2.5">Idempotency Key</th>
                <th className="px-3 py-2.5">Error</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[#293548] font-mono">
              {run.requests.map((req) => (
                <tr key={req.index}>
                  <td className="px-3 py-2 text-[#94A3B8]">{req.index}</td>
                  <td className="px-3 py-2 text-[#CBD5E1]">{req.method}</td>
                  <td className="px-3 py-2 text-[#CBD5E1]">{req.path}</td>
                  <td
                    className={`px-3 py-2 ${
                      req.status_code && req.status_code < 400
                        ? 'text-[#22C55E]'
                        : req.status_code && req.status_code >= 500
                          ? 'text-[#EF4444]'
                          : 'text-[#F59E0B]'
                    }`}
                  >
                    {req.status_code || '—'}
                  </td>
                  <td className="px-3 py-2 text-[#CBD5E1]">
                    {req.outcome || (req.error ? 'error' : 'ok')}
                    {req.in_flight_at_shutdown ? ' (in-flight)' : ''}
                  </td>
                  <td className="px-3 py-2 text-[#94A3B8]">{req.duration_ms} ms</td>
                  <td className="px-3 py-2 text-[#94A3B8]">{req.idempotency_key || '—'}</td>
                  <td className="px-3 py-2 text-[#EF4444]">{req.error || '—'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {tab === 'containers' && (
        <div className="overflow-x-auto rounded-xl border border-[#293548] bg-[#182235]">
          <table className="w-full text-left text-xs">
            <thead className="border-b border-[#293548] bg-[#111827] text-[#94A3B8]">
              <tr>
                <th className="px-4 py-2.5">Name</th>
                <th className="px-4 py-2.5">Role</th>
                <th className="px-4 py-2.5">Status</th>
                <th className="px-4 py-2.5">Exit Code</th>
                <th className="px-4 py-2.5">OOM Killed</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[#293548] font-mono">
              {(run.containers ?? []).length === 0 ? (
                <tr>
                  <td colSpan={5} className="px-4 py-8 text-center font-sans text-[#94A3B8]">
                    No container state snapshots captured for this run.
                  </td>
                </tr>
              ) : (
                (run.containers ?? []).map((c) => (
                  <tr key={c.name}>
                    <td className="px-4 py-2.5 text-[#CBD5E1]">{c.name}</td>
                    <td className="px-4 py-2.5 text-[#94A3B8]">{c.role}</td>
                    <td className="px-4 py-2.5 text-[#CBD5E1]">{c.status}</td>
                    <td className={`px-4 py-2.5 ${c.exit_code !== 0 ? 'text-[#EF4444]' : 'text-[#22C55E]'}`}>
                      {c.exit_code}
                    </td>
                    <td className={`px-4 py-2.5 ${c.oom_killed ? 'text-[#EF4444]' : 'text-[#94A3B8]'}`}>
                      {String(c.oom_killed)}
                    </td>
                  </tr>
                ))
              )}
            </tbody>
          </table>
        </div>
      )}

      {tab === 'replay' && (
        <div className="space-y-4">
          <div className="rounded-xl border border-[#293548] bg-[#182235] p-4">
            <h3 className="text-sm font-semibold text-[#F1F5F9]">Reproduce locally</h3>
            <p className="mt-1 text-xs text-[#94A3B8]">
              Download the corresponding CI artifact (<code className="font-mono text-[#CBD5E1]">replay.yaml</code>) and run:
            </p>
            <div className="mt-2 flex items-center gap-2">
              <code className="flex-1 overflow-x-auto rounded-lg border border-[#293548] bg-[#0B1020] px-3 py-2 text-xs text-[#60A5FA]">
                {replayCmd}
              </code>
            </div>
            <p className="mt-2 text-[11px] text-[#94A3B8]">
              Concurrent duplicate-request races are replayed best-effort with honest m/k flakiness reporting; boundary crashes replay at exact protocol boundaries.
            </p>
          </div>
          <div className="rounded-xl border border-[#293548] bg-[#182235] p-4">
            <h3 className="text-sm font-semibold text-[#F1F5F9]">Redacted report JSON</h3>
            <pre className="mt-2 max-h-[420px] overflow-auto rounded-lg border border-[#293548] bg-[#0B1020] p-3 font-mono text-[11px] text-[#CBD5E1]">
              {JSON.stringify(run, null, 2)}
            </pre>
          </div>
        </div>
      )}
      </div>
    </div>
  );
}

function MetricMini({
  label,
  value,
  danger,
}: {
  label: string;
  value: string;
  danger?: boolean;
}) {
  return (
    <div className="rounded-lg border border-[#293548] bg-[#0B1020] px-3 py-2">
      <div className="text-[10px] uppercase tracking-wide text-[#94A3B8]">{label}</div>
      <div
        className={`mt-0.5 font-mono text-sm font-semibold ${danger ? 'text-[#EF4444]' : 'text-[#F1F5F9]'}`}
      >
        {value}
      </div>
    </div>
  );
}
