import { Server } from 'lucide-react';
import type { DataMode, WorkerRecord } from '../types';
import { formatTimestamp } from '../lib/format';
import { WorkerStatusBadge } from '../components/StatusBadge';

export function WorkersPage({
  mode,
  workers,
}: {
  mode: DataMode;
  workers: WorkerRecord[];
}) {
  return (
    <div className="space-y-4">
      <div>
        <h1 className="text-xl font-semibold tracking-tight text-[#F1F5F9]">Workers</h1>
        <p className="mt-1 text-sm text-[#94A3B8]">
          Live sandbox worker leases, heartbeats, and execution counters from PostgreSQL.
        </p>
      </div>

      {mode === 'snapshot' ? (
        <div className="rounded-xl border border-[#293548] bg-[#182235] p-10 text-center">
          <Server className="mx-auto h-8 w-8 text-[#64748B]" />
          <h2 className="mt-3 text-base font-semibold text-[#F1F5F9]">
            Live worker telemetry unavailable in Static CI Snapshot mode
          </h2>
          <p className="mx-auto mt-1 max-w-lg text-sm text-[#94A3B8]">
            Static snapshots contain real CI-captured test runs only (no fabricated worker rows). Switch to Live API mode in Settings to monitor registered workers.
          </p>
        </div>
      ) : (
        <div className="overflow-x-auto rounded-xl border border-[#293548] bg-[#182235]">
          <table className="w-full text-left text-xs">
            <thead className="border-b border-[#293548] bg-[#111827] text-[#94A3B8]">
              <tr>
                <th className="px-4 py-3">Worker ID</th>
                <th className="px-4 py-3">Status</th>
                <th className="px-4 py-3">Version</th>
                <th className="px-4 py-3">Last Heartbeat</th>
                <th className="px-4 py-3">Completed</th>
                <th className="px-4 py-3">Failed</th>
                <th className="px-4 py-3">Current Job</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[#293548] font-mono">
              {workers.length === 0 ? (
                <tr>
                  <td colSpan={7} className="px-4 py-8 text-center font-sans text-[#94A3B8]">
                    No workers currently registered.
                  </td>
                </tr>
              ) : (
                workers.map((w) => (
                  <tr key={w.id}>
                    <td className="px-4 py-3 text-[#F1F5F9]">{w.id}</td>
                    <td className="px-4 py-3">
                      <WorkerStatusBadge status={w.status} />
                    </td>
                    <td className="px-4 py-3 text-[#94A3B8]">{w.version || '—'}</td>
                    <td className="px-4 py-3 text-[#CBD5E1]">
                      {formatTimestamp(w.last_heartbeat)}
                    </td>
                    <td className="px-4 py-3 text-[#22C55E]">{w.completed_jobs}</td>
                    <td className="px-4 py-3 text-[#EF4444]">{w.failed_jobs}</td>
                    <td className="px-4 py-3 text-[#94A3B8]">{w.current_job_id || '—'}</td>
                  </tr>
                ))
              )}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}
