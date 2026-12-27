import { useState, type FormEvent } from 'react';
import { FolderGit2, Plus } from 'lucide-react';
import type { DataMode, ProjectSummary } from '../types';

interface ProjectsPageProps {
  mode: DataMode;
  projects: ProjectSummary[];
  onCreateProject?: (payload: {
    name: string;
    repository_url: string;
    default_branch: string;
  }) => Promise<void>;
}

export function ProjectsPage({ mode, projects, onCreateProject }: ProjectsPageProps) {
  const [name, setName] = useState('');
  const [repoURL, setRepoURL] = useState('');
  const [branch, setBranch] = useState('main');
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null);
  const [busy, setBusy] = useState(false);

  async function handleSubmit(e: FormEvent) {
    e.preventDefault();
    if (!onCreateProject) return;
    setBusy(true);
    setMsg(null);
    try {
      await onCreateProject({ name, repository_url: repoURL, default_branch: branch });
      setName('');
      setRepoURL('');
      setMsg({ ok: true, text: 'Project created.' });
    } catch (err) {
      setMsg({ ok: false, text: err instanceof Error ? err.message : 'Failed to create project.' });
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="space-y-5">
      <div>
        <h1 className="text-xl font-semibold tracking-tight text-[#F1F5F9]">Projects</h1>
        <p className="mt-1 text-sm text-[#94A3B8]">
          {mode === 'live'
            ? 'Projects managed by the connected Faultline control-plane API.'
            : 'Summary derived from the real CI-captured snapshot bundle.'}
        </p>
      </div>

      {mode === 'live' && onCreateProject && (
        <form
          onSubmit={handleSubmit}
          className="flex flex-wrap items-end gap-3 rounded-xl border border-[#293548] bg-[#182235] p-4"
        >
          <div>
            <label htmlFor="project-slug-name" className="block text-[11px] font-medium text-[#94A3B8]">
              Slug name
            </label>
            <input
              id="project-slug-name"
              required
              pattern="[a-z0-9][a-z0-9-]{1,62}"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="checkout-service"
              className="mt-1 rounded-lg border border-[#293548] bg-[#0B1020] px-3 py-1.5 font-mono text-xs text-[#F1F5F9]"
            />
          </div>
          <div className="min-w-[220px] flex-1">
            <label htmlFor="project-repo-url" className="block text-[11px] font-medium text-[#94A3B8]">
              Repository URL
            </label>
            <input
              id="project-repo-url"
              type="url"
              value={repoURL}
              onChange={(e) => setRepoURL(e.target.value)}
              placeholder="https://github.com/org/repo"
              className="mt-1 w-full rounded-lg border border-[#293548] bg-[#0B1020] px-3 py-1.5 text-xs text-[#F1F5F9]"
            />
          </div>
          <div>
            <label htmlFor="project-branch" className="block text-[11px] font-medium text-[#94A3B8]">
              Branch
            </label>
            <input
              id="project-branch"
              value={branch}
              onChange={(e) => setBranch(e.target.value)}
              className="mt-1 w-28 rounded-lg border border-[#293548] bg-[#0B1020] px-3 py-1.5 font-mono text-xs text-[#F1F5F9]"
            />
          </div>
          <button
            type="submit"
            disabled={busy}
            className="inline-flex items-center gap-1.5 rounded-lg bg-[#3B82F6] px-3.5 py-1.5 text-xs font-medium text-white hover:bg-[#2563EB] disabled:opacity-50"
          >
            <Plus className="h-3.5 w-3.5" />
            Create project
          </button>
          {msg && (
            <p
              role={msg.ok ? 'status' : 'alert'}
              className={`w-full text-xs ${msg.ok ? 'text-[#60A5FA]' : 'text-[#EF4444]'}`}
            >
              {msg.text}
            </p>
          )}
        </form>
      )}

      <div className="grid gap-4 md:grid-cols-2">
        {projects.length === 0 ? (
          <div className="rounded-xl border border-[#293548] bg-[#182235] p-8 text-center text-sm text-[#94A3B8] md:col-span-2">
            No projects found.
          </div>
        ) : (
          projects.map((p) => (
            <div
              key={p.id}
              className="rounded-xl border border-[#293548] bg-[#182235] p-5"
            >
              <div className="flex items-start gap-3">
                <div className="rounded-lg bg-[#3B82F6]/15 p-2 text-[#3B82F6]">
                  <FolderGit2 className="h-4 w-4" />
                </div>
                <div className="min-w-0 flex-1">
                  <h2 className="text-base font-semibold text-[#F1F5F9]">{p.name}</h2>
                  <p className="truncate font-mono text-xs text-[#94A3B8]">
                    {p.repository_url || 'No repository URL configured'} · {p.default_branch}
                  </p>
                </div>
              </div>
              {mode === 'snapshot' && (
                <div className="mt-4 grid grid-cols-3 gap-2 text-center font-mono text-xs">
                  <div className="rounded-lg bg-[#0B1020] p-2">
                    <div className="text-[#94A3B8]">Runs</div>
                    <div className="text-sm font-semibold text-[#F1F5F9]">{p.run_count}</div>
                  </div>
                  <div className="rounded-lg bg-[#0B1020] p-2">
                    <div className="text-[#94A3B8]">PASS</div>
                    <div className="text-sm font-semibold text-[#22C55E]">{p.pass_count}</div>
                  </div>
                  <div className="rounded-lg bg-[#0B1020] p-2">
                    <div className="text-[#94A3B8]">FAIL</div>
                    <div className="text-sm font-semibold text-[#EF4444]">{p.fail_count}</div>
                  </div>
                </div>
              )}
            </div>
          ))
        )}
      </div>
    </div>
  );
}
