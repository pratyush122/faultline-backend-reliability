import { useMemo } from 'react';
import { Search } from 'lucide-react';
import type { RunReport } from '../types';
import { filterRuns } from '../lib/metrics';
import { formatDurationMS } from '../lib/format';
import { ScenarioTypePill, VerdictBadge } from '../components/StatusBadge';

export interface RunsFilters {
  query: string;
  verdict: string;
  scenarioType: string;
}

export function RunsPage({
  runs,
  filters,
  onChangeFilters,
  onSelectRun,
}: {
  runs: RunReport[];
  filters: RunsFilters;
  onChangeFilters: (next: RunsFilters) => void;
  onSelectRun: (runId: string) => void;
}) {
  const { query, verdict, scenarioType } = filters;

  const filtered = useMemo(
    () => filterRuns(runs, query, verdict, scenarioType),
    [runs, query, verdict, scenarioType],
  );

  return (
    <div className="space-y-4">
      <div>
        <h1 className="text-xl font-semibold tracking-tight text-[#F1F5F9]">Test runs</h1>
        <p className="mt-1 text-sm text-[#94A3B8]">
          Select any run to inspect its monotonic event timeline, invariants, requests, and replay command.
        </p>
      </div>

      {/* Filters */}
      <div className="flex flex-wrap items-center gap-2 rounded-xl border border-[#293548] bg-[#182235] p-3">
        <div className="relative min-w-[220px] flex-1">
          <Search className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-[#64748B]" />
          <input
            type="search"
            aria-label="Search test runs"
            value={query}
            onChange={(e) => onChangeFilters({ ...filters, query: e.target.value })}
            placeholder="Search scenario, image, or run ID…"
            className="w-full rounded-lg border border-[#293548] bg-[#0B1020] py-1.5 pr-3 pl-8 text-xs text-[#F1F5F9] placeholder:text-[#64748B]"
          />
        </div>

        <select
          aria-label="Filter by verdict"
          value={verdict}
          onChange={(e) => onChangeFilters({ ...filters, verdict: e.target.value })}
          className="rounded-lg border border-[#293548] bg-[#0B1020] px-2.5 py-1.5 text-xs text-[#F1F5F9]"
        >
          <option value="ALL">All verdicts</option>
          <option value="PASS">PASS</option>
          <option value="FAIL">FAIL</option>
          <option value="INCONCLUSIVE">INCONCLUSIVE</option>
          <option value="ERROR">ERROR</option>
          <option value="SKIPPED">SKIPPED</option>
        </select>

        <select
          aria-label="Filter by scenario type"
          value={scenarioType}
          onChange={(e) => onChangeFilters({ ...filters, scenarioType: e.target.value })}
          className="rounded-lg border border-[#293548] bg-[#0B1020] px-2.5 py-1.5 text-xs text-[#F1F5F9]"
        >
          <option value="ALL">All types</option>
          <option value="smoke">smoke</option>
          <option value="crash">crash</option>
          <option value="duplicate">duplicate</option>
          <option value="deploy">deploy</option>
        </select>

        <span className="ml-auto font-mono text-xs text-[#94A3B8]">
          {filtered.length} / {runs.length}
        </span>
      </div>

      {/* Table */}
      <div className="overflow-x-auto rounded-xl border border-[#293548] bg-[#182235]">
        <table className="w-full text-left text-sm">
          <thead className="border-b border-[#293548] bg-[#111827] text-xs font-medium text-[#94A3B8]">
            <tr>
              <th className="px-4 py-3">Verdict</th>
              <th className="px-4 py-3">Scenario</th>
              <th className="px-4 py-3">Type</th>
              <th className="px-4 py-3">Target image</th>
              <th className="px-4 py-3">Invariants</th>
              <th className="px-4 py-3">Events</th>
              <th className="px-4 py-3 text-right">Duration</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-[#293548]">
            {filtered.length === 0 ? (
              <tr>
                <td colSpan={7} className="px-4 py-10 text-center text-sm text-[#94A3B8]">
                  No runs match the current filters.
                </td>
              </tr>
            ) : (
              filtered.map((r) => {
                const failedInv = r.invariants.filter((i) => i.verdict === 'FAIL').length;
                return (
                  <tr
                    key={r.run_id}
                    onClick={() => onSelectRun(r.run_id)}
                    className="cursor-pointer transition hover:bg-[#1e2a42]"
                  >
                    <td className="px-4 py-3 whitespace-nowrap">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <VerdictBadge verdict={r.verdict} />
                        {r.live_status && (
                          <span className="rounded border border-[#293548] bg-[#0B1020] px-1.5 py-0.5 font-mono text-[10px] uppercase text-[#94A3B8]">
                            {r.live_status}
                          </span>
                        )}
                      </div>
                    </td>
                    <td className="min-w-[180px] px-4 py-3">
                      <button
                        type="button"
                        onClick={(e) => {
                          e.stopPropagation();
                          onSelectRun(r.run_id);
                        }}
                        className="text-left font-medium text-[#F1F5F9] hover:text-[#60A5FA]"
                      >
                        {r.scenario}
                      </button>
                      <div className="font-mono text-[11px] text-[#64748B]">{r.run_id}</div>
                    </td>
                    <td className="px-4 py-3 whitespace-nowrap">
                      <ScenarioTypePill type={r.scenario_type} />
                    </td>
                    <td className="px-4 py-3 font-mono text-xs text-[#CBD5E1]">{r.app_image}</td>
                    <td className="px-4 py-3 font-mono text-xs">
                      {r.invariants.length === 0 ? (
                        <span className="text-[#94A3B8]">
                          {r.live_status === 'queued' || r.live_status === 'running'
                            ? 'Pending'
                            : '—'}
                        </span>
                      ) : failedInv > 0 ? (
                        <span className="text-[#EF4444]">
                          {failedInv}/{r.invariants.length} failed
                        </span>
                      ) : (
                        <span className="text-[#22C55E]">
                          {r.invariants.length}/{r.invariants.length} pass
                        </span>
                      )}
                    </td>
                    <td className="px-4 py-3 font-mono text-xs text-[#94A3B8]">
                      {r.events.length}
                    </td>
                    <td className="px-4 py-3 text-right font-mono text-xs text-[#94A3B8]">
                      {formatDurationMS(r.duration_ms)}
                    </td>
                  </tr>
                );
              })
            )}
          </tbody>
        </table>
      </div>
    </div>
  );
}
