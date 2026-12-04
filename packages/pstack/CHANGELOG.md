# Changelog

## Unreleased

### Added

- **Client:** `deployments.subdomains(id)` and `deployments.setSubdomains(id, service, depth)`;
  `deployments.logs()` takes `until`; `notifiers.meta()` types each type's `fields`;
  `deployments.logsQuery(id, { service, q, regex, since, until, limit, direction })`.
- **API:** `GET /api/deployments/:id/logs/query` (`pstack api deployments logs query`): a
  deployment's lines from Loki, redacted like `/logs`. Viewer and the share `logs` view; `q` and
  `regex` are developer. Default window 1h (168h at most), `limit` 200 (2000 at most). 409 with
  logging off. **A host already on Loki runs `pstack upgrade` first**; until then it answers 503.
- **CLI:** `pstack ssh <hostname>` or `pstack ssh --stack <deployment> --app <service>`: a shell in
  that container through the API's terminal route. Not SSH: no keys, no port. On a terminal: a pty
  (prompt, `^C`, job control, curses, resize). Piped: line mode; end of input closes the shell's
  stdin. Exits with the shell's status.
- **API:** the terminal route gives a pty to a client that offers the `pstack.tty` WebSocket
  subprotocol (`cols`, `rows`; resize as a TEXT frame); an empty BINARY frame closes the shell's
  stdin in line mode. Clients that offer nothing are unchanged. A dropped pty session's shell is
  hung up in the container.

### Changed

- **Logging:** with `--logging loki`, the pstack container joins the control stack's `logs` network
  to read Loki's query API. Loki gets no new route and stays off `preview-ingress`.
  **`pstack logging loki` and `pstack logging off` now recreate the pstack container**: a job
  running during the switch dies. Logging-off hosts render byte-identical.
- **Goldens:** the three `-loki` render cells (pstack's `networks:` line, three comment lines) and
  their three `init-dry-*` transcripts (the compose file's byte count).
- **API:** a write or a WebSocket upgrade with no bearer answers 403 `cross-origin request refused`
  when `Sec-Fetch-Site` is neither `same-origin` nor `none`, or, with that header absent, when
  `Origin` does not name the request's `Host`. The CLI, CI, the SDK and curl send neither header and
  are unchanged.
- **Forwarding:** a host that forwards answers the Down page, and wakes nothing, for a preview request
  that already carries `X-Pstack-Forwarded-By`.
- **Hooks:** a command still running 10 seconds after a cancel, or after bash exits with a child
  holding its output, is abandoned: the job ends and that child may outlive it. A cancelled run
  reports as cancelled, not as a bash that could not start.
- **CLI:** `route`, `forward`, `migrate`, `pull` and `push` refuse `-n` with exit 3. They have no
  dry run and used to run for real.
- **CLI:** `build-image --ui` ignores an exported `PSTACK_IMAGE`, which names the control image. Only
  a typed `--tag` renames the UI image.
- **Login** runs at most four password checks at once; the rest wait. A burst of login requests can
  no longer exhaust the host's memory.

### Fixed

- **API:** a terminal session whose shell is not reading its input ends when the client leaves or
  the server stops (it was held until the shell read or exited). While input is backed up the server
  sends an empty BINARY frame every 2 s.
- **Loki settings:** a step message cut at 300 characters no longer keeps the start of an S3 secret.
- **Settings:** two concurrent `max_jobs` writes leave the live cap equal to the stored one.
- **CLI:** `pstack init` refuses to run when it cannot read `control/.env`, instead of skipping its
  safety check.
- **API description:** `since`, `until`, `timestamps` and `grace` are in `openapi.yaml`, so
  `pstack api` takes them.
- **Jobs:** a job's record turns terminal only once its last transcript line is written and its
  stack is free. A client that waited for a job and at once replaced or deleted the deployment
  could get a 409 "has a job in flight". A cancel that arrives as a job ends answers 409, not
  "cancelled".
- **Deployments:** a rejected replacement spec no longer deletes the stored deployment; the spec is
  checked before anything is written.
- **Sleep:** `sleep.idle` counts a preview's first request as activity. It was ignored, so a
  preview could sleep within a minute of its first visit.
- **Subdomains:** turning a service's subdomains off works when the deployment's spec no longer
  resolves.
- **Secrets:** a step message cut at 300 characters no longer shows the start of a host secret or
  URL password that straddled the cut.
- **CLI:** `pstack ui basic` and `pstack upgrade --ui basic` work on a host running the advanced or
  Hearth UI; init's own guard refused them. `pstack upgrade --ui <mode>` and `--orchestrator <mode>`
  reach the second phase instead of being dropped.
- **CLI:** against a host too old to have a route, `forward`, `route`, `migrate`, `pull` and `push`
  say the host is older than this build instead of `pstack: not found`. An unreadable `control/.env`
  is reported as that, not as a host that never ran `init`. A failed `build-image` shows the end of
  docker's output, where the cause is.
- **Advanced UI:**
  - a deployment page drops Busy or Asleep when the job ends, so Deploy and Verify come back;
  - a partly failed variable import keeps its failure message;
  - the routing editor cannot show one file's contents under another's name;
  - a control container's Restart asks first;
  - a dropped log Follow says so;
  - the Subdomains table clears between deployments;
  - the Config tab counts only named variables.
- **Hearth UI:**
  - a job page whose stream dropped, or opened with a token sign-in, re-reads until the job ends;
  - viewers are not offered Start, Stop, Restart or Shell;
  - a refused role or "Run previews on" change shows the real value again;
  - a failed S3 switch reports beside its button;
  - Jobs search matches the Action column and labels read in sentence case.
- **Both UIs:** a share link opens in a browser signed in to the console. The swarm join token's 403
  says maintainer.
- **Basic UI:** a failed re-read of a followed job no longer marks it failed and stops polling; only
  the API's own 404 does.
- **Client:** `waitForReady` honours a short `timeoutMs` instead of overshooting by up to 30 s;
  `verifyWebhook` reads signature headers from a plain record in any case.

### Internal

- The conformance ratchet fails on any failed test or a file that does not load, and names it. The
  `down` preempts test no longer asserts on two races. `bun run check` runs each suite once. turbo
  rebuilds the binary after an edit to `openapi.yaml` or a scaler preset.
- `.gitignore` and the never-commit gate cover `.dns_token` and `hetzner*.yaml`.
- Release skill: npm is the owner's hand publish (npm no longer accepts the CI token type); an RC
  hand publish passes `--tag next`.

## 0.46.1 — 2026-11-15

### Fixed

- **Subdomain notes and listing.** A `compose.subdomains` entry no service takes is noted in the
  deploy log and `validate` even when no service uses `pstack.routing.*` labels. `validate` says
  what `depth: any` gets on DNS-01 (the first label certified, deeper names HTTP only).
  `GET /api/deployments/{id}/subdomains` also lists spec entries for a service with its own
  traefik labels, so the UIs show every wildcard.
- **Advanced UI:** a refused Subdomains change on a custom route shows on its row, and the
  Subdomains selects wait for a save in flight instead of dropping the pick.

## 0.46.0 — 2026-11-15

### Added

- **Subdomains from the UI.** A custom route gets a Subdomains setting (off, one level, any depth):
  `*.web-checkout.<domain>` for each host it mirrors, no redeploy, kept when the route moves
  (`PUT /api/custom-routes/{name}/subdomains`). A deployment's services with a generated host get
  the same setting, stored on the host so a CI redeploy keeps it and applied on the next deploy
  (`GET`/`PUT /api/deployments/{id}/subdomains`). A service
  the spec's `compose.subdomains` names stays the spec's. Both UIs show both.
- **Forwarding: `pstack forward`.** `pstack forward set <B's API URL> [--via <ip[:port]>]` on host A
  makes A pass every `/api/deployments` and `/api/jobs` request to B, after A's own role check and
  with B's token in place of the caller's, so CI keeps deploying against A while the jobs run on B.
  A visitor request for a preview hostname A does not serve goes to B as well; a stack asleep on A is
  forwarded, not woken. The token is a user token on B, developer or higher, never root, from
  `PSTACK_FORWARD_TOKEN` only. `set` checks B's `/api/auth/me` first and saves nothing on a failure.
  A dial failure is tried 3 times in all (2 s, then 5 s apart), then answers 502 and emits `forward.failed`.
  `X-Pstack-Forwarded-By` stops loops. `GET /api/forward` (maintainer), `PUT`/`DELETE` (admin),
  `pstack api forward …`, and one line on the Control page in both UIs. `pull config` does not carry
  it.

- **`pstack migrate --from <API URL> --to <API URL> [<id>...] [--sleep-source]`.** Copies each
  deployment the target lacks or has older (spec, compose and stored vars, unchanged), then matches
  the source's state: running → `up`, asleep → `up` then `sleep`, down → nothing. A re-run catches
  up. `--sleep-source` is a sleep pass: it copies nothing, leaves the target alone and sleeps each
  running source copy the target holds, so visitors still reaching the source are forwarded. It
  never runs `down`. Tokens from `PSTACK_FROM_TOKEN` and `PSTACK_TO_TOKEN`. Exit 1 when any failed.

- **Two events**: `forward.changed` (`{ to, via }`, both `null` when turned off) and
  `forward.failed` (`{ to, error, attempts }`). Neither carries the token.

- The cutover recipe, and why never to `down` a migrated source copy: usage.md §7f.

- **Worker scaler: `pstack init --scaler on`** (env `PSTACK_SCALER`; `cloud-init` passes it).
  Swarm only. Adds a `scaler` service to the control stack, the same image running `pstack scaler`,
  on a private `scaler` network with pstack, state in `<PSTACK_DATA>/scaler` (0700). Every 30 s it
  reads `/api/signals` and runs at most one OpenTofu 1.13.9 command (downloaded on first start,
  sha256-pinned): it creates a worker when a task is stuck for `insufficient resources` or a
  drained node, or below `min`, and drains, destroys and forgets one it created after it sits empty
  past `grace`. Defaults `min` 0, `max` 3, `cooldown` 5 min, `grace` 15 min; `max: 0` removes them
  all. It acts only on workers it created, never a manager or a worker joined by hand; turning it
  off destroys nothing. `upgrade`, `pstack ui` and `pstack logging` keep it, and an `init` that
  would drop it is refused. Scaler off renders byte-identical; two render cells added.

- **Five built-in presets:** `hetzner`, `aws`, `gcp`, `azure`, `digitalocean`, each with a lock
  file and the firewall its workers need. Custom presets are uploaded as `.tf` files (admin).
  On Hetzner and DigitalOcean, give the manager its own firewall for 80/443 before putting it under
  the preset's: usage.md §7g.

- **`/api/scaler`:** `GET` (maintainer) the settings, which credential keys are set, the last report
  and `enabled`; `PUT` (admin) replaces them. `GET /api/scaler/presets[/:name]` (maintainer),
  `PUT`/`DELETE /api/scaler/presets/:name` (admin). `GET /api/scaler/config` and
  `POST /api/scaler/report` are the scaler's own, root token only. While the scaler owns workers the
  preset and its shared variables answer 409. `pstack api scaler …`. Migration 12 adds
  `scaler_config` and `scaler_presets`; `pull config` does not carry them.

- **A Workers card** on the Control page in Hearth and the advanced UI: settings, write-only
  credentials, `host_id`, the owned workers, the last action and error, services that do not fit,
  possible orphans (with Dismiss), and the custom preset editor.

- **Three events**: `scaler.created` (`{ name, settings }`), `scaler.removed` (`{ name, reason }`)
  and `scaler.failed` (`{ action, error, attempt }`). None carries a credential, the join token or
  `user_data`; Tofu's output is scrubbed, then cut to 20 lines.

### Fixed

- **A swarm deploy of a `compose.subdomains` spec no longer fails** with "invalid interpolation
  format": the generated wildcard rule's `$` anchor is written `$$` in the derived file.
- **Wildcard subdomains** (`compose.subdomains`) get a certificate on DNS-01 hosts: one per
  deployment, and one per custom route. Other modes note why there is none instead of asking Traefik
  for one it cannot order. A subdomains host that is a served domain or a control hostname is
  refused, and an entry that matches no service is noted. `POST /api/tls/redeploy` stamps existing
  deployments.
- **Wake** catch-alls match any depth, so a sleeping stack's subdomain subtree wakes it. `pstack
  upgrade` applies it to the primary and the added domains.
- **`pstack init` on a fresh swarm host** retries the control stack's start once when docker answers
  "network preview-ingress not found": containers starting beside a new overlay's first attachment
  can miss it.
- **Keeping the manager for the control stack works on a real swarm.** `workers` drained the
  manager, and a drained (or paused) node cannot attach plain containers to the overlay network, so
  Traefik and pstack could not start again after a reboot or `pstack upgrade`. `workers` now labels
  the manager `pstack.previews=off`, and every swarm preview carries the placement constraint
  `node.labels.pstack.previews != off`; a preview deployed earlier gets it on its next `up`. The
  CLI also passed `self` to `docker node update`, which refuses it.
  - `pstack init` and `upgrade` turn a drained or paused manager (the Swarm page's "Workers only"
    since 0.44.0) into the label and make it active, and say so.
  - `POST /api/swarm/previews/workers|any` sets it (maintainer), `GET /api/swarm` reports
    `previewsOn`, and both UIs use them. `POST /api/swarm/nodes/<this manager>/drain` is refused
    (409).
  - The worker scaler counts `scheduling constraints not satisfied on N nodes` as stuck when N is at
    most the number of managers, so a manager-only host still gets its first worker.
- **SSO sign-in** no longer redirects to `/<TAB>/host` (a browser reads it as `//host`).
- **`pstack upgrade`, `pstack ui` and `pstack logging`** no longer refuse an http01 host whose
  `.env` names a DNS provider.
- **Signals**: a failed `docker node ls`, `service ls` or `service ps` reads as
  `reachable: false`, not an empty cluster. It no longer raises `empty` or clears `stuck` signals,
  and the node actions answer 409. `signal.cleared` carries the `since` of when the signal was
  first seen.
- **Runtime** answers `reachable: false` when `docker inspect` fails, instead of an empty stack.
- **Login** runs argon2 for an unknown user too, so response time no longer reveals which names exist.
  A stored hash with out-of-range parameters is refused instead of panicking.
- **Config import** skips a user or SSO provider whose role is not one of the four. Expired sessions
  are deleted at sign-in.
- **Deliveries** left `pending` by a restart are marked failed at boot.
- **TLS wildcard** changes re-render the added domains' routers.
- **`pstack validate`** shows the generated host and port for a `pstack.routing.port` service
  (it printed `https://?`). Completion scripts list `completion` once.
- **UIs**:
  - The basic UI's SSO buttons render, and its hints accept a session.
  - The advanced UI's Routing and Registries save with a session.
  - Both UIs show a stopped container's state, not its last health check.
- **Client**: the `notifiers.test`, `specs.put`/`get` and `deployments.get` types match the
  server, and `waitForReady` works with a short `timeoutMs`.
- **`init`** keeps an existing `dns.env` for a DNS provider outside the verified list when no token
  is passed and the provider has not changed, so an upgrade no longer drops the hand-edited credential.
- **`POST /api/tls/redeploy`** skips a compose stack docker does not list (`not running`) instead
  of bringing back a downed stack.
- **Terminal** answers 503, not 404, when docker does not answer.
- **Named specs** may use `${vars.*}` and `${secrets.*}`.
- **`pstack status`** prints why the compose file was rejected instead of `(nothing running)`.
- **`pstack validate`** reads the compose file relative to the current directory, like `up` and `down`.
- **Swarm `down` and `sleep`** report a failed `docker stack rm` as non-fatal instead of OK.
- **Root token** comparison is constant-time.
- **Hearth**: Run again and the bulk actions send the deployment's stored variables; a failed
  refresh says so instead of "Could not resolve this deployment".
- **UIs**: the advanced UI's Danger tab shows a refused action once, and its Control tables keep
  headers aligned; the basic UI fits a 320 px screen and pins Vue 3.5.40 with SRI.
- **Generated files** (goldens moved): the control compose and `.env` comments describe auth
  correctly and name real commands and packages; cloud-init's final message no longer advertises a
  Traefik dashboard; `pstack --help` lists `swarm previews`.
- **`openapi.yaml`**: readiness `timeout` is in seconds; `wait` and `refresh` are documented;
  `putDeployment` lists `specName` and `vars`.

### Removed

- **`pstack api sso provider put`** (`PUT /api/sso/config/{key}`): no handler existed; it always
  answered 404.

## 0.45.0 — 2026-11-02

### Added

- **A reporter on every node: `pstack-agent`.** `pstack init` (and so `upgrade`, `pstack ui` and
  `pstack logging`) runs a small shell script in `docker:29.9.2-cli` (pinned by digest) on every
  machine: a container on this host, plus a global swarm service on every other node. Every 30 s
  it prints the node's disk (the docker data root), `MemAvailable`, load and per-stack CPU and
  memory to its own log, and the control plane reads that log. Workers need nothing new.
  `PSTACK_AGENT_IMAGE` picks another image; it is not read back, so re-export it on every `init`
  and `upgrade`.

- **`GET /api/stats`** (viewer) and `pstack api stats get`: every node's latest report, an hour of
  history, the stacks using it, and the last prune. A node with no report in 2 minutes is
  `stale: true` with `null` readings. Memory only; a restart forgets it.

- **Pressure guards.** A node is in pressure at `pressure_disk_pct` (90) % disk used,
  `pressure_mem_pct` (10) % memory free or below, or `pressure_cpu_load` (2.0) 5-minute load per
  core. While it is:
  - `node.pressure` fires, and `node.recovered` once it is back past the line by 5 points (0.25 for
    load).
  - A full disk gets an emergency prune of unused images, at most once per node every 10 minutes.
  - Memory or cpu pressure sleeps the least recently used idle stack on that node, one per 30 s,
    when it has been unused for `pressure_sleep_idle_min` (30) minutes. A slept stack wakes on
    request like any other.
  - Deploys and wakes are refused when no node has room: the job fails with a `capacity` step,
    `worker-2: disk 94% ≥ 90%`. Down, sleep and verify always run.
  - A stale or missing report is never pressure: no guard acts on it.

- **Scheduled prunes.** Every 6 hours, images and build cache older than `image_prune_after_h`
  (168) hours are pruned on every node. `node.pruned` reports what each node freed. A sleeping
  stack's image can go; its next wake pulls or builds it again.

- **Five settings**: `pressure_disk_pct`, `pressure_mem_pct`, `pressure_cpu_load`,
  `pressure_sleep_idle_min`, `image_prune_after_h`. Admin to change, `0` turns each off. Both
  Settings views edit them.

- **A Stats page in Hearth and the advanced UI** (`/stats`): disk, memory and load per node against
  the thresholds, a pressure badge, an hour's sparkline, the stacks by memory, and the last prune.

### Changed

- **Container logs are capped.** The control stack's services get a json-file cap: Traefik
  `max-size: 10m`, `max-file: "2"`; pstack, the advanced UI, Loki and Grafana `50m` × `"3"`.
  Traefik's own log had grown to 3.6 GB on a host whose disk then filled. With Loki off, every
  preview service without a `logging:` key gets `10m` × `"3"`. Every render golden and init-dry
  transcript changed. Run `pstack upgrade` to apply both to an existing host.

- **Every deploy writes `compose.generated.yml`** with Loki off too, because of that cap, and that
  includes a CLI `pstack up` beside your own compose file. Add `compose.generated.yml` to your
  repository's `.gitignore`.

## 0.44.0 — 2026-10-28

### Added

- **Keep the manager for the control stack.** `pstack swarm previews workers|any`,
  `pstack init --previews-on workers|any` (and `cloud-init`, `PSTACK_PREVIEWS_ON`), and a "Run previews
  on" control on the Swarm page of both UIs. `workers` drains this manager, so every preview lands on
  a worker and the manager keeps only the control stack. Unset leaves it as it is.

- **`dockerd` is protected from the OOM killer.** `pstack init` (and so `cloud-init` and `upgrade`) sets
  `OOMScoreAdjust=-900` on `docker.service` through a drop-in and applies it live, with no restart.
  Traefik and pstack get `oom_score_adj: -500` in the control stack. `PSTACK_NO_OOM_PROTECT=1` skips the
  daemon step; without root or systemd it is skipped with a note.

- **Custom routes: a stable name for a moving stack.** Route `checkout` assigned to deployment
  `pr-123` makes every generated host of its stack answer on a twin, `web-checkout.<domain>` beside
  `web-myapp-pr-123.<domain>`, wildcards included. Point it at the next PR and the links follow, with
  no redeploy: pstack rewrites the reserved Traefik file `pstack-routes.yml` from the new
  `custom_routes` table (migration 10). Assigning a route another deployment holds is a 409 naming
  it; `force` moves it in one call. Forgetting a deployment unassigns its routes; a route host wakes a
  sleeping stack. A later deploy that claims a route host wins it, and the route lists it under
  `blocked` (`GET /api/custom-routes`, `pstack route ls`). `/api/custom-routes` (five routes, viewer to read, developer to write),
  `pstack route ls|create|assign|unassign|rm`, the generated `pstack api custom-routes …`, the
  `route.assigned` and `route.unassigned` events, and a Custom routes section on the Routing page and
  the deployment page of Hearth and the advanced UI.

- **Grafana links on the deployment page.** With Grafana running, Hearth and the advanced UI link a
  deployment's header to Explore on the stack's logs, and each service's logs to that service's,
  over the last hour. Developer and up, never with a stored token or on a share link. The stack link
  names the services the compose declares as well as the running ones, so a stack that is down or
  asleep keeps it: `GET /api/deployments/:id/runtime` gains `declaredServices`, the services the
  compose hands the log driver, read from the file (not on a share link).

### Changed

- **Hearth has its own theme, compact by default.** The new Pstack palette (`@hearth-ui/vue` 0.8.0)
  is the default: 32px controls, 4/10/14 px corners (control, card, panel) and an orange accent, in
  dark and light. A browser still on the old default (Sunset) moves to it once; a picked palette
  sticks. The library palettes keep a density choice, compact by default, with 6/10/14 px corners.

- **The control stack has no memory limits.** Traefik's 512m cap was OOM-killed by a burst of proxied
  requests, and with Traefik down every preview is down; pstack (512m), the UI (128m), Loki (2g) and
  Grafana (768m) are uncapped with it. Run `pstack upgrade` to re-render the control stack on an
  existing host.

### Fixed

- **Grafana follows added domains.** `grafana.<added domain>` answered 404 on a host with Grafana
  on. It now routes and signs in on the domain it was reached on.

- **A cut step message says so.** A hook's first output line past 300 characters ended mid-word in a
  job's steps, with nothing to show it was cut. It now ends in `…`.

## 0.43.0 — 2026-10-19

### Added

- **`--ui hearth`: a third control-plane UI.** `pstack init --ui hearth`, `pstack ui hearth`,
  and `pstack upgrade` serve the Hearth UI
  (`apps/ui-hearth`) on `control.<domain>` in its own container, like `advanced`. The image defaults to
  `pstack-ui-hearth:local` (`PSTACK_UI_HEARTH_IMAGE`); build it with `pstack build-image --ui hearth`
  (the package is published with each release) or `apps/ui-hearth/Dockerfile`. A bare `--ui` still
  builds the advanced image. `upgrade` detects the mode and rebuilds the hearth image;
  `cloud-init --ui hearth` renders the init flag and the image build, as for advanced.
  `@samyx/preview-stacks-ui-hearth` joins the lock-step npm release.
  `GET /api/domains` reports `console` as `hearth`.

- **`services` on `GET /api/deployments/:id/runtime`**: every service the stack has, by name. Under
  swarm a service whose tasks all failed has no entry in `containers` (swarm keeps only the tasks it
  still wants running), so its logs could not be picked in the Logs tab. The advanced UI now lists
  it as "No task running", and clicking it reads its logs.

### Fixed

- **The advanced UI's select no longer throws on an "any" option.** The Logs tab's "All services" threw
  when opened.

## 0.42.0 — 2026-10-06

### Added

- **Tear down and forget.** `POST /api/deployments/:id/down` takes `forget: true`
  (`pstack api deployments down --forget`): one job tears the stack down and, only if the teardown
  finished clean — no failed step, no leak, docker confirming no container is left — forgets the
  deployment. Anything less keeps the record and says why in the job log. Refused (400) with
  `verify: false`, and on any action but `down`. A button on the Danger tab.
- **Every job names its deployment.** Jobs, their 202 stubs and the `job.started` / terminal job
  events carry `deployment` (the id, or `null` for the control plane's own `loki-apply`).
- **Advanced UI: bulk actions on the Deployments list** — a checkbox per row, select-all over what the
  filters show, and Deploy / Verify / Sleep / Wake / Tear down / Tear down and forget. One request per
  deployment; shared deployments are skipped by tear down; the results link each job.
- **Advanced UI: jobs and deployments link both ways.** A job's stack opens its deployment (Control for
  control-plane jobs); a deployment's **Jobs** link opens `/jobs?deployment=<id>`.

### Fixed

- **A preview whose container crashed no longer shows the control plane's UI.** Its hostname falls
  through Traefik's wake catch-all to pstack, which answered with the console (or, for `/api/…`, the
  API). It now answers 503 with a "This preview isn't answering" page that reloads into the preview if
  it comes back. Sleeping and waking stacks keep their own pages.

## 0.41.0 — 2026-10-06

The release candidate made final, plus the fixes from a 0.39.0 host whose routed services sat in
`New` for four weeks. Everything listed under 0.41.0-rc.1 below ships in this release too.

### Added

- **`--ingress-subnet` / `--shared-subnet`** (`PSTACK_INGRESS_SUBNET`, `PSTACK_SHARED_SUBNET`) on
  `init`, swarm only. A new host now creates `preview-ingress` and `preview-shared` as `/16`s
  (`10.250.0.0/16`, `10.251.0.0/16`) instead of docker's default `/24`, which a busy host fills — and
  which swarm, on one 0.39.0 host, filled with addresses it never gave back, leaving every routed
  service stuck in `New` for four weeks. An existing network is **kept** unless you set one of these;
  set and different, `init` re-creates the network, after checking that nothing but the control stack
  is attached (swarm services on any machine included) and stopping with their names if anything is.
  To enlarge an existing host: put its previews to sleep, then
  `PSTACK_INGRESS_SUBNET=10.250.0.0/16 pstack upgrade`. `init` notes a network smaller than the
  default instead of touching it.


- **[`docs/swarm-local-testing.md`](../../docs/swarm-local-testing.md)**: one QEMU VM, three
  docker-in-docker nodes, and ten checks that a single-machine CI cannot run — a real placement
  failure, a real drain, and a node genuinely going down.

### Fixed

- **A task stuck in `New` is reported instead of silently timing out.** Swarm puts the reason only in
  the manager's docker log, so the deploy succeeded, the UI showed `New`, and readiness gave up after
  three minutes without saying why. Readiness now fails a task still `new` a minute in, with
  `never allocated: swarm gave it no address or machine` and the `journalctl` line to run, carried by
  `container.start-failed` and `stack.failed`. `GET /api/signals` lists it under `stuck` with the same
  sentence, so a machine manager does not buy a machine for a network that is out of addresses.

- **A release-candidate tag no longer publishes itself as the latest release.** GoReleaser's
  `prerelease` setting was unset, which means `false`, so `v0.41.0-rc.1` shipped as a full release,
  GitHub called it "latest", and `install.sh` — which falls back to `releases/latest/download` —
  would have handed a release candidate to anyone running the documented install line. That release
  was corrected by hand; `prerelease: auto` now marks any hyphenated tag for itself.

## 0.41.0-rc.1 — 2026-09-20

### Added

- **Node signals, for whatever adds and removes worker machines** (swarm only). `GET /api/signals`
  (viewer) answers the two questions a machine manager has: every node with its task count — a
  worker at `tasks: 0` is one you can take away, with `emptySince` saying since when — and every
  task docker refused to place, carrying docker's own sentence (`no suitable node (insufficient
  resources on 2 nodes)`). Tasks of global services do not count towards a node, and the manager is
  never offered as a candidate: it runs pstack and the axis hooks. Nothing is stored; each call asks
  docker.
- **`signal.raised` / `signal.cleared`**, for receivers that would rather be told: the same fields,
  on the change only, ids `stuck/<service>` and `empty/<node id>`. A restart re-raises whatever is
  still true, so act on the id idempotently. `PSTACK_SIGNALS_TICK_MS` (default 30000, `0` off).
- **`POST /api/swarm/nodes/:id/drain`, `…/undrain` and `DELETE /api/swarm/nodes/:id`** (maintainer),
  one docker command each. Drain before deleting a machine — swarm prefers the emptiest node, so an
  idle worker is where the next deploy lands. The `DELETE` is refused until docker reports the node
  `down`, and never uses `--force`: removing a node that is merely unreachable orphans its tasks.

pstack still creates and destroys no machines, and holds no cloud credential.

**Known issue, not introduced here:** `upgrade.LoggedDeployments` looks for
`<deployment>/compose.generated.yml` and so misses a deployment whose compose file sits in a
subdirectory. `autolabel.GeneratedComposePath` (added here) is the join it should use.

## 0.40.0 — 2026-09-19

### Added

- **`--logging loki` on `init` and `cloud-init`** (`PSTACK_LOGGING`, default `none`). The control
  stack gains a Loki container (`grafana/loki:3.7.7`, 7-day retention, a fixed config at
  `control/loki/config.yaml`) that nodes push to at `https://loki.<domain>/loki/api/v1/push`,
  through Traefik, with basic auth. The push password is 32 hex characters generated on the first
  run and kept in `control/.env` as `LOKI_PUSH_PASSWORD`; `PSTACK_LOKI_PASSWORD` supplies one, and
  there is no flag for it, because argv is readable through `ps`. `init` installs the Grafana Loki
  Docker plugin on the manager and fails if it cannot: under compose every logged service would
  fail to create. `cloud-init --logging loki` puts the flag on the `init` call it writes.
- **`pstack logging loki|off`** switches a host that already exists. Like `pstack ui`, it re-runs
  `init` from the saved state — the token, the DNS token and the push password travel as env — and
  `-n` prints the plan. `off` prints how many deployments still carry the driver: each drops it on
  its next deploy, a sleeping one on wake, and until then its pushes get a 404, which is not retried,
  so stops are not delayed. `pstack upgrade` keeps Loki and its password.
- **Every deployed service without a `logging:` key ships its logs to Loki**, on both
  orchestrators, labelled `service_name=<stack>-<service>`. Whether to inject is read from the
  running control stack's `loki` container, so `pstack up` on the host and the API always agree. A
  service with its own `logging:` (`json-file` counts) is left alone and named in the job log. Every
  option but the URL and the label is a constant: when Loki is unreachable the driver holds a
  node-wide lock while it retries, and only small retries, timeout and backoff keep a `docker stop`
  on that node to seconds.
- **The plugin on new workers, and the nodes without it.** On a logging-on host, `pstack swarm join
  --format script|cloud-config` and `/api/swarm/join` install the plugin before joining, and a
  failure never blocks the join; a worker that joined earlier gets the plugin by running the script
  again. A compose deploy checks the plugin before `up` and fails; the install line is in the job
  log. A swarm deploy names every node without it in the job log. The Swarm page and `pstack swarm`
  flag those nodes with the line to run there. `/api/swarm` gains a per-node `lokiPlugin` (`null`
  when logging is off or docker did not answer) and, when logging is on, `lokiPluginInstall`.
- **`init` refuses a re-run that would drop Loki or mint a new push password** — two new cases for
  the silent-revert guard. A new password would get every running container's pushes refused
  until it is redeployed.
- **Loki settings, on the Control page and the API.** `GET /api/logging` and `PUT /api/logging`
  (maintainer) read and set retention (1–365 days) and chunking: idle period 5–60 min, max age
  30–180 min, target size 512–1536 KiB, encoding `snappy`, `gzip`, `lz4` or `zstd`.
  `PUT /api/logging/storage` (admin) moves storage from the filesystem to an S3-compatible bucket.
  The move is one-way: the bucket gets a schema period from a future UTC date, and after the save
  only the access key and secret change. A save probes the bucket with a signed PUT and DELETE and
  answers 400 when that fails. A save that changes something answers `202 { job }`; an unchanged one
  on an idle host, `200`. The Control page's Logging panel sets retention and chunks for maintainers
  and storage for admins, S3 behind a confirm. The secret is write-only (reads return `secretSet`)
  and lives in `control/loki/s3-credentials` (0600, uid 10001), never in `config.yaml`. Also
  `pstack api logging get|set|storage-set`, and the client's `logging.get|set|setStorage` with the
  `LokiSettings`, `LokiChunks`, `LokiS3`, `LokiLimits` and `LokiStorageInput` types. The settings
  are stored in a new `loki_config` table (migration 9); a config export names them in `skipped`
  (`loki: host-specific — re-enter it on the target`) and does not carry them.
- **The `loki-apply` job.** A save renders `config.yaml.next`, checks it with `loki -verify-config`
  in a throwaway container, swaps it in, restarts only Loki and waits for its health check. A failed
  restart or wait restores the previous files and settings and restarts Loki again, unless that
  would drop an S3 period that starts too soon: then the change is left in place and the job fails
  saying so. A save made while another applies is carried by the next job, never dropped. `verified`
  is `null`; `JobAction` gains `loki-apply`, listed as `Loki settings`. At boot, pstack finishes or
  undoes an apply it died in, and applies again when `config.yaml` differs from the settings.
- **`logging.changed`**, once an apply is ready: `by`, `job`, `changed` (`chunks`, `retention`,
  `storage`, `credentials`), `storage`, `cutover`, `retentionDays`. Never the endpoint, bucket, key
  id or secret.
- **`PSTACK_LOKI_DIR`, `PSTACK_LOKI_READY_TIMEOUT_MS` (300000) and `PSTACK_LOKI_UID` (10001)** on
  `serve`. Without `PSTACK_LOKI_DIR` the directory is `/etc/loki` when it exists, else
  `<PSTACK_DATA>/control/loki`.
- **Grafana at `grafana.<domain>`, with `--logging loki`, signed in with pstack accounts.**
  `init --logging loki` and `pstack logging loki` run `grafana/grafana:13.2.1` beside Loki, with Loki
  as its provisioned datasource. Traefik's forwardAuth asks pstack about every request: a pstack
  browser session becomes a Grafana sign-in, and a pstack sign-out, password change or deleted
  account ends it on the next request. developer and maintainer are Grafana Editors, admin is Admin,
  and viewers are refused (403), because Grafana shows log lines unredacted. There is no Grafana
  server admin and no live tail. The advanced UI links to it for developer and above (hidden when
  the UI uses a stored token), and `/api/health` gains `grafana` on a host running it.

### Changed

- **A compose stack on a logging-on host runs from `compose.generated.yml`** whenever a service
  got the logging block, even with no `pstack.routing.*` labels. With logging off nothing changes.
- **`loki.<domain>` is a control hostname**, on the primary and every added domain, always — with
  logging off too, so it never answers with a waking page.
- **Goldens.** `help`, `help-h`, `no-args` and `unknown-command` were regenerated for the new flag
  and command (`bun gen/goldens.ts`). `golden/host/expected/swarm.json` was edited by hand: every
  node gains `lokiPlugin`, `null` on that logging-off fixture host, which is also why it carries no
  `lokiPluginInstall`. New transcripts: `cloud-init-loki`;
  `logging-loki-dry-dns01-advanced-swarm`; `init-dry-`, `init-`, `upgrade-plan-` and
  `logging-off-dry-` for `http01-basic-compose-loki` and `dns01-advanced-swarm-loki`;
  `swarm-join-script-loki`, `swarm-join-cloud-config-loki` and `swarm-status-loki`. New render cells:
  `http01-basic-compose-loki` and `dns01-advanced-swarm-loki`. The existing render cells, the
  cloud-init goldens and the swarm-join goldens stay byte-identical.
- **`init` keeps `control/loki/config.yaml`.** It writes the file only when it is absent, and a dry
  run prints `[dry-run] keep <path>`. `init`, `pstack upgrade` and `pstack logging loki` no longer
  overwrite settings saved through the API. The file is the API's: a hand edit is reverted by the
  next apply or pstack restart, except that a live schema period is never dropped.
- **pstack mounts `control/loki` read-write at `/etc/loki` in every mode, and Loki gets
  `AWS_SHARED_CREDENTIALS_FILE=/etc/loki/s3-credentials`.** `init` makes the directory in every
  mode, so `pstack logging loki|off` leaves pstack's service unchanged. The next `pstack upgrade`
  recreates pstack once on every host, and Loki where it runs.
- **Goldens (Loki settings).** Regenerated with `bun gen/goldens.ts` for the mount and the env line:
  every `golden/render/control/*/docker-compose.yml` and `golden/cli/init-dry-*.json`, 20 files
  (compose write +25 bytes, +85 with Loki; a `mkdir -p <DATA>/control/loki` line with logging off).
  The control template's row in `golden/facts/yaml-corpus.json` was re-measured on Bun 1.3.12.
  Every other golden, both `loki/config.yaml` cells included, is unchanged.
- **A host with `--logging loki` gains Grafana on its next `pstack upgrade`: 768m more on the
  manager and a download from grafana.com on first start.** Without that egress Grafana starts
  without Logs Drilldown. `init` now pulls `grafana/loki` and `grafana/grafana` before `up`, and a
  host that cannot reach Docker Hub fails at the `requires … image` step, by name, before anything
  is recreated.
- **`grafana.<domain>` is a control hostname**, on the primary and every added domain, always —
  logging off included. A deployment already routed there loses the host to pstack's Grafana router
  (`priority=10000`), and its next deploy is refused.
- **`grafana.` and `loki.` reaching pstack answer plain text, never pstack's UI or API:**
  `503 Grafana is not running.` on the primary domain while Grafana is down; `404 Not found.` on
  `loki.` of the primary while Loki is down, and on an added domain. Before, pstack's login page was
  served there, and a password typed on it would set `pstack_session` on that host.
- **Goldens, for Grafana.** Regenerated with `bun gen/goldens.ts`: the
  `http01-basic-compose-loki` and `dns01-advanced-swarm-loki` render cells (`docker-compose.yml` gains the `grafana` service and
  volume; `grafana/datasources/loki.yaml` is new); `init-http01-basic-compose-loki` and
  `init-dns01-advanced-swarm-loki` (the `grafana` summary line); and
  `init-dry-http01-basic-compose-loki` and `init-dry-dns01-advanced-swarm-loki` (the two
  `requires … image` lines, the datasource `mkdir` and `write`, the compose byte count and the
  summary line). Every logging-off render cell, `golden/host`, and the help, cloud-init and
  swarm-join goldens are unchanged.

### Fixed

- **A preview could claim a control hostname.** A deploy whose `pstack.routing.host` is `control.`,
  `api.` or `loki.` of the primary or an added domain is now refused. For `control.` and `api.` the
  hole predates Loki; for `loki.` it would have handed a preview every node's pushes, password
  included.

## 0.39.1 — 2026-09-14

### Changed

- **The advanced UI states, it does not explain.** Copy across every view is cut to the state and
  the action; explanations that rendered on every visit are gone.

### Fixed

- **Advanced UI accessibility and contrast**, from a cross-discipline interface review, each fix
  verified in a browser. Muted text, the accent button and form-control edges now meet WCAG
  contrast in both themes. Every focusable control shows a focus ring. Dialogs trap and restore
  focus. Errors are announced (`role="alert"`). A blocked button stays focusable and exposes why.
  Tables keep their semantics in card mode. Every target is at least 24×24. And the layout holds
  at 320px.

### Added

- **`--extra-domain` on `init` and `cloud-init`** (repeatable), so a host answers on extra hostnames
  from its first boot rather than only after an API call. The case it exists for is a cutover: the
  domain you actually want still points at the old box, so you stand the new one up with that
  domain as the primary — **its routers exist immediately and start working the moment DNS moves,
  with no pstack change** — and a temporary domain to use meanwhile, dropped from the Domains panel
  afterwards.

  It only ever adds: re-running `init` merges into whatever `/api/domains` already holds, because
  removing a domain someone added through the UI is exactly the silent revert `init`'s guard exists
  to refuse. A malformed one, or the primary named twice, is refused at render rather than at boot.

## 0.38.1 — 2026-08-31

### Fixed

- **An added domain's `control.` served the wrong console on an advanced-UI host.** It pointed at
  the API container unconditionally, so `control.<added-domain>` showed the embedded basic UI while
  `control.<primary>` showed the SPA — the same console with two answers depending on which
  hostname you typed. It now follows the host, detected from the running control stack rather than
  stored, and is re-derived when the control plane restarts, so `pstack ui advanced` heals domains
  added before the switch. `api.` and the wake catch-all still point at the API container, which is
  correct: the SPA calls that hostname rather than being served by it.

## 0.38.0 — 2026-08-31

### Changed

- **`pstack cloud-init --challenge dns01` now refuses without a credential**, where it previously
  rendered a file. Nothing that worked stops working: the file it used to render produced a host
  that wrote an empty `dns.env` and never got a certificate. But a script calling it will now exit
  3 instead of silently emitting that file — pass `--dns-token-file <path>` or set
  `PSTACK_DNS_TOKEN`. See Fixed below.

### Added

- **`pstack <command> --help`, and shell completion.** Every command now has its own page — its
  flags, what it does, and the traps particular to it — instead of one manual that answers
  everything at once. `pstack completion bash|zsh|fish` prints a script for your shell, and each
  one says where to put it.

  Both are generated from one table, so a flag the shell offers is a flag the help describes: a
  completion script that lists something the help does not is the drift nobody notices, because a
  missing completion reads as a shell that needs reloading. A test walks every command and fails
  when one has no page, and another runs each generated script through its own shell's parser —
  which is how the zsh one was caught refusing to parse at all (a command summary contains `<`,
  which zsh read as a redirection).

### Fixed

- **`cloud-init --challenge dns01` rendered a host that could never get a certificate.** The
  generated file emitted `--challenge dns01 --dns-provider …` but carried **no credential**, so the
  host booted, wrote an empty variable into `dns.env`, and answered every ACME order with *"some
  credentials information are missing"*. Its own header made it worse, saying "TLS: HTTP-01, so
  there is no DNS credential anywhere in this file" — on the one file that needed one — because
  that section was static prose regardless of the challenge.

  The credential now travels on the rendered `init` call as `PSTACK_DNS_TOKEN` (from
  `--dns-token-file` or the environment, like `init` itself), the header's TLS and credential
  sections follow the challenge, and **`dns01` with no credential is refused** rather than rendering
  a file whose host boots broken — the same rule an admin password with no account already follows.
  HTTP-01 renders are byte-identical.

## 0.37.0 — 2026-08-31

### Added

- **`--dns-token-file`, and a rule about how inputs are supplied.** Every input control is now
  settable both ways — a flag and an environment variable — so scripting a host does not mean
  discovering which half of a pair happens to be env-only. Secrets are the deliberate exception:
  argv is world-readable through `ps` for as long as a process lives, so a credential takes a
  **path** (`--dns-token-file`) rather than a literal, or comes from the environment or a no-echo
  prompt. Recorded as Go rule 18 in AGENTS.md, alongside the existing `PSTACK_CONFIG_KEY` shape.

- **`init` refuses a re-run that would silently change the host.** It renders the control stack from
  its arguments alone, so a flag left off has always taken that flag's default — a new machine token
  (401s for every CI job holding the old one), a blanked DNS-01 credential (renewal fails weeks
  later), an advanced UI reverted to basic. That shape is the largest single source of upgrade
  incidents this project has had, and it is now refused, naming each change and the flag that
  preserves it.

  Only **omissions** are refused: a flag you spelled is a decision and passes through, a first
  `init` has nothing to compare against, and `pstack upgrade` supplies every value it read back.
  `--force` proceeds anyway.

## 0.36.0 — 2026-08-28

### Added

- **More than one domain per host.** `GET`/`PUT /api/domains` (maintainer; `pstack api tls domains`;
  a **Domains** panel on the Control stack page) adds hostnames the host answers on besides the one
  `init` rendered. Each gets `control.`/`api.` routers and a wake catch-all written to Traefik's
  watched directory — live in about two seconds, with no re-init, no restart and no downtime,
  because a router does not have to come from a container label. The list is **derived from the
  file**, so it cannot disagree with what Traefik serves, and the primary domain stays on the
  container's own labels where no dynamic-config mistake can reach it.

  Moving a deployment is separate and already worked: set `PREVIEW_DOMAIN` in its variables and
  redeploy. The unit of migration is one stack, and rolling back is that same stack. The stored
  wildcard (`dns-persist-01`) must now cover every registered domain — a pair that misses one is
  refused rather than failing in a visitor's browser.

- **A favicon and page metadata**, on all four pages — the advanced UI, the embedded basic UI, the
  public share page and the wake page. One inline SVG mark rather than an asset, because three of
  those ship inside the binary and cannot fetch one. Alongside it: `noindex` on the pages that
  lacked it (an operations console and a link-shared log view do not belong in a search index), a
  `theme-color` matching each page's own background, and Open Graph text on the share page — the
  one page that gets pasted into a PR or a channel, so deliberately generic.

## 0.35.0 — 2026-08-28

### Fixed

- **DNS-01 hosts no longer order a certificate per preview.** The deploy-time probe that reads the
  challenge mode off the running Traefik was never wired in the Go port — its seam defaulted to
  `unknown`, so every per-PR router carried `tls.certresolver=le` even on DNS-01 hosts, where each
  new hostname then ordered its **own** certificate instead of inheriting the wildcard: slow
  issuance (DNS-01 orders run serially, ~30 s propagation wait each), and past ~50 new hostnames a
  week, none at all. HTTP-01 hosts were unaffected (`unknown` errs toward including the resolver,
  which is correct there). If you migrated a host to DNS-01 and redeployed, redeploy the stacks
  again after upgrading — this time the labels really do drop the resolver.

### Changed

- **The wake page was redesigned.** A breathing amber lamp — the sleeping-laptop light — instead of
  a generic spinner: slow breath while waking, quicker once the preview is awake and about to
  answer, a still ember when the wake failed. The hostname is the page's one large element (the
  preview's name bright, the shared domain dimmed), the copy is written for whoever clicked the
  link rather than for an operator, a distinct message covers the busy state, long hostnames and
  long failure notes wrap and scroll instead of overflowing, an elapsed counter appears once the
  wait is real, and `prefers-reduced-motion` stills the breath. Behavior is unchanged: same 503,
  same headers, same polling, failures still quote the container's own reason.

- **Traefik's `mem_limit` is now 512m** (was 256m). An OOM-killed Traefik takes its in-memory ACME
  challenge tokens with it: every in-flight validation then 404s (`Cannot retrieve the ACME
  challenge`), and the failed order still bills the Let's Encrypt rate limit. A busy host with many
  routers sits close enough to 256m for that to happen mid-issuance. Applied to an existing host by
  the next `pstack upgrade` / `pstack init` re-render.

### Added

- **`dns-persist-01` — bring your own wildcard, no init, no restart, no rate limit.** `PUT
  /api/tls/wildcard` (admin; the Control stack page in the UI) stores a wildcard certificate pair
  beside Traefik's dynamic config: every preview inherits it by SNI, per-PR certificate orders stop
  entirely, and a Traefik restart can no longer lose in-flight issuance because there is none. The
  pair is validated (match, dates, that it covers `*.<domain>`), the key has no read path, and the
  mode is **derived from the stored artifacts** — `GET /api/tls` reports it, `DELETE` leaves it.
  Because the mode *is* the artifact, `tls-wildcard.yml` is reserved: the (maintainer-tier) routing
  API refuses to write or delete that name, and `config export` leaves it behind rather than moving
  a pointer without the pair it names.
  `POST /api/tls/redeploy` is the migration loop from the TLS playbook, server-side: every awake
  stack redeploys so its router labels regenerate for the current mode; asleep stacks pick theirs
  up on wake. Renewal is manual for now (PUT the fresh pair; the UI warns under 21 days) — the lego
  sidecar that automates it is designed in `docs/tls-modes-design.md` and not yet built.

- **The control stack has an operator page.** `GET /api/control/runtime` (maintainer; `pstack api
  host control-runtime`; **Control stack** in the UI) shows the control containers with the two
  fields nothing surfaced before: **restart count** and **OOM-killed** — the pair that catches a
  Traefik quietly losing in-flight certificate issuance on every restart while still reporting
  `running`. `POST /api/control/restart` restarts one control service; `pstack` itself is always
  refused, whoever asks — it is the container answering the request. `GET /api/control` is
  unchanged: still the viewer-rank summary, still read-only.

- **The API serves its own OpenAPI document**, unauthenticated, in both formats:
  `GET /api/openapi.yaml` (the file byte for byte — comments and key order intact) and
  `GET /api/openapi.json` (the same content, key order preserved, so a diff between two versions is
  legible). `ETag` is the version; the body changes only when the binary does.

  It is **embedded**, not assembled at runtime: what a host serves is the file that generated that
  host's `pstack api` commands, so the description, the commands and the routes are one artifact
  rather than three that agree until they do not. `pstack api host openapi` fetches it, and the two
  routes are in the document like every other route.

## 0.34.0 — 2026-08-27

### Added

- **`GET /api/probe/<id>` — "is this preview serving?", without a token.** A CI job polling a
  preview's own hostname right after a deploy is often waiting on **that hostname's certificate**,
  not on the app: under HTTP-01 every new stack needs its own, issued on first request. The probe
  asks the same question on a hostname whose certificate has been warm since `init` ran, and answers
  with the container's own status code.

  It is unauthenticated, so it is built to be incapable rather than careful. **No body, ever** — not
  the app's, not an error message; the endpoint cannot become a data feed, which is what
  `docs/secret-exposure.md` exists to remember. No upstream headers, no redirects followed, and the
  path is fixed at `/` rather than taken from the query, which would reach endpoints a preview's own
  middleware protects. **A sleeping stack answers `asleep` and is left asleep**: an unauthenticated
  route that starts a deploy is an unauthenticated deploy. Four probes may be in flight at once; the
  rest are told `busy` rather than queued.

  `x-pstack-probe` distinguishes the app's 503 from `asleep`, `no-target`, `unresolved`,
  `unreachable` and `busy`. `?service=` picks one when a stack publishes several.
  `PSTACK_PROBE=off` removes the route.

- **A token an operator CHOSE can be predeclared in a portable config.** A migration already
  preserved API tokens — they travel as the SHA-256 digests the `tokens` table stores, so scripts
  keep working — but that only covers a document somebody *exported*. A document you **author** may
  now name the token itself (`"token": "pstack_pat_…"` instead of `"tokenHash"`), hashed on apply
  with the same function that mints one, so a rebuilt host comes up holding the credentials your CI
  already has. A row carrying both, disagreeing, is refused rather than guessed at; an export never
  emits a plaintext token (the host does not have one to emit); and `Trusts()` names a plaintext
  token separately, because a digest proves nothing about its author and this proves they hold the
  credential.

  **`PSTACK_TOKEN` is still exactly one value and cannot become a list** — it is also the HMAC key
  share links are signed with, which is what makes rotating it the only way to revoke every
  outstanding link. Per-machine credentials are personal tokens: named, individually revocable, and
  carrying the role of the account they belong to.

- **`pstack api …` — every HTTP route as a command.** Sixty-nine of them, **generated** from a new
  OpenAPI document (`packages/pstack/api/openapi.yaml`) rather than hand-written, so they cannot
  describe a route the server does not serve:

  ```bash
  export PSTACK_API_URL=https://api.preview.example.com PSTACK_TOKEN=…
  pstack api deployments up --id pr-123
  pstack api settings set-max-jobs --value 8
  ```

  Parameters are typed flags validated from the schema, a body is `--data` (or per-field flags when
  the body is flat), `--json` prints the raw response, and a **non-2xx exits non-zero** so
  `pstack api … || rollback` works. `PSTACK_API_URL` has no default — the same refusal
  `pull config` makes — but `--help` needs neither variable.

  The two SSE streams and the WebSocket terminal are deliberately absent: a command runs one request
  and prints the answer, so each would buffer an endless response.

  **The document is load-bearing, not decoration.** `docs/README.md` says the route list lives in the
  code because a doc that duplicates a route table drifts from it — but that rule pointed at
  `api.ts`'s header comment, which was deleted at the Go cutover, so nothing has held the list since
  0.29.0. Now a route with no path in the document fails a test that reads the routes out of
  `routes.go` itself, a path with no route fails the same test from the other side, and CI fails if
  the document moves without the generated file. A rename that would break a command somebody
  scripted is refused by the generator's lock file rather than shipped.

  Cobra owns the `api` subtree and **nothing else**: the rest of the CLI keeps its hand-rolled
  parser, whose usage text is a golden. Viper is not used — `PSTACK_API_URL` and `PSTACK_TOKEN` are
  one lookup each and already have deliberate no-default semantics.

## 0.33.1 — 2026-08-26

### Fixed

- **The concurrency limit could not be changed at all.** The Settings page threw
  `trim is not a function` on the first keystroke and stopped rendering — so 0.33.0 shipped its
  headline setting unusable through the UI. `v-model` on `<input type="number">` replaces the
  string with a NUMBER as soon as the value parses (Vue casts for that input type, `.number`
  modifier or not), and the validation beside the box called `.trim()` on it. The rule now lives in
  a `.ts` with tests: this app has no component harness, so logic left inline in a `.vue` is proved
  by nothing.
- **Docs: two features were labelled with a version that never contained them.** Roles were
  documented as 0.31.0 and shipped in 0.32.0; runtime settings were documented as 0.32.0 and shipped
  in 0.33.0. Both are the same mistake — a section stamped with whatever version was *next* while it
  was being written, left behind when the feature slipped a release — and both told an operator a
  feature existed on a host where it did not. Section anchors moved with the headings.
- **Docs: the job-state list was missing `queued` and `superseded`**, the two states 0.32.0 added,
  in the one line telling a script author what to branch on. A poller written against the older five
  treats `queued` as unrecognised and never terminates on `superseded`. It is now a table saying
  which two states are not final.
- **Docs: `config.exported` and `config.imported` were absent from the event catalogue** — a
  receiver subscribed to everything got a payload with no documented shape. Every one of the 29
  events is now catalogued.
- Docs: `pstack cloud-init --admin-user/--admin-password/--api-token` and the `swarmNotes` a swarm
  submission returns (both 0.30.0) were in `--help` and in no guide. Two dead intra-doc links, and a
  doc index still advertising an npm package that stopped existing in 0.29.0, are fixed with them.

### Added

- **A guide to the two orchestrators** — what `swarm` and `compose` each cost, how the host default
  and the per-deployment override compose, and how to switch an existing host (tear every preview
  down first; the networks change driver). It existed only as five scattered table rows.

## 0.33.0 — 2026-08-26

### Added

- **Runtime settings**, stored on the host and changeable from the UI without a restart:
  - **`max_jobs`** — how many jobs run at once across all stacks. `PSTACK_MAX_JOBS` becomes the
    *default* rather than the authority: precedence is **database > environment > built-in**, so an
    operator who never opens the UI keeps today's behaviour and one who does is not overridden on
    the next restart. The API says which layer a value came from, because "I changed it and it did
    not stick" is otherwise unanswerable. Raising it dispatches waiting jobs immediately; **lowering
    it cancels nothing** — jobs already running finish, and the cap applies to the next dispatch.
    Maintainer and above.
  - **`default_role`** — the role an account gets when `POST /api/users` names none. `viewer` until
    somebody sets it. Admin only, because it is user management by another name.
- **An SSO provider's role is selectable in the UI**, and may be left to **inherit** the host
  default — resolved when an account is provisioned, not frozen when you save.

### Fixed

- **The Sign-on form hardcoded `defaultRole: "admin"` and never rendered the field**, so every
  provider created through the UI sent `admin` explicitly — and explicit is honoured, so the viewer
  default added in 0.32.0 was defeated through the most common path there is. **Check any provider
  you created through the UI.**
- **An inheriting SSO provider is now capped below `admin`.** `default_role: admin` is a reasonable
  choice for `POST /api/users`, and a provider saved from a preset omits its role and carries empty
  allow-lists — and those two individually-sane settings composed into *"any stranger who completes
  the OAuth flow is an administrator"*. To have a provider mint admins, choose `admin` on that
  provider. `POST /api/users` is not capped: it is admin-only, so an admin minting at a level they
  chose is exercising authority they already have.
- The settings write no longer holds the server's global write mutex across a bus emission — raising
  the cap from 1 to 50 would have done fifty SQLite reads under it.
- A config import's pre-write summary said `giving each new account the role ""` for an inheriting
  provider. It now names what inherit resolves to, in the last thing an operator reads before
  accepting a document from somewhere else.

## 0.32.0 — 2026-08-25

### ⚠️ Breaking: a busy stack queues instead of refusing

A stack still runs **one job at a time** — that guarantee is unchanged, and it is why a `down`
cannot delete the database branch an `up` just created. What changed is the second request: it is
now **queued and answered 202**, where it used to be refused with 409.

- **The queue is one deep and the newest wins.** A third request replaces the queued one, so five
  pushes in a minute run the first deploy and then exactly one more carrying the newest spec. The
  replaced job is not forgotten: it reaches `superseded` under its own id, with `startedAt: null`,
  so a script polling the id it was handed always gets an answer.
- **`down` preempts.** It cancels what is running, drops what is queued, and starts immediately —
  a teardown should never wait behind a deploy. Cancelling mid-flight leaves partial state, and the
  transcript says so.
- **`POST /api/deployments/:id/cancel`** stops everything for one stack, running and queued
  together. `developer` and above.
- **`PSTACK_MAX_JOBS` (default 4)** bounds how many jobs run at once across all stacks. Beyond it a
  job waits for a slot rather than failing — twenty PRs deploying at nine in the morning would
  otherwise put twenty `docker compose up` on one Docker socket. There was no global limit at all
  before this.

**If you script against the API**, the 409 you retried on is gone for lifecycle actions. Attaching
to the job you are handed is now always correct, because you are handed one either way. The 409 on
`PUT /api/deployments/:id` stays — replacing a spec mid-job is a different hazard and still refused.

**If you use the SDK, upgrade it.** `waitForJob` decided a job was finished by testing
`state !== 'running'`, which reports **success for a job that has not started** — a CI pipeline
would pass while its deploy sat in the queue. It now waits for an actual terminal state, and
`TERMINAL_JOB_STATES` is exported so callers stop writing that comparison by hand.

New event `job.superseded`, appended to the subscribable list. Do not alert on it: pushing twice in
a minute produces one, and treating it like a cancellation trains people to ignore cancellations.

### ⚠️ Breaking: accounts have roles

Four of them, and every route is gated: **viewer** reads, **developer** owns stacks and
deployments, **maintainer** adds host configuration, **admin** manages people. The `PSTACK_TOKEN`
bearer still outranks all four; share links are unchanged.

**Every existing account is an admin and stays one** — the users table has always defaulted the
column to `admin`, so an upgrade locks nobody out. You opt people *down*.

Two behaviours change for anything scripting the API:

- **`POST /api/users` was reachable by any authenticated principal and always created an admin**,
  because the route passed no role and the insert fell through to `COALESCE(?, 'admin')`. It is now
  admin-only, takes a `role`, and an absent role means **viewer**. A script that wants an admin must
  say so.
- **SSO no longer provisions admins by default.** `defaultRole` filled itself with `admin` — written
  when admin was the only role and left behind when the others arrived. With `allowedEmailDomains`,
  `allowedUsernames` and `requiredGroups` all empty, which is how every preset saves, any stranger
  who completed the OAuth flow was minted a full administrator. It now defaults to `viewer`, and the
  API refuses a `defaultRole` that is not one of the four. **Check your existing providers**: a host
  configured before this release still carries `"defaultRole": "admin"` in its stored config, and it
  is honoured because it is explicit.

Permissions live in one default-deny table (`internal/api/permissions.go`): a route with no entry
requires the root token rather than being open, and a test fails if the router dispatches a path the
table does not name. `GET /api/swarm/join` moved from admin to maintainer. The last admin cannot be
deleted or demoted, root included — a host with no admins and no reachable `PSTACK_TOKEN` is
unrecoverable.

This is coarse, host-wide RBAC: one role per account, no per-stack scope. A developer can deploy
every stack, and still runs arbitrary shell through `up` or a hook. It divides what one trusted team
may do; it does not isolate anyone from anyone.

### Fixed

- **Under swarm, every route claimed "not on the ingress network".** The route target was built
  with a hard-coded `nil` address, so it was empty on every row — and the UI rendered that as a
  confident misconfiguration message about containers that were on the network all along. The
  address now comes from the service's `Endpoint.VirtualIPs`, which is what the Traefik swarm
  provider actually dials and which the manager knows for tasks on any node. Where it genuinely
  cannot be determined, the API says which of three things is true — no port declared, not on the
  ingress network, or address not known from this node — instead of guessing.
- **A waking preview served the pstack dashboard on its own hostname.** The sleep record clears the
  moment `up` reports OK, but nothing is listening yet; from that moment the request stopped looking
  "asleep" and fell through to the rule that serves the embedded UI for any non-`/api/` path. The
  waking page now persists until the deployment is actually serving, and a wake that fails ends at
  its failure page rather than spinning.
- **Tables no longer drift or overflow.** The cause was never cell widths: `.panel > table` used
  `display: block` for overflow, which collapses column sizing, so `thead` and `tbody` were each
  restored to `display: table` — two separate table boxes, each sizing columns from its own content,
  with no mechanism to agree. Tables now scroll inside a wrapper and keep one column model, with
  declared column widths, a minimum width per table, and long values clipped or wrapped by
  intention rather than by accident.

### Added

- **Findings are a button, not a wall.** The "worth checking" list opens in a modal, with the count
  and worst severity on the trigger so a warning still announces itself.
- **Variable lists import and export `.env`, CSV and TSV.** Round-trips values containing `=`, `#`,
  quotes, newlines and leading spaces. An export never emits a masked secret as though it were a
  value.

## 0.31.0 — 2026-08-25

### Added

- **Multiple simultaneous SSO providers.** `sso_config` (one row, `CHECK (id = 1)`) becomes
  `sso_providers`, keyed by an operator-chosen slug; the migration carries an existing provider over
  under a derived key (`github`/`gitlab`/`bitbucket`/`custom`, or `oidc`) and every existing login
  keeps working — link identities stay keyed by issuer/preset, never the slug, so nobody is
  re-linked. `GET /api/auth/sso/start?provider=<key>` picks one; with a single enabled provider the
  parameter stays optional, so old bookmarks hold. The config API is keyed
  (`PUT /api/sso/config` with `key`, `DELETE /api/sso/config/<key>`); a key-less PUT with at most
  one provider keeps working for scripts. The login page shows one branded button per provider.
- **Presets grew up.** Google, Microsoft, Okta, Auth0 and Keycloak join GitHub, GitLab and
  Bitbucket. Every preset now carries a setup walkthrough — where to create the app, the callback
  URL to paste (shown with a copy button), which scopes and why. Template presets
  (`https://login.microsoftonline.com/<tenant-id>/v2.0`) refuse to save with the placeholder intact;
  Microsoft is tenant-specific on purpose, because the `common` discovery document publishes a
  literal `{tenantid}` as its issuer, which `iss` validation rightly refuses.
- Config exports now carry **every** provider (`ssoProviders`); a 0.30.0 export with the old
  single `sso` object still applies, filed under the derived key.

### Fixed

- **`?timeout=` on `up`/`readiness` no longer silently shortens the watch.** An unusable value
  (0, negative, not a number) now defers to `PSTACK_READINESS_TIMEOUT_MS` instead of a hardcoded
  180s, and the deadline is floored at 5s — a 1-second "deadline" used to fire `stack.timedout`
  at every notifier for a deploy that succeeded.
- **A one-shot's row in the runtime table carries `"job": true`** and the UI shows a one-shot badge
  instead of Start/Stop/Shell buttons that could only ever fail — the row is synthesised from the
  swarm *service*, so container verbs have nothing to act on. When a job's progress column cannot
  be parsed, a warning finding now quotes the raw text instead of the stack silently never settling.
- `PSTACK_READINESS_RESTART_LOOP` (the crash-loop threshold, worth raising on swarm hosts where
  dependents legitimately restart while a database converges) is now in `--help` and the docs.

## 0.30.0 — 2026-08-25

### Fixed

- **Container logs in swarm mode never worked, in two separate ways.** The command carried
  `--no-color`, which is a `docker compose logs` flag — `docker service logs` answers an unknown
  flag with a usage dump instead of logs. Underneath it, the whole-stack FOLLOWED form emitted
  `… & ; done`, and `&` is itself a command terminator, so bash never parsed it: live tailing of a
  whole stack has been failing since the feature shipped. Both assertions that should have caught
  this compared the command to a string someone wrote down; the tests now check that every flag is
  one `docker service logs` accepts and that every form survives `bash -n`.
- **The runtime container table mislabelled every swarm row.** The header rendered
  `Service, State, Node` while the body rendered `service, node, state`, so under swarm — the only
  mode where that column exists — every column sat one place to the left of its heading. Swarm rows
  also never got a preview link (routes name the service, the table matched the task name), and the
  long task name now shows as `slot.task` with the full name on hover.
- **A cloud-config credential containing `{{…}}` was silently rewritten.** Values are placed by
  ordered substitution, so a `{{PSTACK_VERSION}}` inside a password survived until that marker was
  replaced and the host booted with the version string as its password. Every credential is now
  refused if it contains `{{`. The hole already existed for `--password`.

### Added

- **`pstack cloud-init --admin-user/--admin-password/--api-token`** — the first UI account and
  `PSTACK_TOKEN` can be set from the cloud-config instead of read back over SSH. `init` writes the
  admin pair into `control/.env`, where the control compose template already expected them: until
  now `${PSTACK_ADMIN_USER:-}` interpolated to nothing on every host, so the account never appeared.
  Neither credential is ever logged, and the file's SECRETS header names whatever it actually
  carries.
- **Submitting a compose file under swarm now reports what swarm will change about it.** `PUT`
  returns `swarmNotes`, produced by the same conversion the deploy runs, and the submit page shows
  them. A `depends_on:` that swarm ignores was previously mentioned only in the deploy transcript,
  after the container had already not waited.
- **`pstack pull config` / `pstack push config`** — a portable, sealed export of everything that is
  not per-PR: accounts (argon2 hashes, so logins keep working), API tokens, host vars including
  secrets, notifiers including theirs, the SSO provider, registry logins, routing files and named
  specs. Deployments, sessions and delivery history are deliberately excluded — restoring those into
  a different host is wrong, not merely useless.

  The file is sealed with scrypt + AES-256-GCM under a passphrase from `PSTACK_CONFIG_KEY` or a
  no-echo prompt; there is no flag, so it never reaches `ps` or a shell history. The API egresses
  plaintext over authenticated TLS and the CLI seals locally — sealing server-side would mean
  sending the passphrase to the server. Export is **root-token only**, not an admin session, because
  a credential dump reachable from a cookie is one XSS away from being taken; it emits an event, so
  it is never silent. Apply creates and never updates or deletes, so it is idempotent and a hostile
  file can add but never repoint.

  `pstack cloud-init --config <file>` embeds it; `--config-url <url>` fetches it at boot. The
  generated SECRETS header states which was used and what it does and does not protect: with
  `--config` the payload and its key both live in instance metadata, so the seal protects the file
  everywhere except the box it is provisioning.

- **SSO sign-in rules: `allowedUsernames` and `requiredGroups`.** Username globs are matched
  case-folded against the provider's username; group membership is read from a per-preset endpoint
  (`/user/orgs` on GitHub, `/groups` on GitLab) and matched exactly. Both fail closed, and a group
  rule is refused **at save time** unless the configured scopes can actually read that endpoint —
  because without `read:org` GitHub returns private org memberships as *invisible*, which would
  lock out legitimate members with no diagnostic anywhere. A membership that cannot be determined is
  refused with a different message than one that is absent: a revoked scope and a non-member are
  different problems with different fixes.

## 0.29.0 — 2026-08-23

### ⚠️ Breaking: runtime — pstack is one static Go binary

The control plane is now a Go program, released as `pstack_{linux,darwin}_{amd64,arm64}` on
[GitHub Releases](https://github.com/samishal1998/preview-stacks/releases) with an `install.sh`
that verifies the checksum. `@samyx/preview-stacks` on npm is deprecated and stops at 0.28.0. The
client SDK (`@samyx/preview-stacks-client`) and the advanced UI (`@samyx/preview-stacks-ui`) are
unchanged and still on npm.

**It is a drop-in replacement.** The registry files, the SQLite database (every argon2 hash keeps
verifying), `control/.env`, `control/dns.env` and the rendered control compose are read unchanged;
the HTTP contract is byte-identical, so the UI and the client SDK work as they are; every CLI
flag, usage line and exit code is the same. This was proven, not asserted: a black-box conformance
suite (`packages/conformance` — 214 tests, 80 exact CLI transcripts, a complete host fixture) graded
the Go binary against the TypeScript reference until the two answered identically, and a
differential runner replayed nine API scenarios on both over one data path — including the docker
argv each issued — until the traces matched step for step. The three remaining wording differences
are listed in `docs/port-status.md`.

**The one-time move**, on a host provisioned before 0.29.0 (first upgrade to 0.28.0 if you are
older; its `pstack upgrade --to 0.29.0` prints exactly this line and exits 3):

```
curl -fsSL https://github.com/samishal1998/preview-stacks/releases/download/v0.29.0/install.sh | sh && pstack upgrade --resume
```

Rollback: `docker tag pstack:local-previous pstack:local && docker compose -p pstack-control -f <PSTACK_DATA>/control/docker-compose.yml up -d`.

What changes around the binary:

- **The control image carries no JavaScript runtime.** It is `debian:bookworm-slim` + `bash`,
  `ca-certificates`, `curl`, the docker CLI and compose plugin, and the binary. **Axis hooks run
  inside that container**: a hook that called `bun`, `bunx`, `node`, `npm` or `npx` must bring its
  own — grep your specs before the hop. The previous image (`oven/bun:1`) also lacked `curl` and
  `ca-certificates`; those are new.
- **`pstack build-image`'s generated Dockerfile installs this version with the release's own
  `install.sh`** instead of `bun add`ing a package — an empty build context, so the host needs
  nothing but docker, and it works from macOS since the build runs Linux. It does need the release
  to be reachable at build time; `PSTACK_BINARY=<path>` copies a local binary in instead (an
  unpublished build, or no network). The `-previous` retag is unchanged, and the advanced UI image
  still fetches `@samyx/preview-stacks-ui` from npm inside the build.
- **`pstack upgrade`'s first phase is the installer** (`PSTACK_VERSION` pinned, into the directory
  the running binary lives in), then the unchanged `pstack upgrade --resume`.
- **`pstack cloud-init` renders the installer instead of the Bun install block**; re-render saved
  cloud-configs before provisioning a new host. The distro list and everything else is the same.
- **`go install github.com/samishal1998/preview-stacks/packages/pstack/cmd/pstack@latest`** works.
- There is no importable library; the programmatic surface is the HTTP API.

### Fixed (strictly tighter; not observable from a correct client)

- `PUT` and `DELETE` on a deployment hold the stack's job lock across their check-then-act, so a
  lifecycle `POST` racing them gets the ordinary 409 instead of a window.
- The job stream, opened between a job's last line and its end, now sends `done` immediately
  instead of hanging (the reference could miss the end between `GET` and subscribe).

### Known wording deviations from 0.28.0

- A malformed `%` escape in a path is `400 text/plain` from the HTTP stack, where 0.28.0 answered
  `500 {"error":"URI malformed"}`.
- A YAML parse error on a routing file carries the Go parser's message after `not valid YAML: `.
- A notifier delivery that cannot connect stores Go's sentence (`dial tcp …: connection refused`)
  where Bun said `Unable to connect. Is the computer able to access the url?`.
- String orderings of routing files and registries are byte order, not locale order.

## 0.28.0 — 2026-08-22

The **last TypeScript release**. From 0.29.0 pstack is a single static Go binary released on GitHub
(`github.com/samishal1998/preview-stacks`), and this release is the bridge to it: nothing here
changes how a host behaves, and everything here is what the hop needs.

### Fixed

- **`pstack upgrade` no longer blanks the DNS-01 credential.** `init` rewrites `control/dns.env`
  from `PSTACK_DNS_TOKEN` on every run, and `upgrade` — whose whole purpose is "read back what init
  decided so nothing rotates" — never carried it. On a dns01 host the Cloudflare/Hetzner token was
  zeroed, Traefik recreated with no credential, and the wildcard's renewal failed silently weeks
  later. `readControlState` now reads the token back from `dns.env` and the re-init step receives
  it; the dry-run plan says `(with the existing PSTACK_TOKEN and PSTACK_DNS_TOKEN)`.
- **`pstack build-image` keeps the image it replaces** as `<tag>-previous` (`pstack:local-previous`),
  so a build that comes up unhealthy after `init` recreates the stack has a one-line rollback:
  `docker tag pstack:local-previous pstack:local && docker compose -p pstack-control -f <PSTACK_DATA>/control/docker-compose.yml up -d`.

### Added

- **`pstack healthcheck`** — one GET against `/api/health` on `PSTACK_PORT`, exit 0 or 1. The three
  Dockerfiles' `HEALTHCHECK` lines call it instead of carrying a `bun --eval` one-liner each, so the
  check depends on nothing but the binary. `init` blocks on this verdict, and Traefik drops every
  router on an unhealthy control container (the wake catch-all included), so it stays boring.
- **`serve` tuning knobs** for a harness that drives the real process black-box:
  `PSTACK_READINESS_POLL_MS`, `PSTACK_READINESS_TIMEOUT_MS`, `PSTACK_SSO_STATE_TTL_S`,
  `PSTACK_SSO_DISCOVERY_TTL_S`. Unset means the default; a host never needs them.
- **`pstack upgrade --to 0.29.0` (or later) refuses** and prints the one-time hop instead of handing
  a version npm never gets to `bun install -g`:
  ```
  curl -fsSL https://github.com/samishal1998/preview-stacks/releases/download/v0.29.0/install.sh | sh && pstack upgrade --resume
  ```
  `--resume` is never refused by version — it is phase 2 of that hop.

## 0.10.0 — 2026-07-30

### ⚠️ Breaking: the API now requires authentication on every route

Reads included. To upgrade an existing host:

1. **Create the first account.** Set `PSTACK_ADMIN_USER` / `PSTACK_ADMIN_PASSWORD` and re-run
   `pstack init` (the control compose now passes them through), or once the stack is up:
   ```
   curl -X POST https://api.<domain>/api/auth/bootstrap \
     -H "Authorization: Bearer $PSTACK_TOKEN" -H 'content-type: application/json' \
     -d '{"username":"you","password":"…"}'
   ```
2. **Re-run `pstack init`** regardless — the control stack gains a `${DATA_DIR}/db` mount (the SQLite
   home) and the admin-env passthrough. `init` is idempotent.
3. **CI is unaffected.** `PSTACK_TOKEN` stays valid as the machine credential on every route; nothing
   in a pipeline changes. For finer-grained access, mint a personal token in the UI.

### Added

- **Accounts, sessions, and personal API tokens**, backed by `bun:sqlite` (`<dataDir>/db/pstack.db`,
  0600 — one file, so "back up the host" stays "copy the directory"; the deployment registry remains
  the file-based cache-of-intent it was). Passwords are argon2id via `Bun.password`; sessions and
  tokens are stored as SHA-256, never plaintext — a database read is not a session hijack.
- **Three ways to authenticate**, mirrored in both UIs:
  - a **session cookie** from username/password login — httpOnly, and the only form a browser can
    attach to `EventSource` and (soon) `WebSocket`, which is *why* sessions are cookies;
  - a **personal token** (`pstack_pat_…`), shown once, for scripts that should not hold root;
  - **`PSTACK_TOKEN`**, unchanged, as the root/machine credential.
- Login page + auth guard in the advanced UI; a sign-in row in the basic UI. A signed-out visitor is
  redirected to `/login` carrying their destination, and told how to bootstrap when no account exists
  yet (a dead login form with no way to make the account is the worst version of that page).

### Security

- **This resolves `docs/secret-exposure.md`.** Job outcomes carry captured credentials *by design*
  (`outcome.outputs` is the inter-axis env channel), so the previous "reads are open" posture was a
  credential feed to anyone who could reach the port. Every data route is now behind the gate; the
  firewall/tunnel guidance becomes defence in depth rather than the only barrier.
- Bootstrap is honoured **only while no account exists**, so a leaked compose file carrying the admin
  env pair cannot mint admins later. Wrong-password and unknown-user return an identical refusal (no
  username oracle). The last account cannot be deleted.

## 0.9.0 — 2026-07-30

### Added

- **`pstack cloud-init --distro ubuntu|debian|fedora|suse|arch|alpine`** (default ubuntu). What
  actually differs per distro is smaller than it looks — how Docker is installed and how its service
  is enabled — so a distro is a table row in the generator, not a second template:

  - **ubuntu / debian / fedora**: Docker's own repositories (the vendor-recommended path). Fedora
    downloads the `.repo` file directly instead of using `dnf config-manager`, whose flag syntax
    changed between dnf4 and dnf5.
  - **suse / arch / alpine**: the distro's own packages — Docker publishes no repository for these.
    Because their compose package may ship a standalone `docker-compose` binary rather than the CLI
    plugin (and pstack shells out to `docker compose`, the plugin form), every render carries a
    plugin-symlink fallback.
  - **alpine**: OpenRC (`rc-update add docker boot`) instead of systemd, and `bash` + `sudo` added to
    the package list — the file's own runcmd lines depend on both and the base image has neither.
  - suse/arch/alpine renders carry a **DISTRO NOTE in the file itself** (cloud-init support varies by
    image, musl, distro-repo Docker) — the file is what gets saved and reused; a terminal warning
    scrolls away.

### Fixed

- **The generated cloud-config now pins bun and pstack** to the versions that rendered it
  (`@samyx/preview-stacks@<version>`, `bash -s "bun-vX.Y.Z"` — the same stamp-own-version pattern the
  generated Dockerfiles use). Unpinned, a saved file reused months later installed whatever was
  latest that day — a control plane the rest of the file was never written for. To be precise about
  the exposure: a machine *restart* never re-runs `runcmd` (cloud-init is once per instance); the
  risk is **re-provisioning from a saved copy**. Docker is deliberately left repo-latest — the
  distro's security updates are wanted, and the file says so where the decision lives.

## 0.8.0 — 2026-07-30

No host change needed. Upgrade the CLI, rebuild the images.

### Added

- **Logs for one container.** `GET /api/deployments/:id/logs?service=<name>` narrows to a single compose
  service, and the Logs tab gets a picker. On a stack with a chatty sidecar the interleaved output is
  unreadable and the lines you want are already past the tail — narrowing spends the whole tail on the
  service you care about. The picker is built from what is actually **running** rather than from the
  compose file, because a declared-but-never-started service has no logs and offering it would produce
  an empty pane that reads like a bug. The service name is validated against compose's own alphabet
  before it reaches a shell, and shell-quoted after that.

- **Duplicate a deployment** — `/submit?from=<id>`, reachable from a deployment's Overview. Copies the
  spec, the compose file and the variables into a **new** submission with an empty id, so nothing is
  written over.

  With a guard, because duplicating has one sharp edge: copy a spec whose `stack:` is a literal and two
  records drive the *same* compose project — `down` on either stops the other's containers and `verify`
  on either reports the other's leaks. Two defences: the form says so before you submit, and the server
  independently resolves every other deployment and reports `stackSharedWith` on a new submission. It is
  a **warning, not a refusal** — it can be deliberate, the check cannot know, and refusing over a guess
  would be worse. Absent rather than `[]` when there is no clash, so "checked and clear" cannot be
  confused with "not checked".

### Fixed

- The Logs tab's service picker never appeared: its watcher ran `immediate` and touched a `const`
  declared further down the file, which is a temporal-dead-zone `ReferenceError` during setup — so the
  whole tab failed to render, not just the picker. It also now waits for the *resolved* deployment
  rather than only the id, since the tab mounts before the parent has resolved it.

## 0.7.1 — 2026-07-30

### Fixed

- **`PREVIEW_DOMAIN` is now the variable generated hostnames read.** `compose.subdomains` (0.3.0) and
  the generated labels (0.6.0) looked only at `DOMAIN` — which is the **control stack's** variable,
  written to `control/.env` to interpolate the control compose file, and carried into the *deployment
  spec* surface by mistake. Every example, doc, the skill and the basic UI in this repo use
  `PREVIEW_DOMAIN`, so a spec copied from `examples/preview.yml` was refused with "needs a domain to
  anchor its rules to".

  `DOMAIN` is still accepted, so a spec written against 0.3.0–0.7.0 keeps working. Precedence, most
  specific first:

  1. `PREVIEW_DOMAIN` declared by the spec's own `env:`
  2. `DOMAIN` declared by the spec's own `env:`
  3. ambient `PREVIEW_DOMAIN`
  4. ambient `DOMAIN`

  **A declaration beating an ambient value is the part that matters.** A spec's `env` is seeded from the
  whole process environment before its own `env:` is layered on, so a stray exported `DOMAIN` could
  otherwise anchor every generated hostname — silently, on the wrong domain, producing a router that
  deploys and never matches. `DOMAIN` is generic enough for that to happen by accident; `PREVIEW_DOMAIN`
  is not, which is the other reason it is preferred.

  Both set and disagreeing is a **warning**, not an error: an ambient `DOMAIN` beside a declared
  `PREVIEW_DOMAIN` is a normal accident and refusing to parse over it would be hostile. `validate`
  prints it and names which one was used.

- Docs, the minimal example and the label snippet in the UI corrected to `PREVIEW_DOMAIN`; the two
  error messages now name it and say `DOMAIN` is a legacy alias.

## 0.7.0 — 2026-07-30

### ⚠️ Upgrading an existing host

**Re-run `pstack init`** if you pull from a private registry. The control stack now mounts a
`DOCKER_CONFIG` directory into the API container, which is where the credentials live. `init` is
idempotent. Until then the Registries page reports the directory as not writable and says so.

### Added

- **Private registry credentials** — a *Registries* page over `GET /api/registries`,
  `PUT|DELETE /api/registries/:host`.

  The answer to "are the daemon's creds mounted" was **no**, and the reason it matters is
  counterintuitive: **an image pull is authenticated by the client, not the daemon.** `docker pull`
  reads its *own* `config.json` and hands the credential over in an `X-Registry-Auth` header; the daemon
  never consults the client's config. pstack shells out to compose from *inside* the control container,
  so a `docker login` on the host writes a file that client cannot see — and a private image fails with
  `pull access denied` on a host that is demonstrably logged in, with nothing in the error pointing at
  why.

  The control stack now mounts `<DATA_DIR>/control/docker` → `/docker-config` with `DOCKER_CONFIG` set.
  Add credentials from the host (`docker login --config <DATA_DIR>/control/docker <registry>`) or over
  the API — both land in the same file.

  **On demand, with no restart:** the CLI re-reads `config.json` on every invocation, so a credential
  added now applies to the next pull. Nothing to recreate and no cache to bust.

  **Write-only.** A `config.json` entry is `base64("user:password")` — reversible, not encrypted — so
  there is no read path for it anywhere in the API. `GET /api/registries` returns hostnames and
  usernames only, and nothing in `src/registries.ts` can return a password. The file is written `0600`
  and atomically, because compose may read it at any moment and a truncated config parses as *no*
  credentials.

  Two traps handled explicitly:

  - **Docker Hub's key is `https://index.docker.io/v1/`**, not `docker.io` — a credential stored under
    the friendly name is silently never used for `nginx:alpine`. Every alias normalizes to the canonical
    key on the way in *and* on the way out, so you can delete what you created.
  - **Credential helpers do not transplant.** A `config.json` copied from a laptop usually carries
    `credsStore: "desktop"` and **no** `auths`, the secrets being in the OS keychain. That binary does
    not exist in the container, so pulls fail with `error getting credentials` while an empty `auths`
    looks like the cause. Helpers found in the file are reported, and the UI says they will not work.

- `docs/control-plane.md` §4c covers all of the above.

### Fixed

- `init` applies an explicit mode to the credential directory rather than relying on `mkdir`'s, which is
  masked by the process umask — a 0700 request could land as 0755 on a directory holding credentials.

## 0.6.0 — 2026-07-30

No host change needed. Upgrade the CLI, rebuild the images.

### Added

- **`pstack.routing.port` — pstack generates the Traefik labels and network wiring.** A reachable
  preview service needed four labels and two network declarations, all boilerplate differing only by
  name and port, and every one with a silent failure mode. Now:

  ```yaml
  services:
    app:
      image: nginx:alpine
      profiles: [app]
      labels:
        - pstack.routing.port=80              # the port INSIDE the container
        # - pstack.routing.service_name=web   # optional; defaults to the compose service name
        # - pstack.routing.host=…             # optional; overrides the convention
  ```

  generates `traefik.enable=true`, `traefik.docker.network=preview-ingress`, the router rule for
  `<name>-<stack>.<domain>`, the entrypoint, `tls`, the `loadbalancer.server.port`, the wildcard router
  when `compose.subdomains` names that profile, and the networks — on the service *and* at the file
  root, with `external: true`.

  `tls.certresolver` is included **only** when the host is not DNS-01, read from the running Traefik's
  own flags rather than a setting, so the generated labels cannot disagree with the host they land on.
  The stack is in every router and service id because Traefik's namespace is global across the daemon.

  **It never overrides you.** A service with *any* `traefik.*` label is left completely alone — labels,
  networks and all. The presence of your own label *is* the opt-out; there is no flag to remember. A
  service with neither kind of label is also left alone, because a database should not get a hostname.

  **A derived file, not an overlay.** pstack reads the submitted file and writes a complete
  `compose.generated.yml` beside it — your file is never modified. An overlay would put Compose's merge
  semantics for list-form `labels` in charge of whether *your* routers survive a merge, and getting that
  wrong deletes them silently. The derived file is **JSON**, which is valid YAML 1.2 and what every
  parser agrees on; emitting YAML would mean trusting a stringifier's quoting to match Go's parser on
  values like `` Host(`app.example.com`) `` — a mismatch that would only surface on your host.
  Regenerated on every compose subcommand, so `up` and `down` cannot disagree about a router's name.

- `pstack validate` prints the hostname and container port it would generate per service — pstack
  derives the hostname, so seeing what it derived is how a wrong `DOMAIN` is caught before Traefik
  silently never matches.
- **`examples/docker-compose.minimal.yml`** — the same stack as the hand-written example with the
  boilerplate gone, including a `postgres` that is deliberately *not* routed.

### Changed

- `Runner` now exposes its `cwd`. Compose needs it to find the submitted file and write the derived one;
  the alternative was threading a `dir` argument through `up`/`down`/`verify` and four compose helpers.
- A dry run writes no derived file — a dry run must have no side effects.

## 0.5.0 — 2026-07-30

No host change needed — 0.4.0's `pstack init` is enough. Upgrade the CLI, rebuild the images.

### Added

- **`Containers & routes` tab on a deployment** (`GET /api/deployments/:id/runtime`) — the tab that
  answers "the hostname does not work", which nothing here could answer before. The registry knows
  what you *submitted* and the logs know what the container *says*; the reason a request 404s is in
  neither. It is in the container's Traefik **labels**, which pstack writes none of and until now read
  none of, so the answer was always "SSH in and run `docker inspect`".

  Shows containers with their state, health, **container-internal ports**, networks and ingress IP;
  and a routing table whose `forwards to` column is the address Traefik actually assembled —
  `<ingress-ip>:<port>`. That column *is* the URL→port mapping, and a missing half shows as
  "no port declared" or "not on the ingress network" instead of being inferred.

  Each of the five rules in `examples/docker-compose.preview.yml` became a finding, so the prose
  nobody re-reads is now on the page:

  - **no Traefik labels at all** → nothing routes here, with the four labels needed;
  - **labels but no `traefik.enable=true`** → the host runs `exposedbydefault=false`, so Traefik
    ignores the container entirely and the hostname 404s silently;
  - **on `<project>_preview-ingress` instead of `preview-ingress`** → the compose file is missing
    `external: true`; the container is healthy and unreachable and every listing looks correct;
  - **several networks and no `traefik.docker.network`** → Traefik has to guess which to dial;
  - **`tls` with no `certresolver` on an HTTP-01 host** (and the inverse on DNS-01) → the route exists
    and the handshake fails. The challenge mode is read from the running Traefik's own flags, so the
    check cannot disagree with the host;
  - **a router name declared by two containers** → Traefik's router namespace is global across the
    daemon, so they overwrite each other and one hostname serves the wrong container. That one cannot
    be seen from a single deployment, so the check reads every container on the host.

- **The Routing page shows live routes**, from container labels, above the config files. Previously it
  showed only Traefik's *file* provider — so a deployment could go up, its hostname appear, and
  nothing on the page called "Routing" would change. Per-PR routers are the *docker* provider; both
  are now on the page, and each live route links to its deployment.

- `docs/control-plane.md` §4a spells out how a URL reaches a port — including the step that surprises
  people: Traefik does **not** resolve `service_name:port` over compose DNS. Its docker provider reads
  the container's IP on `preview-ingress` and dials `<ip>:<container-port>`, which is why the ingress
  attachment matters, why the port is the internal one, and why publishing a host port does nothing
  for routing.

### Security

- `docker inspect` returns `Config.Env` — the container's whole environment, where database passwords
  live. Nothing in the new code passes an inspect payload through: fields are picked out by name, only
  `traefik.*` labels are kept, and their values go through `redactText` (a
  `middlewares.*.basicauth.users` label is a credential too). A test plants a secret in `Env` and
  asserts it appears nowhere in the response.

### Notes

- "Docker did not answer" stays distinct from "nothing is running" throughout: `reachable: false` with
  no findings invented from an absence. Collapsing those is how a UI reports a live stack as torn down.

## 0.4.0 — 2026-07-29

### ⚠️ Upgrading an existing host

**Re-run `pstack init`.** The control stack now mounts Traefik's dynamic-config directory into the API
container, and that mount is what the routing editor needs. `init` is idempotent; it rewrites the
compose file and recreates the control containers. Until you do, the API reports the directory as
`writable: false` and the UI says exactly that, rather than failing one save at a time.

### Added

- **Traefik dynamic config is editable from the UI** — a *Routing* page over
  `GET /api/routing`, `GET|PUT|DELETE /api/routing/:name`. The file provider watches a *directory*, so
  this is a list of files, one per concern: middleware (basicAuth, rate limits, IP allow-lists), TLS
  options, the fallback router, routes to anything running outside compose. Previously that directory
  was created by `init` and then only reachable over SSH.

  It is the highest-blast-radius surface in the product, so the guards are the feature:

  - **Validated before anything is written.** Not just "is it YAML" — the top-level keys must be
    Traefik's (`http`, `tcp`, `udp`, `tls`). `htttp:` is perfectly good YAML that configures nothing,
    and Traefik will not tell you; it is now refused by name with the real sections listed.
  - **Atomic writes.** `writeFile` truncates then fills and the watcher can fire in between, so the
    content goes to a temp file and is `rename`d into place — Traefik only ever sees a whole file.
  - **Nothing but config in that directory**, since Traefik parses whatever is there. Hence **no
    on-disk history**: the obvious place to keep it is the one place it must not go. A write returns
    the previous content instead, and the UI offers it back as an in-session undo.
  - **It cannot lock you out.** `control.<domain>` and `api.<domain>` are docker labels on the pstack
    container, not file config, so no save here can break the page you would use to undo it. The UI
    says so, because "this can break everything" without that just makes people avoid the page.

  Why it matters: Traefik's documented behaviour is that one unparseable file is a parse error for the
  whole *directory*, and the rest can be discarded with it — the symptom is *other* routes
  disappearing, not the file you edited.

- **`GET /api/deployments/:id/source`** returns a deployment's stored spec and compose file, so the
  **Edit form pre-fills instead of opening empty**. That was a real footgun: replacing is
  whole-record, so retyping a spec from memory silently dropped whatever you forgot — and a dropped
  axis stops being tracked while the resources it created keep running. Being unable to read your own
  submission is what made that likely rather than careless. This is the "edit a shared service" path:
  add via Submit, edit here, remove via Tear down + Forget.

  Restricted like a named spec's source, and for a wider reason — a `kind: shared` deployment declares
  no axes, so its credentials live in the **compose file** (`POSTGRES_PASSWORD`, …). Both files are
  withheld without a token, explicitly, so a pre-filled-empty form is never mistaken for an empty
  spec. If the deployment references a stored spec, the form now **warns that saving forks it** from
  the spec every other deployment shares, and links to the spec instead.

- Editing is reachable from a deployment's **Overview** tab, not only from the bottom of *Danger* —
  and the link reads "Edit spec & compose", because that is now what it does.

### Fixed

- `RoutingError` was mapped to 400 inside the *deployments* branch instead of the global handler, so a
  rejected routing file answered **500**. Caught by a test asserting the status, not by review — the
  anchor line it was inserted after appears twice in `api.ts`.
- The `serve` command probed for the in-container Traefik path with `Bun.file(dir).exists()`, which is
  **`false` for a directory** (verified). That would have sent the containerised process to the
  host-side path, where the directory does not exist — the feature would have reported itself
  unavailable on exactly the deployment it exists for. It uses `stat().isDirectory()` now.

## 0.3.0 — 2026-07-29

### Added

- **`compose.subdomains` — wildcard subdomain routing per profile.** Anything under
  `<profile>-<stack>.<domain>` reaches the same service the bare host does, for apps that dispatch on
  subdomain (a tenant per host, a branch per host) instead of one hand-written router per name.

  ```yaml
  compose:
    profiles: [backend, frontend]
    subdomains: [backend]          # or { backend: any }, or { backend: { host: … } }
  ```

  pstack does not own your Traefik labels — your compose file does — so this exports the rule as
  **`PSTACK_WILD_<PROFILE>`** for a label of yours to interpolate:

  ```yaml
  - traefik.http.routers.backend-wild.rule=${PSTACK_WILD_BACKEND}
  - traefik.http.routers.backend-wild.priority=2
  - traefik.http.routers.backend-wild.service=backend
  ```

  No new mount, no re-`init`, no capability added to the API, and nothing pstack writes can break
  another deployment's routing. `src/subdomains.ts` records the three designs rejected to get there.

  **A hardcoded host always wins**: Traefik's default priority is the rule's length, so an exact
  `Host(…)` scores in the dozens against the wildcard's pinned `2` (`2`, not `1`, so it also clears the
  `preview-fallback` catch-all).

  The variable is exported on **every** compose subcommand, not just `up` — compose interpolates the
  file each time, and an unset variable on `down` would have it reasoning about a differently-labelled
  project than the one it created.

  **`depth` defaults to `one` because that is what DNS and TLS can deliver.** `any` matches any depth,
  and is honest about being routing-only: a DNS wildcard covers exactly one label (`*.*.host` is not a
  valid record), and **no certificate can ever cover `any`** — `*.*.host` is not a legal SAN. Even
  `depth: one` needs DNS-01 and one certificate per PR, against Let's Encrypt's ~50 per registered
  domain per week. All of it is tabulated in
  [`control-plane.md`](../../docs/control-plane.md#wildcard-subdomains-under-a-surface) and worked
  through in [`usage.md`](../../docs/usage.md).

- `pstack validate` prints the resolved wildcard host, its profile, the depth and the variable name —
  because pstack derives the hostname, so seeing what it derived is how a wrong `DOMAIN` gets caught
  before Traefik silently never matches. The resolved spec over HTTP carries the same, and the
  advanced UI shows it on a deployment's Overview.

### Changed

- `SpecError` moved to `src/errors.ts` and is **re-exported from `src/spec.ts`**, so every existing
  import and `instanceof` check is unaffected. `subdomains.ts` throws it and `spec.ts` calls into
  `subdomains.ts`; keeping the class in `spec.ts` would have been an import cycle over a `class`
  binding, which is not hoisted — it would have "worked" only for as long as every use stayed inside a
  function body.

## 0.2.4 — 2026-07-29

### Security

- **`GET /api/specs/:name` served a spec's source to anyone who asked.** Reads are unauthenticated on
  this API by design, but a spec's hook bodies are shell strings that routinely carry a registry
  password or an API token inline — and the resolved-spec view already withholds hook bodies for
  exactly that reason, so serving the whole file one route over handed them out anyway.

  The metadata (name, kind, description, and the *names* of required variables — none of them a
  credential) is still public; `source` now requires a token, and is withheld **explicitly** via
  `sourceWithheld: true` rather than sent empty, so a page can say why instead of rendering a blank
  editor that reads as an empty spec. A wrong token is treated as no token rather than a 401, so this
  route cannot be used to probe token validity. Covered by tests that boot the real server and assert
  the credential appears nowhere in the unauthenticated response body.

  The deployment reads were checked and are clean — they carry hook *names* only.

### Added

- **Specs pages in the advanced UI**: a list (kind, required variables, which deployments use each
  one, last updated, search) and a detail view. “Used by” is joined from the deployment list already
  in memory, and it is the fact you need *before* trying to delete a spec — that is refused while a
  deployment still references it. The detail view is also where the withheld-source notice appears.
  Storing and deleting a spec are still API-only.

### Changed

- **Icons come from lucide** (`lucide-vue-next`, per-glyph imports so only what is used ships)
  instead of six hand-drawn SVG paths. The info affordance was a typed letter `i` — a text glyph
  inherits font metrics and italics, so it never sat centred in its own circle; it is now lucide's
  `Info`, with no border of its own, since the glyph already draws a circle.

### Fixed

- `PUT /api/specs/:name` answered **500** for a malformed spec. `SpecStoreError` was mapped to 400
  only inside the deployments branch, so the spec route fell through to the generic handler — a
  caller's bad input reported as a server fault.

## 0.2.3 — 2026-07-29

### Changed

- **The UI says what things do, not which request it sends.** HTTP verbs, status codes and route
  paths are the tool's internals, not the operator's vocabulary, so they are gone from the page:
  buttons read **Deploy / Verify / Tear down**, a refusal reads “Refused — nothing was started”, and
  error notices name the intent (“load the logs”) rather than the call. The spec's own vocabulary —
  `up`, `down`, `assert_gone`, axes, hooks — stays, because anyone on those screens writes a spec.
- **Detail moved behind an `i` hint instead of crowding the page.** A new `InfoHint` reveals context
  on hover, focus or click (click pins it, Escape closes) — so the “why” is one character of layout
  instead of a permanent paragraph. Roughly a dozen always-on explanations moved into one, and the
  duplicate shared-deployment warning at the top of a detail page collapsed to a single line, since
  the warning that matters lives beside the button that does the damage.
- **Dark theme is lifted and saturated.** Panels were near-black on a near-black page, which read as
  one flat sheet and left the status colours muddy: the greys now start above `#0f` and step up per
  layer, and the status hues are the vivid end of each family. Body type is 15px (was 14), the whole
  scale moved up with it, and radii went up one step per nesting level.
- **The sidebar is a floating panel** — rounded on all four corners and inset from the viewport edge,
  rather than a flush rail with a divider. On mobile the bottom bar floats the same way.
- **Monospace is for code again**, not for names, dates, durations or action words — it stays on
  logs, YAML, hooks, paths and encoded values, which is what it was for.

### Fixed

- A hint anchored near the bottom of the viewport (the sidebar footer) opened downward and was
  clipped off-screen; it opens upward there now.
- The control-stack note and the compose-file placeholder showed their markdown backticks literally.
- “1 axis/axes cannot be verified:dns” — a missing space (Vue's `condense` whitespace mode drops a
  whitespace-only text node containing a newline between two elements) and an unpluralised count.
- The teardown panel claimed “no variables” whenever none were set in the browser, when the server
  actually falls back to the ones stored with the deployment — it now says so.

## 0.2.2 — 2026-07-29

### Fixed

- **`build-image` produced a corrupt Dockerfile and could not build anything.** 0.2.1 passed the
  generated Dockerfile to a shell as `printf '%s' <json-quoted> | docker build -`. JSON escaping is
  not shell escaping: inside double quotes `\n` stays two literal characters, and every backtick in
  the Dockerfile's own comments is command substitution — so `` `docker compose` `` ran and its help
  text was spliced into the file, which then died on `unknown instruction: Define`. With the control
  image unbuildable, `init` correctly refused and the host came up with nothing.

  The Dockerfile is now **written into the build context** and never interpolated into a command. A
  build context is a directory; docker gets a directory. A test asserts the file docker is handed is
  byte-identical to what was generated, and that the command line does not contain the document.
- **`cloud-init --ui advanced` no longer installs the UI package on the host.** It is a build-time
  input fetched inside the image (see 0.2.1), so the extra `bun install -g @samyx/preview-stacks-ui`
  step was left over — and it failed with "No global directory found", because unlike the pstack
  install above it lacked the `BUN_INSTALL=/usr/local` prefix. Same fix in the README examples.

## 0.2.1 — 2026-07-29

### Fixed

- **A missing advanced-UI image no longer takes the whole host down.** Compose does not fail fast
  on an absent image: it tries to *pull* `pstack-ui:local`, gets "pull access denied", and aborts
  the entire control stack — Traefik included. `init --ui advanced` now checks the image as a
  precondition and names `pstack build-image --ui` in the error. An optional UI must not be able to
  kill the host.
- **`build-image` no longer needs anything installed on the host.** The generated Dockerfiles now
  install the published package *inside the build*, with an empty context, so the UI package does
  not have to be globally installed just to build an image that was going to fetch it anyway —
  which mattered because `bun install -g` can fail outright ("No global directory found") and that
  turned an optional UI into a boot failure. `--dist-dir` / `--ui-dist` still build from local
  files for unpublished work.
- **The control image runs the package entry point rather than a global bin**, for the same reason:
  `bun install -g` needs a writable global directory that not every image or host provides.
- **`cloud-init` no longer requires an SSH key.** Providers inject their own at boot
  (`hcloud server create --ssh-key`), so demanding a second copy was friction. Given one, it is
  still validated. Omitted, the key list is left out entirely rather than emitted empty — an empty
  `ssh_authorized_keys:` parses fine and yields a user nobody can log in as.
- **`/opt/preview` is created before it is chowned.** With no config repo there was no clone, so
  the directory never existed and the step failed on a real boot.

### Added

- **`pstack dockerfile [--ui]`** — prints the image Dockerfile for you to build, tag, push or edit.
  `build-image` writes exactly this into its build context, so what it prints is what it builds.


## 0.2.0 — 2026-07-29

### Added

- **Named specs.** Store a spec once (`PUT /api/specs/:name`) and reference it from many
  deployments with `{ specName, vars }`. Previously every deployment carried its own
  byte-identical copy, so fixing a teardown hook meant re-submitting it per PR. `requiredVars` is
  detected at store time, so a deployment missing one is rejected up front naming all of them, and
  deleting a spec that deployments still reference returns 409 — an unresolvable deployment could
  never be torn down.
- **Variables are stored with a deployment.** They used to travel as `?query` params on every call,
  so `up` with `PR=7` and a later `down` with `PR=8` tore down a *different stack* and orphaned the
  first. `down` now resolves the same stack `up` created with nothing passed. Precedence is
  process env < stored vars < request vars.
- **`pstack cloud-init`** — asks for what a host needs and prints a ready-to-boot cloud-config.
  Flags first, prompts second, `-y` for scripts. Refuses a malformed SSH key (a booted host you
  cannot log into is the one mistake with no cheap recovery) and escapes every dot in the domain
  for the fallback router's regexp.
- **`pstack build-image --ui`** — builds the advanced UI image from the installed
  `@samyx/preview-stacks-ui` package. No checkout, no registry, same trick as the control image.
- **`pstack init --ui advanced`** — adds the SPA container to the control stack and repoints
  `control.<domain>` at it. The default adds no container at all, and the API keeps serving the
  basic UI on `api.<domain>` either way, so a broken advanced image degrades to a working
  interface rather than none.
- **Read-only control-stack view** (`GET /api/control`), **per-deployment logs**
  (`GET /api/deployments/:id/logs`), and declared variables with **server-side redaction** —
  secret-looking values are masked before the response leaves the host, so there is nothing for a
  UI to reveal.

### Changed

- The repository is a Turborepo workspace: `packages/pstack` (this package) and `apps/ui`.
- The web UI grew from one action panel to five views; the advanced SPA ships separately as
  `@samyx/preview-stacks-ui`.

### Notes

Both packages are versioned in lockstep. `@samyx/preview-stacks-ui@0.2.0` is its first release.


## 0.1.1 — 2026-07-28

### Fixed

- **`pstack build-image`** — a globally-installed pstack could not produce the control image
  `pstack init` requires. The package ships only `dist/`, so there was no Dockerfile to build from
  and no registry to pull from, and `init` deliberately does not pull: the install was a dead end
  whose only escape was cloning the source. `build-image` assembles a build context from the
  installed package (the bundle *is* the whole application) and tags `pstack:local`, the same
  default `PSTACK_IMAGE` uses — so `build-image` then `init` need no flags.
- `init`'s precondition hint now names `pstack build-image` rather than telling the operator to
  clone the repository.

## 0.1.0 — 2026-07-28

First release. Declarative lifecycle for ephemeral per-PR preview stacks.

### Core

- **`preview.yml` spec** — a stack identity plus ordered **isolation axes**, each with up to four
  hooks (`up`, `assert_live`, `down`, `assert_gone`). Axes provision in declaration order and
  destroy in reverse.
- **Leak verification** — `down` is best-effort (aborting halfway leaves more garbage), `verify` is
  strict and exits **2** when a resource survived teardown. Axes without `assert_gone` report
  `unverifiable` rather than passing silently.
- **Interpolation happens once**, at parse time. An undefined variable is a hard error, because
  `pr-${PR}` with `PR` unset silently becomes `pr-` — shared by every PR.
- **Compose integration** — `up` enables the selected profiles; `down` enables **every** profile,
  which is what stops one dead `<stack>_default` network accumulating per PR.
- **Assert linting** in `pstack validate` — flags a bare `! <probe>` with no reachability guard
  (it reports "gone" when the probe itself fails), `|| true` inside an assert, and any axis with
  `up` but no `assert_gone`.

### CLI

`pstack up | down | verify | status | validate | serve`, with `--dry-run`, `--set K=V`,
`--no-verify`, `-v/-q`. Exit codes: `0` ok · `1` failed · `2` leaked · `3` bad spec/usage.

### API + UI

- `pstack serve` — HTTP API over the same core. Mutating routes are asynchronous (`202` + job id,
  poll or subscribe to SSE) because `up`/`down` take minutes. One job per stack; a concurrent
  request gets `409`.
- Two security guards: a bearer token (`PSTACK_TOKEN`) on mutating routes, and a refusal to bind
  anything but loopback when no token is set.
- A single-file Vue 3 UI (no build step) for submitting, monitoring and tearing down stacks.

### Docs

`README.md` (design), `docs/usage.md` (task guide), `docs/bootstrap.md` (build a host from
scratch — Hetzner + cloud-init), `AGENTS.md` (working on this codebase), `skills/pstack/` (a skill
teaching an agent to use pstack).

### Distribution

Installs globally as a **bundle**, not source: `bun add -g @samyx/preview-stacks`. The published
tarball is 8 files / 0.36 MB — `dist/cli.js` (~74 KB) plus `dist/index.js` for embedding, with the
UI and control-stack template inlined as text imports. No source, docs, examples or skills ship.
Not a compiled executable: that would bake the Bun runtime in per platform (~60 MB each).

### TLS

**HTTP-01 is the default** — `pstack init --domain … --acme-email …` needs no DNS credential at all;
Traefik answers on port 80 (which must be reachable). It cannot issue wildcards, so every hostname
gets its own certificate: with Let's Encrypt's ~50 new certs per registered domain per week and ~3
surfaces per PR, that is roughly 16 new PRs/week, and a preview URL is not valid until its container
exists. `--challenge dns01 --dns-provider <code>` issues one wildcard instead, lifting both limits at
the cost of a DNS credential. Note the rules invert: under HTTP-01 each per-PR router needs
`tls.certresolver`; under DNS-01 exactly one always-on router requests the wildcard and the rest must
have `tls=true` only.

### Hostnames

`control.<domain>` (UI), `api.<domain>` (API), `<service>.<domain>` (a shared service), and
`<surface>-pr-<n>.<domain>` per preview. Both control and api routers point at one container and the
UI calls the API with relative paths, so it is same-origin and needs no CORS.

### Known limitations

- **Bun-only** (`Bun.serve`/`file`/`YAML`/`spawn`). Not a Node package.
- `PSTACK_IMAGE` defaults to `pstack:local`, which does not exist on a fresh host — build it from the
  repo (`docker build -t pstack:local .`) or point it at a registry you can pull.
- **Not multi-tenant, not a sandbox.** Hooks are shell strings at CI trust level.
- **No memory isolation** — set `mem_limit` per service yourself; one greedy heap can OOM every
  stack on a shared host.
- The spec has not yet been proven against a second, independent project.
