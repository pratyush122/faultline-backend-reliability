import type { Verdict, WorkerStatus } from '../types';

const VERDICT_STYLE: Record<Verdict, string> = {
  PASS: 'bg-[#22C55E]/15 text-[#22C55E] border-[#22C55E]/30',
  FAIL: 'bg-[#EF4444]/15 text-[#EF4444] border-[#EF4444]/30',
  ERROR: 'bg-[#F59E0B]/15 text-[#F59E0B] border-[#F59E0B]/30',
  INCONCLUSIVE: 'bg-[#94A3B8]/15 text-[#CBD5E1] border-[#94A3B8]/30',
  SKIPPED: 'bg-[#64748B]/15 text-[#94A3B8] border-[#64748B]/30',
};

export function VerdictBadge({ verdict }: { verdict: Verdict }) {
  return (
    <span
      className={`inline-flex items-center rounded-md border px-2 py-0.5 text-[11px] font-semibold tracking-wide ${VERDICT_STYLE[verdict] ?? VERDICT_STYLE.INCONCLUSIVE}`}
    >
      {verdict}
    </span>
  );
}

const WORKER_STYLE: Record<WorkerStatus, string> = {
  ONLINE: 'bg-[#22C55E]/15 text-[#22C55E] border-[#22C55E]/30',
  BUSY: 'bg-[#3B82F6]/15 text-[#60A5FA] border-[#3B82F6]/30',
  DRAINING: 'bg-[#F59E0B]/15 text-[#F59E0B] border-[#F59E0B]/30',
  OFFLINE: 'bg-[#64748B]/15 text-[#94A3B8] border-[#64748B]/30',
  UNHEALTHY: 'bg-[#EF4444]/15 text-[#EF4444] border-[#EF4444]/30',
};

export function WorkerStatusBadge({ status }: { status: WorkerStatus }) {
  return (
    <span
      className={`inline-flex items-center rounded-md border px-2 py-0.5 text-[11px] font-semibold tracking-wide ${WORKER_STYLE[status] ?? WORKER_STYLE.OFFLINE}`}
    >
      {status}
    </span>
  );
}

export function ScenarioTypePill({ type }: { type: string }) {
  return (
    <span className="inline-flex items-center rounded-md border border-[#293548] bg-[#0B1020] px-2 py-0.5 font-mono text-[11px] text-[#94A3B8]">
      {type}
    </span>
  );
}
