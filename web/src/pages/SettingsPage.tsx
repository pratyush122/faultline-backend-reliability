import { useState } from 'react';
import { AlertTriangle, CheckCircle2, PlugZap, Shield, Trash2 } from 'lucide-react';
import type { LiveConnectionConfig } from '../types';
import { fetchAuthMe, testLiveConnection } from '../api/client';
import { sanitizeBaseUrl } from '../lib/format';

interface SettingsPageProps {
  config: LiveConnectionConfig;
  onSave: (cfg: LiveConnectionConfig) => void;
}

function isNonLoopbackHTTP(raw: string): boolean {
  const safe = sanitizeBaseUrl(raw);
  if (!safe) return false;
  try {
    const u = new URL(safe);
    const host = u.hostname.replace(/^\[|\]$/g, '');
    return (
      u.protocol === 'http:' &&
      host !== '127.0.0.1' &&
      host !== 'localhost' &&
      host !== '::1'
    );
  } catch {
    return false;
  }
}

export function SettingsPage({ config, onSave }: SettingsPageProps) {
  const [draft, setDraft] = useState<LiveConnectionConfig>(config);
  const [probeMsg, setProbeMsg] = useState<{ ok: boolean; text: string } | null>(null);
  const [probing, setProbing] = useState(false);

  async function handleTest() {
    setProbing(true);
    setProbeMsg(null);
    try {
      const res = await testLiveConnection(draft);
      let identity = '';
      if (draft.apiToken.trim()) {
        if (insecureRemote) {
          identity =
            ' Refused to send Bearer token to /api/v1/auth/me over non-loopback HTTP. Use HTTPS or loopback.';
        } else {
          try {
            const me = await fetchAuthMe(draft);
            identity = ` Authenticated as ${me.subject} (${me.role}, ${me.auth_method}).`;
          } catch {
            identity =
              ' Note: /health/ready succeeded, but bearer token was rejected by /api/v1/auth/me.';
          }
        }
      }
      setProbeMsg({
        ok: true,
        text: `Connected (${res.status}). Queue: ${res.queue.queued} queued, ${res.queue.running} running, ${res.queue.succeeded} succeeded.${identity}`,
      });
    } catch (err) {
      setProbeMsg({
        ok: false,
        text: err instanceof Error ? err.message : 'Connection failed.',
      });
    } finally {
      setProbing(false);
    }
  }

  function handleSave() {
    if (draft.mode === 'live') {
      const safe = sanitizeBaseUrl(draft.apiBaseUrl);
      if (!safe) {
        setProbeMsg({
          ok: false,
          text: 'API base URL must be a valid http:// or https:// URL before enabling Live API mode.',
        });
        return;
      }
      onSave({ ...draft, apiBaseUrl: safe, persistToken: Boolean(draft.persistToken) });
      return;
    }
    onSave({ ...draft, apiToken: '', persistToken: false });
  }

  const insecureRemote = isNonLoopbackHTTP(draft.apiBaseUrl);

  return (
    <div className="mx-auto max-w-2xl space-y-5">
      <div>
        <h1 className="text-xl font-semibold tracking-tight text-[#F1F5F9]">Settings</h1>
        <p className="mt-1 text-sm text-[#94A3B8]">
          Switch between the zero-cost GitHub Pages static CI snapshot and a live Faultline control-plane API.
        </p>
      </div>

      <div className="space-y-4 rounded-xl border border-[#293548] bg-[#182235] p-5">
        <div>
          <span className="block text-xs font-medium text-[#CBD5E1]">Data source mode</span>
          <div className="mt-2 grid grid-cols-2 gap-2">
            <button
              type="button"
              aria-pressed={draft.mode === 'snapshot'}
              onClick={() => setDraft({ ...draft, mode: 'snapshot' })}
              className={`rounded-lg border px-3 py-2.5 text-left text-xs transition ${
                draft.mode === 'snapshot'
                  ? 'border-[#3B82F6] bg-[#3B82F6]/15 text-[#60A5FA]'
                  : 'border-[#293548] bg-[#0B1020] text-[#94A3B8] hover:text-white'
              }`}
            >
              <div className="font-semibold">Static CI Snapshot</div>
              <div className="mt-0.5 text-[11px] opacity-80">Real CI-captured traces ($0 Pages demo)</div>
            </button>
            <button
              type="button"
              aria-pressed={draft.mode === 'live'}
              onClick={() => setDraft({ ...draft, mode: 'live' })}
              className={`rounded-lg border px-3 py-2.5 text-left text-xs transition ${
                draft.mode === 'live'
                  ? 'border-[#22C55E] bg-[#22C55E]/15 text-[#22C55E]'
                  : 'border-[#293548] bg-[#0B1020] text-[#94A3B8] hover:text-white'
              }`}
            >
              <div className="font-semibold">Live Control-Plane API</div>
              <div className="mt-0.5 text-[11px] opacity-80">
                Connect to <code className="font-mono">cmd/api</code> with Bearer auth
              </div>
            </button>
          </div>
        </div>

        <div>
          <label htmlFor="api-base-url" className="block text-xs font-medium text-[#CBD5E1]">
            API base URL
          </label>
          <input
            id="api-base-url"
            value={draft.apiBaseUrl}
            onChange={(e) => setDraft({ ...draft, apiBaseUrl: e.target.value })}
            placeholder="http://127.0.0.1:8080"
            className="mt-1 w-full rounded-lg border border-[#293548] bg-[#0B1020] px-3 py-2 font-mono text-xs text-[#F1F5F9]"
          />
          {insecureRemote && (
            <p className="mt-1.5 flex items-center gap-1.5 text-[11px] text-[#F59E0B]">
              <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
              Non-loopback HTTP sends Bearer tokens in cleartext and may be blocked on HTTPS pages. Prefer HTTPS.
            </p>
          )}
        </div>

        <div>
          <label htmlFor="api-token" className="block text-xs font-medium text-[#CBD5E1]">
            API Bearer token or OIDC JWT
          </label>
          <div className="mt-1 flex gap-2">
            <input
              id="api-token"
              type="password"
              autoComplete="off"
              value={draft.apiToken}
              onChange={(e) => setDraft({ ...draft, apiToken: e.target.value })}
              placeholder={
                draft.persistToken
                  ? 'Stored in origin-scoped sessionStorage for this tab'
                  : 'Kept in memory only (cleared on refresh)'
              }
              className="flex-1 rounded-lg border border-[#293548] bg-[#0B1020] px-3 py-2 font-mono text-xs text-[#F1F5F9]"
            />
            {draft.apiToken && (
              <button
                type="button"
                onClick={() => setDraft({ ...draft, apiToken: '' })}
                aria-label="Clear API token"
                className="inline-flex items-center gap-1 rounded-lg border border-[#293548] bg-[#0B1020] px-2.5 text-xs text-[#94A3B8] hover:text-white"
              >
                <Trash2 className="h-3.5 w-3.5" />
                Clear
              </button>
            )}
          </div>
          <label className="mt-2 flex cursor-pointer items-start gap-2 text-[11px] text-[#CBD5E1]">
            <input
              type="checkbox"
              checked={Boolean(draft.persistToken)}
              onChange={(e) => setDraft({ ...draft, persistToken: e.target.checked })}
              className="mt-0.5 accent-[#3B82F6]"
            />
            <span>
              Remember token in <code className="font-mono">sessionStorage</code> for this tab (opt-in).{' '}
              <span className="text-[#F59E0B]">
                On shared <code className="font-mono">github.io</code> origins, other sites under the same user share{' '}
                <code className="font-mono">sessionStorage</code> — use a dedicated origin for admin tokens.
              </span>
            </span>
          </label>
          <p className="mt-1.5 flex items-start gap-1.5 text-[11px] text-[#94A3B8]">
            <Shield className="mt-0.5 h-3.5 w-3.5 shrink-0 text-[#3B82F6]" />
            <span>
              Tokens stay in memory by default (cleared on reload or when saving Static CI Snapshot mode) and are never sent to public <code className="font-mono">/health/ready</code> probes.
            </span>
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2 pt-1">
          <button
            type="button"
            onClick={handleSave}
            className="inline-flex items-center gap-1.5 rounded-lg bg-[#3B82F6] px-4 py-2 text-xs font-medium text-white hover:bg-[#2563EB]"
          >
            <CheckCircle2 className="h-3.5 w-3.5" />
            Save & apply
          </button>
          <button
            type="button"
            disabled={probing}
            onClick={handleTest}
            className="inline-flex items-center gap-1.5 rounded-lg border border-[#293548] bg-[#0B1020] px-4 py-2 text-xs font-medium text-[#CBD5E1] hover:text-white disabled:opacity-50"
          >
            <PlugZap className="h-3.5 w-3.5" />
            {probing ? 'Testing…' : 'Test /health/ready'}
          </button>
        </div>

        {probeMsg && (
          <div
            role={probeMsg.ok ? 'status' : 'alert'}
            className={`rounded-lg border px-3 py-2 text-xs ${
              probeMsg.ok
                ? 'border-[#22C55E]/30 bg-[#22C55E]/10 text-[#22C55E]'
                : 'border-[#EF4444]/30 bg-[#EF4444]/10 text-[#EF4444]'
            }`}
          >
            {probeMsg.text}
          </div>
        )}
      </div>
    </div>
  );
}
