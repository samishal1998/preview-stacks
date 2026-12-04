/**
 * GET /api/deployments/:id/logs/query: a deployment's lines from Loki, redacted.
 *
 * The docker shim plays the control stack's `loki` container (LOKI_SHIM, shared with the goldens),
 * which is what says logging is on. A Bun server on 127.0.0.1 plays Loki's query_range and records
 * what it was asked; PSTACK_LOKI_URL points pstack at it, because the address pstack finds on a host
 * (the container's IP on the `logs` network) is not reachable from a test.
 */
import { describe, expect, test } from 'bun:test';
import { bootServer, DEFAULT_TOKEN, type Booted } from '../harness/server.ts';
import { ALWAYS_OK, dockerShim } from '../harness/docker-shim.ts';
import { LOKI_SHIM } from '../gen/goldens.table.ts';

const SECRET = 'pg-secret-0123456789abcdef';
/** web and api ship to Loki; db keeps its own driver. */
const COMPOSE = 'services:\n  web:\n    image: nginx\n  api:\n    image: a\n  db:\n    image: postgres\n    logging:\n      driver: json-file\n';
const T0 = 1796292000_000000000n; // 2026-12-03T10:00:00Z

type Asked = { query: string | null; limit: string | null; direction: string | null; start: string | null; end: string | null };

/** A Loki that answers `body` with `status` and remembers each query_range. */
function fakeLoki(status: number, body: string) {
  const asked: Asked[] = [];
  const srv = Bun.serve({
    port: 0,
    hostname: '127.0.0.1',
    fetch: (req) => {
      const u = new URL(req.url);
      if (u.pathname !== '/loki/api/v1/query_range') return new Response('nope', { status: 404 });
      const p = u.searchParams;
      asked.push({ query: p.get('query'), limit: p.get('limit'), direction: p.get('direction'), start: p.get('start'), end: p.get('end') });
      return new Response(body, { status });
    },
  });
  return { url: `http://127.0.0.1:${srv.port}`, asked, stop: () => srv.stop(true) };
}

const streams = (...s: Array<{ label: string; project?: string; values: Array<[bigint, string]> }>) =>
  JSON.stringify({
    status: 'success',
    data: { resultType: 'streams', result: s.map((x) => ({ stream: { compose_project: x.project ?? 'pr-1', service_name: x.label }, values: x.values.map(([ns, line]) => [String(ns), line]) })) },
  });

/** A server with deployment pr-1 (web, api, db) and one stored secret. */
async function boot(shimArms: string, lokiUrl: string): Promise<{ s: Booted; stop: () => Promise<void> }> {
  const docker = dockerShim(shimArms);
  const s = await bootServer({ tag: 'logs-query', pathPrefix: docker.dir, env: { PSTACK_LOKI_URL: lokiUrl } });
  const put = await fetch(`${s.base}/api/deployments/pr-1`, {
    method: 'PUT',
    headers: s.H,
    body: JSON.stringify({ spec: 'version: 1\nstack: pr-1\ncompose:\n  file: compose.yml\naxes: []\n', compose: COMPOSE }),
  });
  if (put.status !== 201 && put.status !== 200) throw new Error(`PUT deployment: ${put.status}`);
  await fetch(`${s.base}/api/host-vars/DB_PASSWORD`, { method: 'PUT', headers: s.H, body: JSON.stringify({ value: SECRET, secret: true }) });
  return {
    s,
    stop: async () => {
      await s.stop();
      docker.remove();
    },
  };
}

const get = (s: Booted, q = '', id = 'pr-1') => fetch(`${s.base}/api/deployments/${id}/logs/query${q}`, { headers: s.H });

describe('GET /api/deployments/:id/logs/query', () => {
  // negative control: drop the byLabel check in lokiRange — pr-1-api-web's line is a fourth entry.
  // negative control: drop the compose_project/swarm_stack check in lokiRange — stack pr's line is a fourth entry.
  // negative control: return v[1] without redact.RedactText — the token and the secret come back.
  test('the lines of the deployment’s own services, merged newest first and redacted', async () => {
    const loki = fakeLoki(
      200,
      streams(
        { label: 'pr-1-web', values: [[T0 + 3n, `c bearer ${DEFAULT_TOKEN}`], [T0 + 1n, `a ${SECRET} end`]] },
        { label: 'pr-1-api', values: [[T0 + 2n, 'b DB_PASSWORD=hunter2hunter2']] },
        { label: 'pr-1-api-web', values: [[T0 + 9n, "another stack's line"]] },
        // Stack pr with service 1-web ships the same service_name.
        { label: 'pr-1-web', project: 'pr', values: [[T0 + 8n, "a hyphen-split neighbour's line"]] },
      ),
    );
    const { s, stop } = await boot(LOKI_SHIM, loki.url);
    try {
      const res = await get(s);
      expect(res.status).toBe(200);
      // The text, so the key order is asserted too.
      expect(JSON.stringify(JSON.parse(await res.text()))).toBe(
        JSON.stringify({
          stack: 'pr-1',
          service: null,
          since: null,
          until: null,
          limit: 200,
          direction: 'backward',
          lines: 3,
          entries: [
            { ts: '2026-12-03T10:00:00.000000003Z', service: 'web', text: 'c bearer ••••••' },
            { ts: '2026-12-03T10:00:00.000000002Z', service: 'api', text: 'b DB_PASSWORD=••••••' },
            { ts: '2026-12-03T10:00:00.000000001Z', service: 'web', text: 'a •••••• end' },
          ],
        }),
      );
      expect(loki.asked.length).toBe(1);
      expect(loki.asked[0]!.query).toBe('{compose_project="pr-1", service_name=~"pr-1-web|pr-1-api"}');
      expect(loki.asked[0]!.limit).toBe('200');
      expect(loki.asked[0]!.direction).toBe('backward');
      expect(BigInt(loki.asked[0]!.end!) - BigInt(loki.asked[0]!.start!)).toBe(3_600_000_000_000n);

      // One service, a filter that tries to leave its string, a window, a limit, forward.
      const narrowed = await get(s, `?service=web&q=${encodeURIComponent('"} or {')}&regex=${encodeURIComponent('a|b')}&since=2h&until=1h&limit=5&direction=forward`);
      expect(narrowed.status).toBe(200);
      const body = (await narrowed.json()) as { service: string; since: string; until: string; limit: number; direction: string; entries: Array<{ ts: string }> };
      expect([body.service, body.since, body.until, body.limit, body.direction]).toEqual(['web', '2h', '1h', 5, 'forward']);
      expect(body.entries[0]!.ts).toBe('2026-12-03T10:00:00.000000001Z');
      expect(loki.asked[1]!.query).toBe('{compose_project="pr-1", service_name="pr-1-web"} |= "\\"} or {" |~ "a|b"');
      expect([loki.asked[1]!.limit, loki.asked[1]!.direction]).toEqual(['5', 'forward']);
    } finally {
      await stop();
      loki.stop();
    }
  });

  // negative control: drop the `!found` branch in deploymentLogsQuery — the fake Loki answers and this is 200.
  test('logging off is 409', async () => {
    const loki = fakeLoki(200, streams());
    const { s, stop } = await boot(ALWAYS_OK, loki.url);
    try {
      const res = await get(s);
      expect(res.status).toBe(409);
      expect(await res.json()).toEqual({ error: 'logging is off on this host. Turn it on with: pstack logging loki' });
      expect(loki.asked.length).toBe(0);
    } finally {
      await stop();
      loki.stop();
    }
  });

  // negative control: drop the logQueryMaxSpan check — the 8-day window is 200.
  test('bad parameters are 400 and never reach Loki', async () => {
    const loki = fakeLoki(200, streams());
    const { s, stop } = await boot(LOKI_SHIM, loki.url);
    try {
      for (const [q, want] of [
        ['?direction=sideways', 'direction="sideways" is not backward or forward'],
        ['?since=nope', 'since="nope" is not a duration (10m, 2h, 1h30m) or an RFC3339 time'],
        ['?since=8d', 'the window is longer than 168h'],
        ['?since=1h&until=2h', 'since must be before until'],
        ['?service=..%2Fx', '"../x" is not a valid compose service name'],
        ['?service=db', '"db" is not a service of this deployment that ships logs to Loki'],
        ['?regex=a(', 'regex is not a valid RE2 expression'],
      ] as const) {
        const res = await get(s, q);
        expect([q, res.status, await res.json()]).toEqual([q, 400, { error: want }]);
      }
      expect(loki.asked.length).toBe(0);
    } finally {
      await stop();
      loki.stop();
    }
  });

  // negative control: map a client error in lokiRange to 200 with no entries — the status differs.
  test('a Loki that does not answer is 503 and names the fix', async () => {
    const { s, stop } = await boot(LOKI_SHIM, 'http://127.0.0.1:1');
    try {
      const res = await get(s);
      expect(res.status).toBe(503);
      expect(await res.json()).toEqual({
        error: 'Loki did not answer. If this host was upgraded by hand, run: pstack upgrade (it puts pstack on the logs network).',
      });
    } finally {
      await stop();
    }
  });

  // negative control: append Loki's body to the 502 sentence — MARKER shows.
  test('Loki’s own error is 502, and its body stays on the host', async () => {
    const loki = fakeLoki(400, 'parse error MARKER-7f3a : {service_name="pr-2-web"}');
    const { s, stop } = await boot(LOKI_SHIM, loki.url);
    try {
      const res = await get(s);
      expect(res.status).toBe(502);
      expect(await res.json()).toEqual({ error: 'Loki refused the query (HTTP 400)' });
    } finally {
      await stop();
      loki.stop();
    }
  });

  // negative control: drop the logsQueryRe dispatch block — every path here is `404 not found` for the wrong reason, and pr-1 is 404 too.
  test('an unknown deployment is 404, a known one is not', async () => {
    const loki = fakeLoki(200, streams());
    const { s, stop } = await boot(LOKI_SHIM, loki.url);
    try {
      expect((await get(s, '', 'nope')).status).toBe(404);
      const known = await get(s);
      expect([known.status, ((await known.json()) as { entries: unknown[] }).entries]).toEqual([200, []]);
    } finally {
      await stop();
      loki.stop();
    }
  });
});
