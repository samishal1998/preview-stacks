/**
 * A typed client for a pstack control plane.
 *
 * ── WHY IT IS HAND-WRITTEN ───────────────────────────────────────────────────────────────────────
 *
 * By choice. The server has an OpenAPI document (`packages/pstack/api/openapi.yaml`), but its
 * schemas are loose on purpose, so a client generated from it would type no response. Writing the
 * calls out is smaller than adding a generator and a build step, and it keeps this package at ZERO
 * dependencies, which is what makes it safe to install into a CI job that also runs a deploy.
 *
 * The API is NOT changed to suit this client. Everything here is the existing surface, and the
 * anti-drift measure is `test/client.test.ts`: it boots the real server and drives this client
 * against it, so a route or field that moves fails a test instead of quietly lying in a `.d.ts`.
 *
 * ── IT THROWS ────────────────────────────────────────────────────────────────────────────────────
 *
 * Opposite of the web UI's client, on purpose. A page renders a 409 as content; a script wants the
 * line it wrote to either work or stop. Every non-2xx becomes a `PstackError` carrying the status and
 * the parsed body, so `catch (e) { if (e.status === 409) … }` is the whole error-handling story.
 *
 * ── WHAT IS WORTH INSTALLING THIS FOR ────────────────────────────────────────────────────────────
 *
 * `waitForJob`, `waitForReady` and `verifyWebhook` (below). They are the three things every user
 * would otherwise re-write, and the two waiters are the ones that are easy to get subtly wrong —
 * polling a job without a terminal-state list (`queued` is not running and not finished either), or
 * treating `readiness.state === 'watching'` as an error rather than "ask again".
 */

import type {
  CancelStack,
  DeliveryRow,
  DeploymentDetail,
  DeploymentRow,
  DeploymentSubdomain,
  Health,
  HostSettings,
  HostVar,
  Job,
  JobStub,
  Kind,
  Logs,
  LogsQuery,
  LokiChunks,
  LokiSettings,
  LokiStorageInput,
  Me,
  NotifierRow,
  Readiness,
  Role,
  Runtime,
  SettingKey,
  SettingWritten,
  ShareLink,
  ShareView,
  SpecMeta,
  SsoConfig,
  SsoConfigResponse,
  Stats,
  SwarmInfo,
  User,
} from './types.ts';
import { TERMINAL_JOB_STATES } from './types.ts';

export * from './types.ts';

/** A non-2xx answer. `body` is the parsed JSON, which is where the server's own message lives. */
export class PstackError extends Error {
  readonly status: number;
  readonly body: Record<string, unknown>;
  readonly url: string;

  constructor(status: number, url: string, body: Record<string, unknown>) {
    super(typeof body.error === 'string' ? body.error : `HTTP ${status} from ${url}`);
    this.name = 'PstackError';
    this.status = status;
    this.body = body;
    this.url = url;
  }
}

export type ClientOptions = {
  /** e.g. `https://api.preview.example.com`. A trailing slash is fine. */
  baseUrl: string;
  /**
   * `PSTACK_TOKEN` (the machine credential CI holds), a personal token (`pstack_pat_…`), or the
   * token of a share link (`deployments.share`) — which then reaches exactly the reads that link
   * allows, on that one deployment.
   *
   * Optional only because a server with no token configured is loopback-only dev mode. Anywhere
   * else, every route needs it.
   */
  token?: string;
  /**
   * Swap in for tests, a proxy, or an agent with custom TLS. Defaults to global `fetch`.
   *
   * The SIGNATURE, not `typeof fetch`: the global carries a `preconnect` property in both Bun's and
   * Node's lib types, so `typeof fetch` rejects every plain arrow function — which is the only
   * shape anyone actually passes here. This is what the client calls, and the global still fits it.
   */
  fetch?: (input: string, init?: RequestInit) => Promise<Response>;
  /** Per request, in ms. Deploys are started, never awaited, so this bounds the HTTP call only. */
  timeoutMs?: number;
};

/** `{ PR: '7' }` → `?PR=7`. These are the spec's variables, and `down` needs the SAME ones as `up`. */
export type Vars = Record<string, string | number | undefined>;

function qs(vars: Vars | undefined, extra: Record<string, string | number | undefined> = {}): string {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(vars ?? {})) if (v !== undefined) p.set(k, String(v));
  for (const [k, v] of Object.entries(extra)) if (v !== undefined) p.set(k, String(v));
  const s = p.toString();
  return s ? `?${s}` : '';
}

const enc = encodeURIComponent;

export function createClient(opts: ClientOptions) {
  const base = opts.baseUrl.replace(/\/$/, '');
  const doFetch = opts.fetch ?? globalThis.fetch;

  async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
    const url = `${base}${path}`;
    const headers: Record<string, string> = {};
    if (opts.token) headers.authorization = `Bearer ${opts.token}`;
    if (body !== undefined) headers['content-type'] = 'application/json';
    const res = await doFetch(url, {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      signal: opts.timeoutMs ? AbortSignal.timeout(opts.timeoutMs) : undefined,
    });
    const text = await res.text();
    // A route that answers text (the swarm join material) is read as-is; everything else is JSON.
    if (res.ok && (res.headers.get('content-type') ?? '').startsWith('text/plain')) return text as unknown as T;
    let parsed: unknown = null;
    try {
      parsed = text ? JSON.parse(text) : null;
    } catch {
      // A non-JSON body means something other than this API answered — a proxy, an error page. Say
      // so with the text, rather than reporting a parse error about a page nobody asked for.
      throw new PstackError(res.status, url, {
        error: `expected JSON, got ${res.status}: ${text.slice(0, 300)}`,
      });
    }
    if (!res.ok) throw new PstackError(res.status, url, (parsed ?? {}) as Record<string, unknown>);
    return (parsed ?? {}) as T;
  }

  const get = <T>(p: string) => request<T>('GET', p);
  const post = <T>(p: string, b?: unknown) => request<T>('POST', p, b ?? {});
  const put = <T>(p: string, b: unknown) => request<T>('PUT', p, b);
  const del = <T>(p: string) => request<T>('DELETE', p);

  const client = {
    /** Escape hatch: any route this client does not wrap yet, with auth and error handling applied. */
    request,

    health: () => get<Health>('/api/health'),

    /**
     * Who this token is. `{ root: true }` for `PSTACK_TOKEN` — which is above every role and has no
     * account — otherwise `user.role`, which is what a script branching on its own privileges reads.
     */
    me: () => get<Me>('/api/auth/me'),

    deployments: {
      list: (vars?: Vars) => get<{ deployments: DeploymentRow[] }>(`/api/deployments${qs(vars)}`).then((r) => r.deployments),
      get: (id: string, vars?: Vars) => get<DeploymentDetail>(`/api/deployments/${enc(id)}${qs(vars)}`),

      /**
       * Submit or replace. `spec` is an inline spec file; `specName` references a stored one — one
       * or the other, never both, because a deployment has one source of truth.
       */
      put: (
        id: string,
        body: { spec?: string; specName?: string; compose?: string; env?: Record<string, string>; vars?: Record<string, string> },
      ) => put<{ id: string; kind: Kind; stack: string }>(`/api/deployments/${enc(id)}`, body),

      /** Forget the RECORD. Never tears anything down, and is refused while containers exist. */
      remove: (id: string, vars?: Vars) => del<{ removed: string; stack: string }>(`/api/deployments/${enc(id)}${qs(vars)}`),

      /** Starts a job and returns immediately. Follow it with `waitForJob`. */
      up: (id: string, vars?: Vars) => post<{ job: Job }>(`/api/deployments/${enc(id)}/up${qs(vars)}`).then((r) => r.job),
      verify: (id: string, vars?: Vars) => post<{ job: Job }>(`/api/deployments/${enc(id)}/verify${qs(vars)}`).then((r) => r.job),
      /**
       * `force` is required for a `kind: shared` stack and is refused without it — `down` runs
       * `compose down -v`, which on a shared deployment destroys the volumes every tenant depends on.
       */
      // `forget` also removes the deployment's record, in the same job — but only after a teardown
      // that finished clean; anything less keeps it. Refused with `verify: false`.
      down: (id: string, body: { verify?: boolean; force?: boolean; forget?: boolean } = {}, vars?: Vars) =>
        post<{ job: Job }>(`/api/deployments/${enc(id)}/down${qs(vars)}`, body).then((r) => r.job),
      /**
       * Take the compose project down and KEEP its volumes and axes. A request to any of its
       * hostnames brings it back (wake-on-call), as does `wake`. Refused (409) for `kind: shared`.
       */
      sleep: (id: string, vars?: Vars) => post<{ job: Job }>(`/api/deployments/${enc(id)}/sleep${qs(vars)}`).then((r) => r.job),
      /** `up`, recorded as a wake. */
      wake: (id: string, vars?: Vars) => post<{ job: Job }>(`/api/deployments/${enc(id)}/wake${qs(vars)}`).then((r) => r.job),
      /**
       * Stop everything outstanding on this deployment's stack — the running job and the one queued
       * behind it — in one call. Destroys nothing and undoes nothing; a `down` also clears the stack
       * (it preempts) but then tears the stack down, which this does not.
       */
      cancel: (id: string, vars?: Vars) => post<CancelStack>(`/api/deployments/${enc(id)}/cancel${qs(vars)}`),
      /**
       * Mint a read-only link to this deployment: `views` default to both `details` and `logs`,
       * `ttl` to 7 days (30 at most). The token is returned once and stored nowhere; rotating
       * PSTACK_TOKEN is the only revocation.
       */
      share: (id: string, body: { views?: ShareView[]; ttl?: string } = {}) =>
        post<ShareLink>(`/api/deployments/${enc(id)}/share`, body),

      /** Each service with a generated host, and where its wildcard (`*.<host>`) is set. */
      subdomains: (id: string) => get<DeploymentSubdomain[]>(`/api/deployments/${enc(id)}/subdomains`),
      /**
       * Serve `*.<host>` for one service, stored on this host. Applies on the next deploy. `off` and
       * `null` both clear it; a service the spec sets is refused (409).
       */
      setSubdomains: (id: string, service: string, depth: 'one' | 'any' | 'off' | null) =>
        put<{ service: string; subdomains: 'one' | 'any' | null; note: string }>(`/api/deployments/${enc(id)}/subdomains`, {
          service,
          depth,
        }),

      runtime: (id: string, vars?: Vars) => get<Runtime>(`/api/deployments/${enc(id)}/runtime${qs(vars)}`),

      /**
       * Is it SERVING yet — separate from "did the deploy job succeed", which only means the
       * commands ran. `wait` (seconds, max 60) long-polls and returns as soon as it is terminal.
       */
      readiness: (id: string, o: { wait?: number; refresh?: boolean; timeout?: number } & { vars?: Vars } = {}) =>
        get<Readiness & { id: string }>(
          `/api/deployments/${enc(id)}/readiness${qs(o.vars, { wait: o.wait, refresh: o.refresh ? 1 : undefined, timeout: o.timeout })}`,
        ),

      logs: (
        id: string,
        o: { tail?: number; service?: string; since?: string; until?: string; timestamps?: boolean; vars?: Vars } = {},
      ) =>
        get<Logs>(
          `/api/deployments/${enc(id)}/logs${qs(o.vars, {
            tail: o.tail,
            service: o.service,
            since: o.since,
            until: o.until,
            timestamps: o.timestamps ? 1 : undefined,
          })}`,
        ),

      /**
       * The deployment's lines from Loki, redacted (`--logging loki` hosts; 409 otherwise). `q` and
       * `regex` need developer. The window defaults to the last hour and is 168h at most.
       */
      logsQuery: (
        id: string,
        o: {
          service?: string;
          q?: string;
          regex?: string;
          since?: string;
          until?: string;
          limit?: number;
          direction?: 'backward' | 'forward';
          vars?: Vars;
        } = {},
      ) =>
        get<LogsQuery>(
          `/api/deployments/${enc(id)}/logs/query${qs(o.vars, {
            service: o.service,
            q: o.q,
            regex: o.regex,
            since: o.since,
            until: o.until,
            limit: o.limit,
            direction: o.direction,
          })}`,
        ),
    },

    /** One container, not the service and not the stack. The name must be one this deployment owns. */
    containers: {
      start: (id: string, name: string, vars?: Vars) =>
        post<{ container: string; action: string; note: string }>(`/api/deployments/${enc(id)}/containers/${enc(name)}/start${qs(vars)}`),
      stop: (id: string, name: string, o: { grace?: number; vars?: Vars } = {}) =>
        post<{ container: string; action: string; note: string }>(
          `/api/deployments/${enc(id)}/containers/${enc(name)}/stop${qs(o.vars, { grace: o.grace })}`,
        ),
      restart: (id: string, name: string, o: { grace?: number; vars?: Vars } = {}) =>
        post<{ container: string; action: string; note: string }>(
          `/api/deployments/${enc(id)}/containers/${enc(name)}/restart${qs(o.vars, { grace: o.grace })}`,
        ),
    },

    /** The swarm this daemon manages. `reachable: false` means docker did not answer — nothing else is known. */
    swarm: {
      info: () => get<SwarmInfo>('/api/swarm'),
      /**
       * What a new worker runs. A SECRET — whoever holds the token can add a node that runs any
       * task. `cloud-config` renders a user-data file; `distro` picks its Docker install steps.
       */
      join: (o: { format: 'token' | 'command' | 'script' | 'cloud-config'; distro?: string } = { format: 'command' }) =>
        get<string>(`/api/swarm/join${qs(undefined, { format: o.format, distro: o.distro })}`),
    },

    /** What each node's pstack-agent last reported, and the stacks using it. Unknown is null. */
    stats: {
      get: () => get<Stats>('/api/stats'),
    },

    /**
     * Accounts and the role each holds.
     *
     * Reading the roster is ordinary team information (viewer); creating, deleting and re-roling
     * people is ADMIN, because anything that can set a role can set its own to `admin`.
     */
    users: {
      list: () => get<{ users: User[] }>('/api/users').then((r) => r.users),
      /**
       * An ABSENT `role` means the host's `default_role` setting — `viewer` on a host where nobody
       * has changed it, which is what this used to mean unconditionally. It is still the least
       * privilege by default and never admin by omission, but it is now an OPERATOR'S choice
       * (`settings.set('default_role', …)`), so a script that wants a specific role must name it
       * rather than rely on the host's. This route used to create an administrator every time; a
       * script that relied on THAT must say `role: 'admin'` and mean it. A role outside the four is
       * a 400 rather than a silently powerless account.
       */
      create: (body: { username: string; password: string; email?: string; role?: Role }) =>
        post<{ user: User }>('/api/users', body).then((r) => r.user),
      /**
       * Promote or demote. Takes effect on that account's NEXT request — the role is read fresh per
       * request, so there is no session to revoke. Demoting the last admin is refused (400).
       */
      setRole: (id: number, role: Role) => request<{ updated: number; role: Role }>('PATCH', `/api/users/${id}`, { role }),
      /** Deleting the last admin is refused: a host nobody can administer cannot be repaired over HTTP. */
      remove: (id: number) => del<{ deleted: number }>(`/api/users/${id}`),
    },

    /**
     * The identity provider people sign in with. The sign-in flow itself is two browser redirects
     * (`/api/auth/sso/start` → the provider → `/api/auth/sso/callback`) and has nothing for an SDK
     * to call — this is the configuration around it.
     */
    sso: {
      /** Every stored provider (secrets never come back — `secretSet` is all a read learns). */
      config: () => get<SsoConfigResponse>('/api/sso/config'),
      /**
       * Save one provider under `key`, a lowercase slug. `key` may be omitted on a host with at
       * most one provider — an empty host derives it from the config, a one-provider host replaces
       * that one — which is what PUT meant before keys existed; with several it is a 400. Omit
       * `clientSecret` to keep that key's stored one. For `mode: 'oidc'` the issuer is fetched
       * here, so a bad one is a 400 now rather than a failed login later.
       */
      save: (config: Partial<SsoConfig> & { key?: string; clientSecret?: string }) =>
        put<{ ok: true; key: string; config: SsoConfig; callbackUrl: string }>('/api/sso/config', config),
      /**
       * Forget one provider — or the only one, when `key` is omitted (a 400 names the keys when
       * there are several). Nobody is deleted — accounts it created keep working.
       */
      remove: (key?: string) => del<{ ok: true }>(key ? `/api/sso/config/${enc(key)}` : '/api/sso/config'),
    },

    jobs: {
      list: () => get<{ jobs: Job[] }>('/api/jobs').then((r) => r.jobs),
      get: (jobId: string) => get<{ job: Job }>(`/api/jobs/${enc(jobId)}`).then((r) => r.job),
      /** Kills the command in flight. Undoes NOTHING — run `verify` afterwards. */
      cancel: (jobId: string) => post<{ cancelled: string; by: string; warning: string }>(`/api/jobs/${enc(jobId)}/cancel`),
    },

    specs: {
      list: () => get<{ specs: SpecMeta[] }>('/api/specs').then((r) => r.specs),
      /** `source` is the spec text; an unauthenticated caller gets `sourceWithheld: true` instead. */
      get: (name: string) => get<SpecMeta & { source?: string; sourceWithheld?: true }>(`/api/specs/${enc(name)}`),
      put: (name: string, body: { spec: string; compose?: string; description?: string }) =>
        put<{ spec: SpecMeta }>(`/api/specs/${enc(name)}`, body).then((r) => r.spec),
      /** Refused while a deployment still references it. */
      remove: (name: string) => del<{ deleted: string }>(`/api/specs/${enc(name)}`),
    },

    notifiers: {
      list: () => get<{ notifiers: NotifierRow[] }>('/api/notifiers').then((r) => r.notifiers),
      /** The 201 is the ONLY time a signing secret exists in a response; `null` for types that do not sign. */
      create: (body: { name: string; type?: string; events: string[]; config: Record<string, unknown> }) =>
        post<{ notifier: NotifierRow; secret: string | null }>('/api/notifiers', body),
      setEnabled: (id: number, enabled: boolean) =>
        request<{ notifier: NotifierRow }>('PATCH', `/api/notifiers/${id}`, { enabled }),
      remove: (id: number) => del<{ deleted: number }>(`/api/notifiers/${id}`),
      test: (id: number) =>
        post<{ result: { ok: boolean; status?: number; error?: string } }>(`/api/notifiers/${id}/test`).then((r) => r.result),
      deliveries: (id: number) => get<{ deliveries: DeliveryRow[]; queued: number }>(`/api/notifiers/${id}/deliveries`),
      /** Replay a past delivery: same event id, fresh signature, `x-pstack-redelivery: 1`. */
      redeliver: (id: number, deliveryId: number) =>
        post<{ redelivered: number; event: string; eventId: string }>(`/api/notifiers/${id}/deliveries/${deliveryId}/redeliver`),
      /** Event names and per-type form fields — what a UI builds its pickers from. */
      meta: () =>
        get<{
          events: string[];
          wildcard: string;
          types: Array<{
            kind: string;
            label: string;
            signs: boolean;
            fields: Array<{ key: string; label: string; placeholder: string; required: boolean; secret?: boolean }>;
          }>;
        }>('/api/notifiers/meta'),
    },

    hostVars: {
      list: () => get<{ entries: HostVar[] }>('/api/host-vars').then((r) => r.entries),
      /** `secret: true` is one-way — no route returns the value again. */
      put: (name: string, value: string, secret = false) =>
        put<{ name: string; secret: boolean }>(`/api/host-vars/${enc(name)}`, { value, secret }),
      remove: (name: string) => del<{ deleted: string }>(`/api/host-vars/${enc(name)}`),
    },

    /**
     * The host settings that change at RUNTIME: the running-job cap, the role an account created
     * with no role named gets, the node pressure thresholds and the image prune age.
     *
     * Reading is viewer's; writing is per KEY, not per route — `max_jobs` is maintainer's, the rest
     * are admin's, and each row says which in `minRole`. The read also says where
     * each value came from (`source`), which is the only way to tell a value you set from one your
     * environment is supplying.
     */
    settings: {
      get: () => get<HostSettings>('/api/settings'),
      /**
       * Store one. Refused (400) for an unknown key or a value the server will not take —
       * `max_jobs` is an integer ≥ 1, `default_role` one of the four roles, `pressure_disk_pct` and
       * `pressure_mem_pct` integers 0–100, `pressure_cpu_load` a number ≥ 0,
       * `pressure_sleep_idle_min` and `image_prune_after_h` integers ≥ 0.
       *
       * `max_jobs` takes effect on the NEXT dispatch, with no restart: raising it starts a job that
       * was waiting for a slot, and LOWERING IT CANCELS NOTHING — the jobs already running run to
       * completion. The `note` in the response says so; print it rather than paraphrasing.
       */
      set: (key: SettingKey, value: number | Role) =>
        put<SettingWritten>(`/api/settings/${enc(key)}`, { value }),
    },

    logging: {
      /** Loki's settings, as saved. Never the S3 secret — `secretSet` is all a read learns. */
      get: () => get<LokiSettings>('/api/logging'),
      /** Chunks and retention. Maintainer. A 202 is a job: it restarts Loki. */
      set: (body: { retentionDays: number; chunks: LokiChunks }) =>
        put<{ job: JobStub } | { changed: false }>('/api/logging', body),
      /** Storage. Admin. S3 is one-way; omit `secretAccessKey` to keep the stored one. */
      setStorage: (body: LokiStorageInput) =>
        put<{ job: JobStub } | { changed: false }>('/api/logging/storage', body),
    },

    /**
     * Poll a job until it reaches a terminal state.
     *
     * Returns the finished job rather than throwing on a failed one: `failed`, `leaked`,
     * `cancelled` and `superseded` are ANSWERS, and a CI step usually wants to branch on which. It
     * throws only when the wait itself fails — a timeout, or the API being unreachable.
     *
     * WAITING IS NOT ONLY `running`. A job accepted for a busy stack, or over the host's
     * concurrency cap, is `queued` — it has an id and a 202 and has not started. Returning on
     * "not running" reported SUCCESS for a job that never ran, which is the worst possible answer
     * to give a CI pipeline: it would assert against a deployment the deploy had not touched yet.
     * The list below is the TERMINAL one, so a state this build has never heard of keeps waiting
     * rather than being mistaken for an answer.
     */
    async waitForJob(jobId: string, o: { intervalMs?: number; timeoutMs?: number } = {}): Promise<Job> {
      const interval = o.intervalMs ?? 2_000;
      const deadline = Date.now() + (o.timeoutMs ?? 30 * 60_000);
      for (;;) {
        const job = await client.jobs.get(jobId);
        if (TERMINAL_JOB_STATES.includes(job.state)) return job;
        if (Date.now() > deadline) {
          throw new PstackError(0, jobId, {
            error: `job ${jobId} still ${job.state} after the wait timeout`,
          });
        }
        await new Promise((r) => setTimeout(r, interval));
      }
    },

    /**
     * Long-poll readiness until the stack settles.
     *
     * `watching` is not a failure and not an answer — it means "ask again", which is exactly the
     * loop people get wrong by hand. Returns on `ready` / `failed` / `timedout`; the caller decides
     * what each means for them.
     */
    async waitForReady(id: string, o: { vars?: Vars; timeoutMs?: number } = {}): Promise<Readiness> {
      const deadline = Date.now() + (o.timeoutMs ?? 10 * 60_000);
      // The server holds each poll open for `wait` seconds, so it must fit inside the per-request
      // `timeoutMs` or every poll aborts.
      const wait = opts.timeoutMs ? Math.max(1, Math.min(30, Math.floor(opts.timeoutMs / 1000) - 1)) : 30;
      for (;;) {
        // …and inside what is left of this call's own deadline, or a short one overshoots by a poll.
        const w = Math.max(1, Math.min(wait, Math.ceil((deadline - Date.now()) / 1000)));
        const r = await client.deployments.readiness(id, { wait: w, vars: o.vars });
        if (r.state !== 'watching') return r;
        if (Date.now() > deadline) {
          throw new PstackError(0, id, { error: `${id} was still converging after the wait timeout` });
        }
      }
    },
  };

  return client;
}

export type PstackClient = ReturnType<typeof createClient>;

/**
 * Verify a webhook this control plane sent you.
 *
 * The half of the integration that lives in the RECEIVER, which is why it ships here rather than
 * staying prose in the docs: the two mistakes it prevents are re-serialising the body before hashing
 * (the signature covers the exact bytes) and forgetting the staleness check (the timestamp is signed
 * precisely so a replayed request cannot claim a fresh one).
 *
 * `rawBody` must be the untouched request body — not a re-stringified object.
 */
export async function verifyWebhook(args: {
  secret: string;
  rawBody: string;
  headers: { get(name: string): string | null } | Record<string, string | undefined>;
  /** How old a delivery may be. Default 5 minutes; `0` disables the check. */
  toleranceMs?: number;
  now?: number;
}): Promise<{ ok: boolean; reason?: string; event?: string; redelivery: boolean }> {
  const read = (name: string): string | null => {
    const h = args.headers as { get?: (n: string) => string | null } & Record<string, string | undefined>;
    if (typeof h.get === 'function') return h.get(name);
    // A record may arrive in wire case (`X-Pstack-Signature`); every `name` here is lower-case.
    const k = Object.keys(h).find((x) => x.toLowerCase() === name);
    return (k !== undefined ? h[k] : undefined) ?? null;
  };

  const signature = read('x-pstack-signature');
  const timestamp = read('x-pstack-timestamp');
  const redelivery = read('x-pstack-redelivery') === '1';
  if (!signature || !timestamp) return { ok: false, reason: 'missing signature headers', redelivery };

  const tolerance = args.toleranceMs ?? 5 * 60_000;
  if (tolerance > 0) {
    const age = Math.abs((args.now ?? Date.now()) - Number(timestamp));
    if (!Number.isFinite(age) || age > tolerance) return { ok: false, reason: 'stale timestamp', redelivery };
  }

  // WebCrypto rather than node:crypto — this file has to run in Node, Bun, Deno and a worker, and
  // `crypto.subtle` is the only one of the two that exists in all four.
  const key = await crypto.subtle.importKey(
    'raw',
    new TextEncoder().encode(args.secret),
    { name: 'HMAC', hash: 'SHA-256' },
    false,
    ['sign'],
  );
  const mac = await crypto.subtle.sign('HMAC', key, new TextEncoder().encode(`${timestamp}.${args.rawBody}`));
  const expected = `sha256=${[...new Uint8Array(mac)].map((b) => b.toString(16).padStart(2, '0')).join('')}`;

  // Length-then-content, constant time over equal-length inputs. Not a hardened comparison — the
  // threat model is a wrong secret, not a remote timing oracle.
  if (signature.length !== expected.length) return { ok: false, reason: 'signature mismatch', redelivery };
  let diff = 0;
  for (let i = 0; i < expected.length; i++) diff |= signature.charCodeAt(i) ^ expected.charCodeAt(i);
  if (diff !== 0) return { ok: false, reason: 'signature mismatch', redelivery };

  return { ok: true, event: read('x-pstack-event') ?? undefined, redelivery };
}
