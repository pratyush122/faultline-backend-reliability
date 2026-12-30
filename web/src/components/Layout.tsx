import { useEffect, useRef, useState, type ReactNode } from 'react';
import {
  Activity,
  FolderGit2,
  GitCompareArrows,
  LayoutDashboard,
  ListChecks,
  Menu,
  RefreshCw,
  Server,
  Settings,
  ShieldAlert,
  ShieldCheck,
  X,
} from 'lucide-react';
import type { DataMode } from '../types';
import { modeLabel } from '../api/client';

export type NavPage =
  | 'overview'
  | 'runs'
  | 'compare'
  | 'invariants'
  | 'projects'
  | 'workers'
  | 'settings';

interface LayoutProps {
  activePage: NavPage;
  onNavigate: (page: NavPage) => void;
  mode: DataMode;
  snapshotGeneratedAt?: string;
  onRefresh?: () => void;
  loading?: boolean;
  children: ReactNode;
}

const NAV_ITEMS: Array<{ id: NavPage; label: string; icon: typeof LayoutDashboard }> = [
  { id: 'overview', label: 'Overview', icon: LayoutDashboard },
  { id: 'runs', label: 'Test Runs', icon: ListChecks },
  { id: 'compare', label: 'Compare', icon: GitCompareArrows },
  { id: 'invariants', label: 'Invariants', icon: ShieldCheck },
  { id: 'projects', label: 'Projects', icon: FolderGit2 },
  { id: 'workers', label: 'Workers', icon: Server },
  { id: 'settings', label: 'Settings', icon: Settings },
];

export function Layout({
  activePage,
  onNavigate,
  mode,
  snapshotGeneratedAt,
  onRefresh,
  loading,
  children,
}: LayoutProps) {
  const [mobileOpen, setMobileOpen] = useState(false);
  const openBtnRef = useRef<HTMLButtonElement | null>(null);
  const closeBtnRef = useRef<HTMLButtonElement | null>(null);
  const wasOpenRef = useRef(false);
  const restoreFocusRef = useRef(true);

  const closeMobileDrawer = (restoreFocus = true) => {
    restoreFocusRef.current = restoreFocus;
    setMobileOpen(false);
  };

  useEffect(() => {
    if (mobileOpen) {
      wasOpenRef.current = true;
      restoreFocusRef.current = true;
      closeBtnRef.current?.focus();
      const onKeyDown = (e: KeyboardEvent) => {
        if (e.key === 'Escape') closeMobileDrawer(true);
      };
      window.addEventListener('keydown', onKeyDown);
      return () => window.removeEventListener('keydown', onKeyDown);
    }
    if (wasOpenRef.current) {
      wasOpenRef.current = false;
      if (restoreFocusRef.current) {
        openBtnRef.current?.focus();
      }
    }
  }, [mobileOpen]);

  const renderNav = (isMobile: boolean) => (
    <div className="flex h-full flex-col">
      <div className="flex items-center gap-2.5 border-b border-[#293548] px-5 py-4">
        <div className="flex h-8 w-8 items-center justify-center rounded-lg bg-[#3B82F6]/15 text-[#3B82F6] ring-1 ring-[#3B82F6]/30">
          <ShieldAlert className="h-4.5 w-4.5" />
        </div>
        <div className="min-w-0">
          <div className="text-sm font-semibold tracking-tight text-[#F1F5F9]">Faultline</div>
          <div className="text-[11px] text-[#94A3B8]">Reliability Platform</div>
        </div>
        <button
          ref={isMobile ? closeBtnRef : undefined}
          type="button"
          className="ml-auto rounded p-1 text-[#94A3B8] hover:text-white lg:hidden"
          onClick={() => closeMobileDrawer(true)}
          aria-label="Close navigation"
        >
          <X className="h-5 w-5" />
        </button>
      </div>

      <nav className="flex-1 space-y-1 p-3" aria-label="Main navigation">
        {NAV_ITEMS.map(({ id, label, icon: Icon }) => {
          const active = activePage === id;
          return (
            <button
              key={id}
              type="button"
              onClick={() => {
                onNavigate(id);
                if (isMobile) closeMobileDrawer(false);
              }}
              aria-current={active ? 'page' : undefined}
              className={`flex w-full items-center gap-2.5 rounded-lg px-3 py-2 text-left text-sm font-medium transition-colors ${
                active
                  ? 'bg-[#3B82F6]/15 text-[#60A5FA] ring-1 ring-[#3B82F6]/30'
                  : 'text-[#94A3B8] hover:bg-[#182235] hover:text-[#F1F5F9]'
              }`}
            >
              <Icon className="h-4 w-4 shrink-0" />
              <span>{label}</span>
            </button>
          );
        })}
      </nav>

      <div className="border-t border-[#293548] p-4 text-[11px] text-[#94A3B8]">
        <div className="flex items-center gap-2">
          <Activity
            className={`h-3.5 w-3.5 ${mode === 'live' ? 'text-[#22C55E]' : 'text-[#3B82F6]'}`}
          />
          <span className="font-medium text-[#CBD5E1]">{modeLabel(mode)}</span>
        </div>
        <p className="mt-1.5 leading-relaxed">
          {mode === 'live'
            ? 'Connected to live control-plane REST API.'
            : 'Loaded from real CI-captured GitHub Actions traces. Zero mock data.'}
        </p>
        {mode === 'snapshot' && snapshotGeneratedAt && (
          <p className="mt-1 font-mono text-[10px] text-[#94A3B8]">
            Snapshot: {snapshotGeneratedAt.slice(0, 10)}
          </p>
        )}
      </div>
    </div>
  );

  return (
    <div className="flex min-h-screen bg-[#0B1020] text-[#F1F5F9]">
      {/* Desktop sidebar */}
      <aside className="hidden w-60 shrink-0 border-r border-[#293548] bg-[#111827] lg:sticky lg:top-0 lg:block lg:h-screen">
        {renderNav(false)}
      </aside>

      {/* Mobile drawer */}
      {mobileOpen && (
        <div
          className="fixed inset-0 z-50 flex lg:hidden"
          role="dialog"
          aria-modal="true"
          aria-label="Navigation menu"
        >
          <div
            className="fixed inset-0 bg-black/60"
            onClick={() => closeMobileDrawer(true)}
            aria-hidden="true"
          />
          <aside className="relative z-10 w-64 border-r border-[#293548] bg-[#111827]">
            {renderNav(true)}
          </aside>
        </div>
      )}

      {/* Main area */}
      <div className="flex min-w-0 flex-1 flex-col">
        <header className="sticky top-0 z-20 flex h-14 items-center justify-between border-b border-[#293548] bg-[#0B1020]/90 px-4 backdrop-blur lg:px-6">
          <div className="flex items-center gap-3">
            <button
              ref={openBtnRef}
              type="button"
              onClick={() => setMobileOpen(true)}
              className="rounded-lg border border-[#293548] bg-[#182235] p-1.5 text-[#CBD5E1] hover:text-white lg:hidden"
              aria-label="Open navigation"
            >
              <Menu className="h-4 w-4" />
            </button>
            <span
              className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-[11px] font-medium ${
                mode === 'live'
                  ? 'border-[#22C55E]/30 bg-[#22C55E]/10 text-[#22C55E]'
                  : 'border-[#3B82F6]/30 bg-[#3B82F6]/10 text-[#60A5FA]'
              }`}
            >
              <span
                className={`h-1.5 w-1.5 rounded-full ${mode === 'live' ? 'bg-[#22C55E]' : 'bg-[#3B82F6]'}`}
              />
              {modeLabel(mode)}
            </span>
          </div>

          <div className="flex items-center gap-2">
            {onRefresh && (
              <button
                type="button"
                onClick={onRefresh}
                disabled={loading}
                className="inline-flex items-center gap-1.5 rounded-lg border border-[#293548] bg-[#182235] px-3 py-1.5 text-xs font-medium text-[#CBD5E1] transition hover:bg-[#1e2a42] hover:text-white disabled:opacity-50"
              >
                <RefreshCw className={`h-3.5 w-3.5 ${loading ? 'animate-spin' : ''}`} />
                Refresh
              </button>
            )}
          </div>
        </header>

        <main className="mx-auto w-full max-w-[1440px] flex-1 p-4 lg:p-6">{children}</main>
      </div>
    </div>
  );
}
