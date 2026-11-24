/**
 * The share page's requests must be the link's, not the browser's: the server tries a bearer and the
 * session cookie BEFORE the `?token=`, so a signed-in operator opening their own link is answered as
 * themselves and the page says "This is not a share link."
 */
import { expect, test } from 'bun:test';

// useSettings mirrors the theme onto <html> at import, and vue makes one <template>; this is all of
// `document` either touches. Removed again so no other test file sees a half-built DOM.
const g = globalThis as { document?: unknown };
g.document = { documentElement: { dataset: {} }, createElement: () => ({}) };
const { api, onUnauthorized, setPublicToken } = await import('../src/api/client');
const { settings } = await import('../src/composables/useSettings');
delete g.document;

type Seen = { url: string; init: RequestInit };
function stubFetch(status: number): Seen[] {
  const seen: Seen[] = [];
  globalThis.fetch = (async (url: string, init: RequestInit) => {
    seen.push({ url, init });
    return new Response('{}', { status });
  }) as unknown as typeof fetch;
  return seen;
}

// negative control: drop the `publicToken ? 'omit'` credentials (or the `!publicToken` on the bearer or
// on the 401 hook) in client.ts request() and the matching expectation fails.
test('a share link request carries no session, no bearer, and its 401 signs nobody out', async () => {
  const realFetch = globalThis.fetch;
  let signedOut = 0;
  onUnauthorized(() => signedOut++);
  settings.token = 'console-token';
  try {
    await check();
  } finally {
    setPublicToken('');
    settings.token = '';
    globalThis.fetch = realFetch;
  }

  async function check(): Promise<void> {
  setPublicToken('a.b.c');
  let seen = stubFetch(401);
  await api.get('/api/deployments/x/logs');
  setPublicToken('');
  expect(seen[0]!.url).toBe('/api/deployments/x/logs?token=a.b.c');
  expect(seen[0]!.init.credentials).toBe('omit');
  expect(seen[0]!.init.headers).toEqual({});
  expect(signedOut).toBe(0);

  // The console's own requests are unchanged.
  seen = stubFetch(401);
  await api.get('/api/deployments');
  expect(seen[0]!.init.credentials).toBe('same-origin');
  expect(seen[0]!.init.headers).toEqual({ authorization: 'Bearer console-token' });
  expect(signedOut).toBe(1);
  }
});
