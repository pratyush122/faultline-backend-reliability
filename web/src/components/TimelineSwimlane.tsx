import { useEffect, useMemo, useState } from 'react';
import { Filter, X, ZoomIn, ZoomOut } from 'lucide-react';
import type { RunEvent } from '../types';
import { formatOffsetMS, formatTimestamp, isFaultEvent } from '../lib/format';

const LANE_ORDER = [
  'driver',
  'payment_proxy',
  'postgres_proxy',
  'fault-engine',
  'deploy',
  'checker',
  'runner',
];

const LANE_COLORS: Record<string, string> = {
  driver: '#3B82F6',
  payment_proxy: '#A855F7',
  postgres_proxy: '#06B6D4',
  'fault-engine': '#EF4444',
  deploy: '#F59E0B',
  checker: '#22C55E',
  runner: '#64748B',
};

const ZOOM_STEPS = [1, 2, 4, 8];

export function TimelineSwimlane({ events }: { events: RunEvent[] }) {
  const [zoomIdx, setZoomIdx] = useState(0);
  const [componentFilter, setComponentFilter] = useState('ALL');
  const [corrFilter, setCorrFilter] = useState('ALL');
  const [eventQuery, setEventQuery] = useState('');
  const [faultsOnly, setFaultsOnly] = useState(false);
  const [selected, setSelected] = useState<RunEvent | null>(null);
  const [focusedSeq, setFocusedSeq] = useState<number | null>(null);

  const zoom = ZOOM_STEPS[zoomIdx];

  const components = useMemo(() => {
    const set = new Set(events.map((e) => e.component));
    return Array.from(set).sort((a, b) => {
      const ia = LANE_ORDER.indexOf(a);
      const ib = LANE_ORDER.indexOf(b);
      return (ia === -1 ? 99 : ia) - (ib === -1 ? 99 : ib) || a.localeCompare(b);
    });
  }, [events]);

  const corrIDs = useMemo(() => {
    const set = new Set<string>();
    for (const e of events) {
      if (e.correlation_id) set.add(e.correlation_id);
    }
    return Array.from(set).sort();
  }, [events]);

  const filtered = useMemo(() => {
    const q = eventQuery.trim().toLowerCase();
    return events.filter((e) => {
      if (componentFilter !== 'ALL' && e.component !== componentFilter) return false;
      if (corrFilter !== 'ALL' && e.correlation_id !== corrFilter) return false;
      if (faultsOnly && !isFaultEvent(e.type, e.component)) return false;
      if (q && !e.type.toLowerCase().includes(q) && !e.component.toLowerCase().includes(q)) {
        return false;
      }
      return true;
    });
  }, [events, componentFilter, corrFilter, eventQuery, faultsOnly]);

  const visibleLanes = useMemo(() => {
    if (componentFilter !== 'ALL') return [componentFilter];
    return components;
  }, [components, componentFilter]);

  useEffect(() => {
    setSelected(null);
    setFocusedSeq(null);
  }, [events]);

  useEffect(() => {
    if (selected && !filtered.some((e) => e.sequence === selected.sequence)) {
      setSelected(null);
    }
  }, [filtered, selected]);

  const maxOffset = useMemo(
    () => events.reduce((max, e) => Math.max(max, Math.max(0, e.offset_ns)), 1_000_000),
    [events],
  );

  const labelWidth = 148;
  const trackBaseWidth = 860;
  const trackWidth = trackBaseWidth * zoom;
  const svgWidth = labelWidth + trackWidth + 40;
  const rowHeight = 64;
  const topPad = 32;
  const svgHeight = topPad + visibleLanes.length * rowHeight + 24;
  const ticks = 6 * zoom;

  const laneData = useMemo(() => {
    const xPos = (offsetNS: number) =>
      labelWidth + 16 + (Math.max(0, offsetNS) / maxOffset) * (trackWidth - 32);

    return visibleLanes.map((lane) => {
      const laneEvents = filtered
        .filter((e) => e.component === lane)
        .slice()
        .sort((a, b) => a.offset_ns - b.offset_ns || a.sequence - b.sequence);
      const dyMap = new Map<number, number>();
      const clusters: RunEvent[][] = [];
      for (const ev of laneEvents) {
        const x = xPos(ev.offset_ns);
        const lastCluster = clusters[clusters.length - 1];
        if (lastCluster && Math.abs(x - xPos(lastCluster[0].offset_ns)) < 14) {
          lastCluster.push(ev);
        } else {
          clusters.push([ev]);
        }
      }
      for (const cluster of clusters) {
        if (cluster.length === 1) {
          dyMap.set(cluster[0].sequence, 0);
        } else {
          const span = Math.min(36, (cluster.length - 1) * 18);
          cluster.forEach((ev, idx) => {
            const dy = -span / 2 + (span * idx) / (cluster.length - 1);
            dyMap.set(ev.sequence, dy);
          });
        }
      }
      return { lane, laneEvents, dyMap };
    });
  }, [filtered, visibleLanes, maxOffset, zoom, trackWidth]);

  if (events.length === 0) {
    return (
      <div className="rounded-xl border border-[#293548] bg-[#182235] p-8 text-center text-sm text-[#94A3B8]">
        No monotonic timeline events recorded for this run.
      </div>
    );
  }

  const xFor = (offsetNS: number) =>
    labelWidth + 16 + (Math.max(0, offsetNS) / maxOffset) * (trackWidth - 32);

  return (
    <div className="space-y-4">
      {/* Controls */}
      <div className="flex flex-wrap items-center gap-2 rounded-xl border border-[#293548] bg-[#182235] p-3">
        <div className="flex items-center gap-1.5 text-xs font-medium text-[#94A3B8]">
          <Filter className="h-3.5 w-3.5" />
          Filters
        </div>

        <select
          aria-label="Filter timeline by component"
          value={componentFilter}
          onChange={(e) => setComponentFilter(e.target.value)}
          className="rounded-lg border border-[#293548] bg-[#0B1020] px-2.5 py-1.5 text-xs text-[#F1F5F9]"
        >
          <option value="ALL">All components</option>
          {components.map((c) => (
            <option key={c} value={c}>
              {c}
            </option>
          ))}
        </select>

        {corrIDs.length > 0 && (
          <select
            aria-label="Filter timeline by correlation ID"
            value={corrFilter}
            onChange={(e) => setCorrFilter(e.target.value)}
            className="max-w-[220px] rounded-lg border border-[#293548] bg-[#0B1020] px-2.5 py-1.5 font-mono text-xs text-[#F1F5F9]"
          >
            <option value="ALL">All correlation IDs</option>
            {corrIDs.map((c) => (
              <option key={c} value={c}>
                {c}
              </option>
            ))}
          </select>
        )}

        <input
          type="search"
          aria-label="Filter timeline event type"
          value={eventQuery}
          onChange={(e) => setEventQuery(e.target.value)}
          placeholder="Search event type…"
          className="w-44 rounded-lg border border-[#293548] bg-[#0B1020] px-2.5 py-1.5 text-xs text-[#F1F5F9] placeholder:text-[#94A3B8]"
        />

        <label className="inline-flex cursor-pointer items-center gap-1.5 rounded-lg border border-[#293548] bg-[#0B1020] px-2.5 py-1.5 text-xs text-[#CBD5E1]">
          <input
            type="checkbox"
            checked={faultsOnly}
            onChange={(e) => setFaultsOnly(e.target.checked)}
            className="accent-[#EF4444]"
          />
          Faults only
        </label>

        <div className="ml-auto flex items-center gap-1.5">
          <button
            type="button"
            aria-label="Zoom out timeline"
            disabled={zoomIdx === 0}
            onClick={() => setZoomIdx((i) => Math.max(0, i - 1))}
            className="rounded-lg border border-[#293548] bg-[#0B1020] p-1.5 text-[#CBD5E1] hover:text-white disabled:opacity-40"
          >
            <ZoomOut className="h-3.5 w-3.5" />
          </button>
          <span className="w-10 text-center font-mono text-xs text-[#CBD5E1]">{zoom}x</span>
          <button
            type="button"
            aria-label="Zoom in timeline"
            disabled={zoomIdx === ZOOM_STEPS.length - 1}
            onClick={() => setZoomIdx((i) => Math.min(ZOOM_STEPS.length - 1, i + 1))}
            className="rounded-lg border border-[#293548] bg-[#0B1020] p-1.5 text-[#CBD5E1] hover:text-white disabled:opacity-40"
          >
            <ZoomIn className="h-3.5 w-3.5" />
          </button>
        </div>
      </div>

      {/* SVG Swimlanes */}
      <div className="overflow-x-auto rounded-xl border border-[#293548] bg-[#0F172A]">
        <svg
          width={svgWidth}
          height={svgHeight}
          role="group"
          aria-label="Monotonic execution timeline swimlanes"
          className="block"
        >
          {/* Vertical time grid ticks */}
          {Array.from({ length: ticks + 1 }).map((_, idx) => {
            const ns = (maxOffset / ticks) * idx;
            const x = xFor(ns);
            return (
              <g key={idx}>
                <line
                  x1={x}
                  y1={topPad - 4}
                  x2={x}
                  y2={svgHeight - 16}
                  stroke="#1E293B"
                  strokeDasharray="3 3"
                />
                <text
                  x={x}
                  y={topPad - 12}
                  textAnchor="middle"
                  fill="#94A3B8"
                  fontSize="10"
                  fontFamily="JetBrains Mono, ui-monospace, monospace"
                >
                  {formatOffsetMS(ns)}ms
                </text>
              </g>
            );
          })}

          {/* Component swimlanes */}
          {laneData.map(({ lane, laneEvents, dyMap }, rowIdx) => {
            const cy = topPad + rowIdx * rowHeight + rowHeight / 2;
            const laneColor = LANE_COLORS[lane] ?? '#94A3B8';

            return (
              <g key={lane}>
                <rect
                  x={0}
                  y={topPad + rowIdx * rowHeight}
                  width={svgWidth}
                  height={rowHeight}
                  fill={rowIdx % 2 === 0 ? 'rgba(24,34,53,0.45)' : 'rgba(15,23,42,0.45)'}
                />
                <line
                  x1={0}
                  y1={topPad + (rowIdx + 1) * rowHeight}
                  x2={svgWidth}
                  y2={topPad + (rowIdx + 1) * rowHeight}
                  stroke="#293548"
                  strokeWidth="1"
                />
                {/* Component label */}
                <circle cx={16} cy={cy} r={4} fill={laneColor} />
                <text
                  x={28}
                  y={cy + 4}
                  fill="#CBD5E1"
                  fontSize="11"
                  fontWeight="500"
                  fontFamily="JetBrains Mono, ui-monospace, monospace"
                >
                  {lane}
                </text>
                {/* Baseline rail */}
                <line
                  x1={labelWidth + 16}
                  y1={cy}
                  x2={svgWidth - 24}
                  y2={cy}
                  stroke="#334155"
                  strokeWidth="1.5"
                />

                {/* Event markers */}
                {laneEvents.map((ev) => {
                  const x = xFor(ev.offset_ns);
                  const ey = cy + (dyMap.get(ev.sequence) ?? 0);
                  const fault = isFaultEvent(ev.type, ev.component);
                  const isSel = selected?.sequence === ev.sequence;
                  const isFocused = focusedSeq === ev.sequence;
                  const fill = fault ? '#EF4444' : laneColor;

                  return (
                    <g
                      key={ev.sequence}
                      className="cursor-pointer outline-none"
                      tabIndex={0}
                      role="button"
                      aria-label={`Event ${ev.sequence} ${ev.component} ${ev.type} at ${formatOffsetMS(ev.offset_ns)}ms`}
                      onFocus={() => setFocusedSeq(ev.sequence)}
                      onBlur={() => setFocusedSeq((s) => (s === ev.sequence ? null : s))}
                      onClick={() => setSelected(ev)}
                      onKeyDown={(e) => {
                        if (e.key === 'Enter' || e.key === ' ') {
                          e.preventDefault();
                          setSelected(ev);
                        }
                      }}
                    >
                      <title>
                        #{ev.sequence} [{ev.component}] {ev.type} ({formatOffsetMS(ev.offset_ns)}ms)
                      </title>
                      {(isSel || isFocused) && (
                        <circle
                          cx={x}
                          cy={ey}
                          r={isFocused ? 13 : 11}
                          fill="none"
                          stroke={isFocused ? '#93C5FD' : '#60A5FA'}
                          strokeWidth="2"
                          strokeDasharray={isFocused && !isSel ? '3 2' : undefined}
                        />
                      )}
                      {fault ? (
                        <polygon
                          points={`${x},${ey - 7} ${x + 7},${ey} ${x},${ey + 7} ${x - 7},${ey}`}
                          fill={fill}
                          stroke="#0B1020"
                          strokeWidth="1.5"
                        />
                      ) : (
                        <circle
                          cx={x}
                          cy={ey}
                          r={5.5}
                          fill={fill}
                          stroke="#0B1020"
                          strokeWidth="1.5"
                        />
                      )}
                    </g>
                  );
                })}
              </g>
            );
          })}
        </svg>
      </div>

      {/* Legend */}
      <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-[#94A3B8]">
        <div className="flex items-center gap-4">
          <span className="inline-flex items-center gap-1.5">
            <span className="h-2.5 w-2.5 rounded-full bg-[#3B82F6]" /> Standard observation
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className="inline-block h-2.5 w-2.5 rotate-45 bg-[#EF4444]" /> Injected fault / shutdown boundary
          </span>
        </div>
        <span className="font-mono">
          Showing {filtered.length} of {events.length} events · Span {formatOffsetMS(maxOffset)} ms
        </span>
      </div>

      {/* Selected Event Inspector */}
      {selected && (
        <div
          data-testid="event-inspector"
          className="rounded-xl border border-[#3B82F6]/40 bg-[#182235] p-4"
        >
          <div className="flex items-start justify-between gap-4">
            <div>
              <div className="flex flex-wrap items-center gap-2">
                <span className="font-mono text-xs text-[#60A5FA]">#{selected.sequence}</span>
                <span className="font-mono text-sm font-semibold text-[#F1F5F9]">
                  {selected.type}
                </span>
                <span className="rounded border border-[#293548] bg-[#0B1020] px-1.5 py-0.5 font-mono text-[11px] text-[#94A3B8]">
                  {selected.component}
                </span>
                {isFaultEvent(selected.type, selected.component) && (
                  <span className="rounded border border-[#EF4444]/40 bg-[#EF4444]/15 px-1.5 py-0.5 text-[10px] font-semibold uppercase text-[#EF4444]">
                    Fault Boundary
                  </span>
                )}
              </div>
              <div className="mt-1 flex flex-wrap gap-4 font-mono text-[11px] text-[#94A3B8]">
                <span>Offset: {formatOffsetMS(selected.offset_ns)} ms</span>
                <span>Time: {formatTimestamp(selected.occurred_at)}</span>
                {selected.correlation_id && <span>Correlation: {selected.correlation_id}</span>}
                {selected.parent_event_id ? <span>Parent: #{selected.parent_event_id}</span> : null}
              </div>
            </div>
            <button
              type="button"
              onClick={() => setSelected(null)}
              aria-label="Close event inspector"
              className="rounded p-1 text-[#94A3B8] hover:text-white"
            >
              <X className="h-4 w-4" />
            </button>
          </div>
          {selected.payload && (
            <pre className="mt-3 max-h-60 overflow-auto rounded-lg border border-[#293548] bg-[#0B1020] p-3 font-mono text-xs text-[#CBD5E1]">
              {JSON.stringify(selected.payload, null, 2)}
            </pre>
          )}
        </div>
      )}
    </div>
  );
}
