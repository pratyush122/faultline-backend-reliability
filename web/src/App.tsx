import { Suspense, lazy, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { AlertCircle, Loader2 } from 'lucide-react';
import type { DataMode, LiveConnectionConfig, ProjectSummary, RunReport, WorkerRecord } from './types';
import {
  ApiError,
  cancelLiveRun,
  createLiveProject,
  fetchSnapshot,
  loadConnectionConfig,
  loadLiveProjects,
  loadLiveRun,
  loadLiveRuns,
  loadLiveWorkers,
  replayLiveRun,
  saveConnectionConfig,
} from './api/client';
import { deriveProjectsFromRuns } from './lib/metrics';
import { Layout, type NavPage } from './components/Layout';
import { OverviewPage } from './pages/OverviewPage';
import type { RunsFilters } from './pages/RunsPage';

const RunsPage = lazy(() => import('./pages/RunsPage').then((m) => ({ default: m.RunsPage })));
const RunDetailsPage = lazy(() =>
  import('./pages/RunDetailsPage').then((m) => ({ default: m.RunDetailsPage })),
);
const InvariantsPage = lazy(() =>
  import('./pages/InvariantsPage').then((m) => ({ default: m.InvariantsPage })),
);
const ProjectsPage = lazy(() =>
  import('./pages/ProjectsPage').then((m) => ({ default: m.ProjectsPage })),
);
const WorkersPage = lazy(() =>
  import('./pages/WorkersPage').then((m) => ({ default: m.WorkersPage })),
);
const SettingsPage = lazy(() =>
  import('./pages/SettingsPage').then((m) => ({ default: m.SettingsPage })),
);

export function App() {
  const [conn, setConn] = useState<LiveConnectionConfig>(() => loadConnectionConfig());
  const [page, setPage] = useState<NavPage>('overview');
  const [selectedRunId, setSelectedRunId] = useState<string | null>(null);
  const [runsFilters, setRunsFilters] = useState<RunsFilters>({
    query: '',
    verdict: 'ALL',
    scenarioType: 'ALL',
  });

  const [loadedMode, setLoadedMode] = useState<DataMode | null>(null);
  const [runs, setRuns] = useState<RunReport[]>([]);
  const [projects, setProjects] = useState<ProjectSummary[]>([]);
  const [workers, setWorkers] = useState<WorkerRecord[]>([]);
  const [snapshotAt, setSnapshotAt] = useState<string | undefined>(undefined);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const reqSeqRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);
  const loadedModeRef = useRef<DataMode | null>(null);

  const loadData = useCallback(async (cfg: LiveConnectionConfig) => {
    abortRef.current?.abort();
    const controller = new AbortController();
    abortRef.current = controller;
    const seq = ++reqSeqRef.current;

    setLoading(true);
    setError(null);
    if (loadedModeRef.current !== null && loadedModeRef.current !== cfg.mode) {
      loadedModeRef.current = null;
      setLoadedMode(null);
      setRuns([]);
      setProjects([]);
      setWorkers([]);
      setSnapshotAt(undefined);
    }

    try {
      if (cfg.mode === 'snapshot') {
        const snap = await fetchSnapshot(controller.signal);
        if (seq !== reqSeqRef.current) return;
        setRuns(snap.runs);
        setProjects(deriveProjectsFromRuns(snap.runs));
        setWorkers([]);
        setSnapshotAt(snap.generated_at);
        loadedModeRef.current = 'snapshot';
        setLoadedMode('snapshot');
      } else {
        const [liveProjects, liveWorkers] = await Promise.all([
          loadLiveProjects(cfg, controller.signal),
          loadLiveWorkers(cfg, controller.signal),
        ]);
        const projectNames = new Map(liveProjects.map((p) => [p.id, p.name]));
        const liveRuns = await loadLiveRuns(cfg, projectNames, controller.signal);
        if (seq !== reqSeqRef.current) return;
        setRuns(liveRuns);
        setProjects(liveProjects);
        setWorkers(liveWorkers);
        setSnapshotAt(undefined);
        loadedModeRef.current = 'live';
        setLoadedMode('live');
      }
    } catch (err) {
      if (controller.signal.aborted || seq !== reqSeqRef.current) return;
      if (err instanceof ApiError && err.status === 401) {
        setError('Unauthorized (401): provide a valid Faultline API Bearer token in Settings.');
      } else {
        setError(err instanceof Error ? err.message : 'Failed to load Faultline data.');
      }
    } finally {
      if (seq === reqSeqRef.current) {
        setLoading(false);
      }
    }
  }, []);

  useEffect(() => {
    void loadData(conn);
    return () => {
      abortRef.current?.abort();
    };
  }, [conn, loadData]);

  const visibleRuns = loadedMode === conn.mode ? runs : [];
  const visibleProjects = loadedMode === conn.mode ? projects : [];
  const visibleWorkers = loadedMode === conn.mode ? workers : [];

  const [selectedRunDetail, setSelectedRunDetail] = useState<RunReport | null>(null);
  const detailAbortRef = useRef<AbortController | null>(null);

  const selectedRun = useMemo(() => {
    if (!selectedRunId) return null;
    if (selectedRunDetail && selectedRunDetail.run_id === selectedRunId) return selectedRunDetail;
    return visibleRuns.find((r) => r.run_id === selectedRunId) ?? null;
  }, [visibleRuns, selectedRunId, selectedRunDetail]);

  useEffect(() => {
    detailAbortRef.current?.abort();
    if (!selectedRunId || conn.mode !== 'live' || loadedMode !== 'live') {
      setSelectedRunDetail(null);
      return;
    }
    const controller = new AbortController();
    detailAbortRef.current = controller;
    const projectNames = new Map(visibleProjects.map((p) => [p.id, p.name]));
    void loadLiveRun(conn, selectedRunId, projectNames, controller.signal)
      .then((full) => {
        if (!controller.signal.aborted) {
          setSelectedRunDetail(full);
          setRuns((prev) => prev.map((r) => (r.run_id === full.run_id ? full : r)));
        }
      })
      .catch((err) => {
        if (!controller.signal.aborted) {
          setError(err instanceof Error ? err.message : 'Failed to load run details.');
        }
      });
    return () => controller.abort();
  }, [selectedRunId, conn, loadedMode, visibleProjects]);

  function handleNavigate(next: NavPage) {
    setSelectedRunId(null);
    setSelectedRunDetail(null);
    setPage(next);
  }

  function handleSelectRun(runId: string) {
    setSelectedRunId(runId);
    setPage('runs');
  }

  function handleSaveConfig(next: LiveConnectionConfig) {
    saveConnectionConfig(next);
    setSelectedRunId(null);
    setSelectedRunDetail(null);
    setRuns([]);
    setProjects([]);
    setWorkers([]);
    setSnapshotAt(undefined);
    loadedModeRef.current = null;
    setLoadedMode(null);
    setConn(next);
    setPage('overview');
  }

  return (
    <Layout
      activePage={page}
      onNavigate={handleNavigate}
      mode={conn.mode}
      snapshotGeneratedAt={loadedMode === 'snapshot' ? snapshotAt : undefined}
      onRefresh={() => void loadData(conn)}
      loading={loading}
    >
      {error && page !== 'settings' && (
        <div
          role="alert"
          className="mb-4 flex items-center justify-between gap-3 rounded-xl border border-[#EF4444]/40 bg-[#EF4444]/10 px-4 py-3 text-sm text-[#FCA5A5]"
        >
          <div className="flex items-center gap-2">
            <AlertCircle className="h-4 w-4 shrink-0" />
            <span>{error}</span>
          </div>
          <button
            type="button"
            onClick={() => handleNavigate('settings')}
            className="rounded-lg border border-[#EF4444]/40 px-2.5 py-1 text-xs font-medium text-white hover:bg-[#EF4444]/20"
          >
            Open Settings
          </button>
        </div>
      )}

      {loading && visibleRuns.length === 0 && page !== 'settings' ? (
        <div className="flex h-64 items-center justify-center gap-2 text-sm text-[#94A3B8]">
          <Loader2 className="h-5 w-5 animate-spin text-[#3B82F6]" />
          Loading Faultline data…
        </div>
      ) : (
        <Suspense
          fallback={
            <div className="flex h-64 items-center justify-center gap-2 text-sm text-[#94A3B8]">
              <Loader2 className="h-5 w-5 animate-spin text-[#3B82F6]" />
              Loading view…
            </div>
          }
        >
          {selectedRun ? (
            <RunDetailsPage
              run={selectedRun}
              mode={conn.mode}
              onBack={() => setSelectedRunId(null)}
              onCancelLive={
                conn.mode === 'live'
                  ? async (id) => {
                      await cancelLiveRun(conn, id);
                      await loadData(conn);
                    }
                  : undefined
              }
              onReplayLive={
                conn.mode === 'live'
                  ? async (id) => {
                      await replayLiveRun(conn, id);
                      await loadData(conn);
                    }
                  : undefined
              }
            />
          ) : page === 'overview' ? (
            <OverviewPage
              runs={visibleRuns}
              onSelectRun={handleSelectRun}
              onViewAllRuns={() => handleNavigate('runs')}
            />
          ) : page === 'runs' ? (
            <RunsPage
              runs={visibleRuns}
              filters={runsFilters}
              onChangeFilters={setRunsFilters}
              onSelectRun={handleSelectRun}
            />
          ) : page === 'invariants' ? (
            <InvariantsPage mode={conn.mode} conn={conn} projects={visibleProjects} />
          ) : page === 'projects' ? (
            <ProjectsPage
              mode={conn.mode}
              projects={visibleProjects}
              onCreateProject={
                conn.mode === 'live'
                  ? async (payload) => {
                      await createLiveProject(conn, payload);
                      await loadData(conn);
                    }
                  : undefined
              }
            />
          ) : page === 'workers' ? (
            <WorkersPage mode={conn.mode} workers={visibleWorkers} />
          ) : (
            <SettingsPage config={conn} onSave={handleSaveConfig} />
          )}
        </Suspense>
      )}
    </Layout>
  );
}
