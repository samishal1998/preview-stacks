/**
 * `pstack ssh` — the CLI client of the container terminal, driven against a real server.
 *
 * The Go tests prove the client against a fake socket. What only this can show is that the two
 * halves agree: the hostname is found in what the API really reports, the exit notice the client
 * parses is the one the server really sends, and the session lands in the audit table.
 *
 * Same fake `docker` as api-terminal-and-readiness.test.ts: a real local `sh` stands in for
 * `docker exec -i`.
 */
import { describe, expect, test } from 'bun:test';
import { NO_CLI } from '../harness/impl.ts';
import { runCli } from '../harness/cli.ts';
import { bootServer, type Booted } from '../harness/server.ts';
import { arm, dockerShim } from '../harness/docker-shim.ts';

const HOST = 'app-probe.preview.test';
/** One compose container, service `app` of project `probe`; `routed` adds the router that serves HOST. */
const shim = (routed: boolean) => {
  const labels: Record<string, string> = { 'com.docker.compose.service': 'app', 'com.docker.compose.project': 'probe' };
  if (routed) {
    labels['traefik.enable'] = 'true';
    labels['traefik.http.routers.probe-app.rule'] = `Host(\`${HOST}\`)`;
  }
  return dockerShim(
    [
      arm('"ps -aq "*', 'c0ffee123456'),
      arm(
        '"inspect "*',
        JSON.stringify([
          {
            Id: 'c0ffee123456',
            Name: '/probe-app-1',
            Config: { Image: 'nginx', Labels: labels },
            State: { Status: 'running' },
            NetworkSettings: { Networks: { 'preview-ingress': { IPAddress: '172.20.0.5' } }, Ports: {} },
          },
        ]),
      ),
      '  "exec -i "*) exec sh ;;',
    ].join('\n'),
  );
};

const withHost = async (routed: boolean, fn: (s: Booted, ssh: (args: string[], stdin: string) => ReturnType<typeof runCli>) => Promise<void>) => {
  const docker = shim(routed);
  const s = await bootServer({ tag: 'cli-ssh', pathPrefix: docker.dir });
  try {
    const put = await fetch(`${s.base}/api/deployments/d`, {
      method: 'PUT',
      headers: s.H,
      body: JSON.stringify({ spec: 'version: 1\nstack: probe\naxes:\n  - name: a\n    up: "true"\n' }),
    });
    expect(put.status).toBeLessThan(300);
    await fn(s, (args, stdin) =>
      runCli(['ssh', ...args], { env: { PSTACK_API_URL: s.base, PSTACK_TOKEN: s.token ?? undefined }, stdin }),
    );
  } finally {
    await s.stop();
    docker.remove();
  }
};

describe.skipIf(NO_CLI)('pstack ssh', () => {
  test('--stack --app runs in the service container, mirrors the exit status, and is audited', async () => {
    // negative control: change the notice in ws.go ("shell exited (N).") without the client's
    // regexp — the status is never found and this exits 1 with "connection lost".
    await withHost(false, async (s, ssh) => {
      const r = await ssh(['--stack', 'd', '--app', 'app'], 'echo MARKER-OUT; echo MARKER-ERR 1>&2; exit 7\n');
      expect(r.code).toBe(7);
      // The shell's two streams arrive merged, on stdout; the server's own notices are stderr.
      expect(r.stdout).toContain('MARKER-OUT');
      expect(r.stdout).toContain('MARKER-ERR');
      expect(r.stdout).not.toContain('[pstack]');
      expect(r.stderr).toContain('no TTY');
      expect(r.stderr).toContain('shell exited (7)');
      const { sessions } = (await (await fetch(`${s.base}/api/terminal-sessions`, { headers: s.H })).json()) as {
        sessions: Array<{ container: string; deployment: string; shell: string; endedAt: number | null }>;
      };
      expect(sessions).toHaveLength(1);
      expect(sessions[0]!.container).toBe('probe-app-1');
      expect(sessions[0]!.deployment).toBe('d');
      expect(sessions[0]!.endedAt).not.toBeNull();
    });
  });

  test('a hostname is the container whose router serves it', async () => {
    // negative control: have /api/routing/live stop reporting `project` — the host is found in no
    // deployment and this exits 1.
    await withHost(true, async (_s, ssh) => {
      const r = await ssh([`https://${HOST.toUpperCase()}/`, '--shell', 'sh'], 'echo IN-$0; exit 5\n');
      expect(r.stderr).toContain('sh in probe-app-1');
      expect(r.stdout).toContain('IN-sh');
      expect(r.code).toBe(5);
    });
  });

  test('a hostname the API does not report is refused, however much it looks like <app>-<stack>', async () => {
    // negative control: split the name on "-" — `app` and `probe` are a real service and a real
    // stack here, so a split opens a shell; only the router is missing.
    await withHost(false, async (s, ssh) => {
      const r = await ssh([HOST], 'exit 0\n');
      expect(r.code).toBe(1);
      expect(r.stderr).toContain(`no running deployment serves ${HOST}`);
      expect(r.stdout).toBe('');
      const { sessions } = (await (await fetch(`${s.base}/api/terminal-sessions`, { headers: s.H })).json()) as { sessions: unknown[] };
      expect(sessions).toHaveLength(0);
    });
  });

  test("end of input ends the shell with the last command's status", async () => {
    // negative control: close the socket on local EOF — the server kills the shell, the output and
    // the status are lost, and `echo cmd | pstack ssh …` exits 1 having printed nothing.
    await withHost(false, async (_s, ssh) => {
      const r = await ssh(['--stack', 'd', '--app', 'app'], 'echo PIPED; (exit 4)\n');
      expect(r.stdout).toContain('PIPED');
      expect(r.code).toBe(4);
    });
  });

  test('end of input is an EOF for whatever is reading it, not the word exit', async () => {
    // negative control: send "\nexit\n" on local EOF (client.go's eofInput, always) — `cat` never
    // reads EOF and this times out.
    await withHost(false, async (_s, ssh) => {
      const r = await ssh(['--stack', 'd', '--app', 'app'], 'cat >/dev/null; echo AFTER-EOF; exit 4\n');
      expect(r.stdout).toBe('AFTER-EOF\n');
      expect(r.code).toBe(4);
    });
  });

  test("the server's refusal arrives in its own words, with the containers it offers", async () => {
    // negative control: answer every refused upgrade with "the API answered 404" — the sentence
    // and the list below are gone.
    await withHost(false, async (_s, ssh) => {
      const r = await ssh(['--stack', 'd', '--container', 'traefik'], '');
      expect(r.code).toBe(1);
      expect(r.stderr).toContain('pstack: no container "traefik" in deployment d\ncontainers: probe-app-1');
      const gone = await ssh(['--stack', 'nope', '--app', 'app'], '');
      expect(gone.code).toBe(1);
      expect(gone.stderr).toContain('no such deployment: nope');
    });
  });
});
