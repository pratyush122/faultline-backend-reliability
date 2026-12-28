import { useEffect, useState } from 'react';
import { Check, CheckCircle2, Info, ShieldCheck, Sparkles, XCircle } from 'lucide-react';
import type { DataMode, InvariantDefinition, LiveConnectionConfig, ProjectSummary } from '../types';
import {
  loadProjectInvariants,
  reviewLiveInvariant,
  suggestDemoSchemaInvariants,
} from '../api/client';

interface InvariantsPageProps {
  mode: DataMode;
  conn: LiveConnectionConfig;
  projects: ProjectSummary[];
}

// Derived directly from demo/checkout/migrations/001_init.sql (pending human review).
const DEMO_SCHEMA_CANDIDATES: InvariantDefinition[] = [
  {
    id: 'demo-inv-stock',
    project_id: 'checkout-demo',
    name: 'inventory_stock_non_negative',
    description: 'Ensure inventory.stock never becomes negative.',
    category: 'inventory',
    query_sql: 'SELECT COUNT(*) FROM "inventory" WHERE "stock" < 0',
    expected_operator: 'eq_zero',
    source: 'schema_heuristic',
    status: 'pending_review',
    rationale: 'Numeric stock columns should stay non-negative after concurrent failures and retries.',
    schema_fingerprint: 'demo-checkout-001_init.sql',
    created_by: 'schema-inspector',
  },
  {
    id: 'demo-inv-orders-idem',
    project_id: 'checkout-demo',
    name: 'orders_unique_idempotency_key',
    description: 'Detect duplicate non-null idempotency_key values in orders.',
    category: 'order',
    query_sql:
      'SELECT COUNT(*) FROM (SELECT "idempotency_key" FROM "orders" WHERE "idempotency_key" IS NOT NULL GROUP BY "idempotency_key" HAVING COUNT(*) > 1) dup',
    expected_operator: 'eq_zero',
    source: 'schema_heuristic',
    status: 'pending_review',
    rationale: 'orders.idempotency_key intentionally lacks a UNIQUE constraint so buggy variants can reproduce duplicates.',
    schema_fingerprint: 'demo-checkout-001_init.sql',
    created_by: 'schema-inspector',
  },
  {
    id: 'demo-inv-completed-order',
    project_id: 'checkout-demo',
    name: 'checkout_requests_completed_has_order',
    description: 'Ensure completed checkout_requests rows always reference an order_id.',
    category: 'order',
    query_sql:
      'SELECT COUNT(*) FROM "checkout_requests" WHERE status IN (\'ORDER_COMPLETED\', \'COMPLETED\') AND order_id IS NULL',
    expected_operator: 'eq_zero',
    source: 'schema_heuristic',
    status: 'pending_review',
    rationale: 'Durable state machines in completed states must point to the persisted order record.',
    schema_fingerprint: 'demo-checkout-001_init.sql',
    created_by: 'schema-inspector',
  },
  {
    id: 'demo-inv-confirmed-charge',
    project_id: 'checkout-demo',
    name: 'checkout_requests_confirmed_has_charge',
    description: 'Ensure confirmed/completed checkout_requests rows carry a charge_id.',
    category: 'payment',
    query_sql:
      'SELECT COUNT(*) FROM "checkout_requests" WHERE status IN (\'PAYMENT_CONFIRMED\', \'ORDER_COMPLETED\', \'COMPLETED\') AND charge_id IS NULL',
    expected_operator: 'eq_zero',
    source: 'schema_heuristic',
    status: 'pending_review',
    rationale: 'Confirmed or completed records without a charge reference indicate broken state transitions.',
    schema_fingerprint: 'demo-checkout-001_init.sql',
    created_by: 'schema-inspector',
  },
  {
    id: 'demo-inv-orphan-order',
    project_id: 'checkout-demo',
    name: 'checkout_requests_no_orphan_order_id',
    description: 'Ensure every non-null checkout_requests.order_id points to an existing orders row.',
    category: 'order',
    query_sql:
      'SELECT COUNT(*) FROM "checkout_requests" cr LEFT JOIN "orders" o ON o."id" = cr."order_id" WHERE cr."order_id" IS NOT NULL AND o."id" IS NULL',
    expected_operator: 'eq_zero',
    source: 'schema_heuristic',
    status: 'pending_review',
    rationale: 'Missing foreign-key enforcement can leave durable state rows pointing to missing orders.',
    schema_fingerprint: 'demo-checkout-001_init.sql',
    created_by: 'schema-inspector',
  },
];

function statusBadge(status: InvariantDefinition['status']) {
  if (status === 'approved') {
    return 'border-[#22C55E]/30 bg-[#22C55E]/10 text-[#22C55E]';
  }
  if (status === 'rejected') {
    return 'border-[#EF4444]/30 bg-[#EF4444]/10 text-[#EF4444]';
  }
  return 'border-[#F59E0B]/30 bg-[#F59E0B]/10 text-[#F59E0B]';
}

export function InvariantsPage({ mode, conn, projects }: InvariantsPageProps) {
  const [selectedProjectId, setSelectedProjectId] = useState<string>(projects[0]?.id ?? '');
  const [items, setItems] = useState<InvariantDefinition[]>(
    mode === 'snapshot' ? DEMO_SCHEMA_CANDIDATES : [],
  );
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (mode !== 'live') {
      setItems(DEMO_SCHEMA_CANDIDATES);
      return;
    }
    const targetId = selectedProjectId || projects[0]?.id || '';
    if (!targetId) {
      setItems([]);
      return;
    }
    if (selectedProjectId !== targetId) setSelectedProjectId(targetId);
    const ac = new AbortController();
    loadProjectInvariants(conn, targetId, ac.signal)
      .then((list) => {
        if (!ac.signal.aborted) setItems(list);
      })
      .catch((err) => {
        if (!ac.signal.aborted) setError(err instanceof Error ? err.message : 'Failed to load invariants.');
      });
    return () => ac.abort();
  }, [mode, conn, projects, selectedProjectId]);

  async function handleSuggest() {
    if (!selectedProjectId) return;
    setBusy(true);
    setError(null);
    try {
      await suggestDemoSchemaInvariants(conn, selectedProjectId, false);
      const list = await loadProjectInvariants(conn, selectedProjectId);
      setItems(list);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Suggestion request failed.');
    } finally {
      setBusy(false);
    }
  }

  async function handleReview(id: string, approve: boolean) {
    setBusy(true);
    setError(null);
    try {
      const updated = await reviewLiveInvariant(
        conn,
        id,
        approve,
        approve ? 'Approved after read-only SQL review' : 'Rejected during review',
      );
      setItems((prev) => prev.map((x) => (x.id === id ? updated : x)));
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Review request failed.');
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="flex items-center gap-2 text-xl font-semibold tracking-tight text-[#F1F5F9]">
            <ShieldCheck className="h-5 w-5 text-[#3B82F6]" />
            Schema Invariant Review
          </h1>
          <p className="mt-1 text-sm text-[#94A3B8]">
            Suggested SQL invariants are strictly validated as single-statement read-only queries and always require explicit human approval before execution.
          </p>
        </div>

        {mode === 'live' && projects.length > 0 && (
          <div className="flex flex-wrap items-center gap-2">
            <select
              aria-label="Select project"
              value={selectedProjectId}
              onChange={(e) => setSelectedProjectId(e.target.value)}
              className="rounded-lg border border-[#293548] bg-[#182235] px-3 py-1.5 text-xs text-[#F1F5F9]"
            >
              {projects.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name}
                </option>
              ))}
            </select>
            <button
              type="button"
              disabled={busy}
              onClick={() => void handleSuggest()}
              className="inline-flex items-center gap-1.5 rounded-lg bg-[#3B82F6] px-3 py-1.5 text-xs font-medium text-white hover:bg-[#2563EB] disabled:opacity-50"
            >
              <Sparkles className="h-3.5 w-3.5" />
              Suggest from schema
            </button>
          </div>
        )}
      </div>

      {mode === 'snapshot' && (
        <div className="flex items-start gap-2.5 rounded-xl border border-[#3B82F6]/30 bg-[#3B82F6]/10 px-4 py-3 text-xs text-[#CBD5E1]">
          <Info className="mt-0.5 h-4 w-4 shrink-0 text-[#60A5FA]" />
          <span>
            Showing real candidate checks derived from{' '}
            <code className="font-mono text-[#F1F5F9]">demo/checkout/migrations/001_init.sql</code>.
            Every rule stays <code className="font-mono text-[#F59E0B]">pending_review</code> in Static CI Snapshot mode — connect to a live API with operator/admin credentials to approve or reject rules.
          </span>
        </div>
      )}

      {error && (
        <div role="alert" className="rounded-xl border border-[#EF4444]/40 bg-[#EF4444]/10 px-4 py-3 text-xs text-[#FCA5A5]">
          {error}
        </div>
      )}

      <div className="space-y-3">
        {items.map((inv) => (
          <div key={inv.id} className="rounded-xl border border-[#293548] bg-[#182235] p-4">
            <div className="flex flex-wrap items-start justify-between gap-2">
              <div>
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-mono text-sm font-semibold text-[#F1F5F9]">{inv.name}</span>
                  <span className={`rounded-full border px-2 py-0.5 text-[10px] font-medium uppercase ${statusBadge(inv.status)}`}>
                    {inv.status.replace('_', ' ')}
                  </span>
                  <span className="rounded-full border border-[#293548] bg-[#0B1020] px-2 py-0.5 text-[10px] text-[#94A3B8]">
                    {inv.category}
                  </span>
                  <span className="rounded-full border border-[#293548] bg-[#0B1020] px-2 py-0.5 text-[10px] text-[#94A3B8]">
                    {inv.source}
                  </span>
                </div>
                <p className="mt-1 text-xs text-[#CBD5E1]">{inv.description}</p>
              </div>

              {mode === 'live' && inv.status === 'pending_review' && (
                <div className="flex items-center gap-2">
                  <button
                    type="button"
                    disabled={busy}
                    onClick={() => void handleReview(inv.id, true)}
                    className="inline-flex items-center gap-1 rounded-lg border border-[#22C55E]/40 bg-[#22C55E]/15 px-2.5 py-1 text-xs font-medium text-[#22C55E] hover:bg-[#22C55E]/25 disabled:opacity-50"
                  >
                    <Check className="h-3.5 w-3.5" />
                    Approve
                  </button>
                  <button
                    type="button"
                    disabled={busy}
                    onClick={() => void handleReview(inv.id, false)}
                    className="inline-flex items-center gap-1 rounded-lg border border-[#EF4444]/40 bg-[#EF4444]/15 px-2.5 py-1 text-xs font-medium text-[#EF4444] hover:bg-[#EF4444]/25 disabled:opacity-50"
                  >
                    <XCircle className="h-3.5 w-3.5" />
                    Reject
                  </button>
                </div>
              )}
            </div>

            <pre className="mt-3 overflow-x-auto rounded-lg border border-[#293548] bg-[#0B1020] p-3 font-mono text-[11px] text-[#93C5FD]">
              {inv.query_sql}
            </pre>

            <div className="mt-2 flex flex-wrap items-center justify-between gap-2 text-[11px] text-[#94A3B8]">
              <span>{inv.rationale}</span>
              {inv.reviewed_by && (
                <span className="inline-flex items-center gap-1 text-[#CBD5E1]">
                  <CheckCircle2 className="h-3.5 w-3.5 text-[#22C55E]" />
                  Reviewed by {inv.reviewed_by}
                </span>
              )}
            </div>
          </div>
        ))}

        {mode === 'live' && items.length === 0 && (
          <div className="rounded-xl border border-dashed border-[#293548] bg-[#182235]/50 p-8 text-center text-sm text-[#94A3B8]">
            No custom invariants yet. Click <span className="text-[#F1F5F9]">Suggest from schema</span> to propose read-only candidates.
          </div>
        )}
      </div>
    </div>
  );
}
