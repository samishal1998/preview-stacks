import { expect, test } from 'bun:test';
import { onUnauthorized } from '../src/api';
import { deploymentApi } from '../src/api-deployment';
import { TOKEN_KEY } from '../src/lib/token';

test('share-link calls go out anonymous and a 401 on one signs nobody out', async () => {
  // negative control: drop the anon flag from deploymentApi.detail and the share call carries the console bearer; its 401 clears the token.
  const g = globalThis as { localStorage?: unknown; fetch: typeof fetch };
  const [ls, f] = [g.localStorage, g.fetch];
  const m = new Map<string, string>([[TOKEN_KEY, 'console-token']]);
  g.localStorage = { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v), removeItem: (k: string) => void m.delete(k) };
  const seen: Array<{ url: string; init: RequestInit }> = [];
  g.fetch = (async (url: string, init: RequestInit) => {
    seen.push({ url, init });
    return new Response('{}', { status: 401 });
  }) as unknown as typeof fetch;
  let signedOut = 0;
  onUnauthorized(() => void signedOut++);
  try {
    await deploymentApi.me('a.b.c');
    await deploymentApi.detail('pr-1', 'a.b.c');
    await deploymentApi.runtime('pr-1', 'a.b.c');
    await deploymentApi.logs('pr-1', {}, 'a.b.c');
    expect(seen.map((s) => s.url)).toEqual([
      '/api/auth/me?token=a.b.c',
      '/api/deployments/pr-1?token=a.b.c',
      '/api/deployments/pr-1/runtime?token=a.b.c',
      '/api/deployments/pr-1/logs?tail=200&token=a.b.c',
    ]);
    expect(seen.map((s) => s.init.credentials)).toEqual(['omit', 'omit', 'omit', 'omit']);
    expect(seen.map((s) => s.init.headers)).toEqual([{}, {}, {}, {}]);
    expect(signedOut).toBe(0);
    expect(m.get(TOKEN_KEY)).toBe('console-token');

    // The console's own calls are unchanged: cookie, bearer, and a 401 still signs out.
    seen.length = 0;
    await deploymentApi.detail('pr-1');
    expect(seen[0].init.credentials).toBe('same-origin');
    expect(seen[0].init.headers).toEqual({ authorization: 'Bearer console-token' });
    expect(signedOut).toBe(1);
    expect(m.has(TOKEN_KEY)).toBe(false);
  } finally {
    onUnauthorized(() => {});
    g.localStorage = ls;
    g.fetch = f;
  }
});
