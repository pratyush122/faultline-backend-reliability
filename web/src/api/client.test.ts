import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  ApiError,
  loadConnectionConfig,
  saveConnectionConfig,
  testLiveConnection,
} from './client';

function createMemoryStorage() {
  const store = new Map<string, string>();
  return {
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => {
      store.set(k, v);
    },
    removeItem: (k: string) => {
      store.delete(k);
    },
    clear: () => {
      store.clear();
    },
  };
}

describe('connection token storage', () => {
  let storage: ReturnType<typeof createMemoryStorage>;

  beforeEach(() => {
    storage = createMemoryStorage();
    vi.stubGlobal('sessionStorage', storage);
  });

  afterEach(() => {
    saveConnectionConfig({
      mode: 'snapshot',
      apiBaseUrl: 'http://127.0.0.1:8080',
      apiToken: '',
      persistToken: false,
    });
    vi.unstubAllGlobals();
  });

  it('keeps live API token in memory by default when persistToken is false', () => {
    saveConnectionConfig({
      mode: 'live',
      apiBaseUrl: 'https://api.example.com',
      apiToken: 'secret-token-value',
      persistToken: false,
    });
    const raw = JSON.parse(storage.getItem('faultline_dashboard_connection_v1') ?? '{}');
    expect(raw.apiToken).toBe('');
    expect(raw.persistToken).toBe(false);
    expect(loadConnectionConfig().apiToken).toBe('secret-token-value');
  });

  it('persists token in sessionStorage only when persistToken is opted in', () => {
    saveConnectionConfig({
      mode: 'live',
      apiBaseUrl: 'https://api.example.com',
      apiToken: 'opt-in-token-value',
      persistToken: true,
    });
    const raw = JSON.parse(storage.getItem('faultline_dashboard_connection_v1') ?? '{}');
    expect(raw.apiToken).toBe('opt-in-token-value');
    expect(raw.persistToken).toBe(true);
    expect(loadConnectionConfig().persistToken).toBe(true);
  });

  it('ignores legacy persisted tokens without explicit persistToken opt-in', () => {
    storage.setItem(
      'faultline_dashboard_connection_v1',
      JSON.stringify({
        mode: 'live',
        apiBaseUrl: 'https://api.example.com',
        apiToken: 'legacy-token',
      }),
    );
    const loaded = loadConnectionConfig();
    expect(loaded.apiToken).toBe('');
    expect(loaded.persistToken).toBe(false);
  });

  it('clears token when saving snapshot mode', () => {
    saveConnectionConfig({
      mode: 'live',
      apiBaseUrl: 'https://api.example.com',
      apiToken: 'secret-token-value',
      persistToken: true,
    });
    saveConnectionConfig({
      mode: 'snapshot',
      apiBaseUrl: 'https://api.example.com',
      apiToken: 'should-clear',
      persistToken: true,
    });
    const loaded = loadConnectionConfig();
    expect(loaded.mode).toBe('snapshot');
    expect(loaded.apiToken).toBe('');
    expect(loaded.persistToken).toBe(false);
  });
});

describe('testLiveConnection validation', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('accepts valid Faultline /health/ready response without sending Authorization header', async () => {
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({
        status: 'ready',
        queue: { queued: 1, retry_wait: 0, leased: 0, running: 2, succeeded: 3, failed: 0, cancelled: 0 },
      }),
    });
    vi.stubGlobal('fetch', fetchMock);

    const res = await testLiveConnection({
      mode: 'live',
      apiBaseUrl: 'https://api.example.com',
      apiToken: 'tok-should-not-be-sent',
    });
    expect(res.status).toBe('ready');
    expect(res.queue.queued).toBe(1);
    const headers = fetchMock.mock.calls[0][1]?.headers as Headers;
    expect(headers.get('Authorization')).toBeNull();
  });

  it('rejects HTTP 200 responses missing status="ready" or numeric queue.queued', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue({
        ok: true,
        status: 200,
        json: async () => ({ status: 'ok' }),
      }),
    );
    await expect(
      testLiveConnection({
        mode: 'live',
        apiBaseUrl: 'https://wrong-host.example.com',
        apiToken: 'tok',
      }),
    ).rejects.toThrow(ApiError);

    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue({
        ok: true,
        status: 200,
        json: async () => ({ status: 'ready', queue: { queued: 'bad' } }),
      }),
    );
    await expect(
      testLiveConnection({
        mode: 'live',
        apiBaseUrl: 'https://wrong-host.example.com',
        apiToken: 'tok',
      }),
    ).rejects.toThrow(/valid Faultline \/health\/ready response/);
  });
});
