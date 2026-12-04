// Server: the control plane's remote surface. The route inventory is openapi.yaml plus
// permissions.go's role table; the rules that matter are in AGENTS.md. While forwarding is on, a
// preview hostname this host does not serve goes to the other pstack (forward.go), before wake-on-call.
//
// THIS API MUST NEVER MANAGE THE STACK IT RUNS IN (invariant 12). VARIABLES are merged from the
// request's `?query` (and a PUT's `env`) over the process env, once, at resolve time. SECURITY:
// every route but health/probe/openapi/login/logout/bootstrap/sso/grafana verify+start is behind the principal gate, and behind THAT
// a second one — permissions.go, a single ordered (path, method, minimum role) table consulted once
// at the top of routes(), default-deny, so a route nobody listed is root's. Responses are built
// field by field and never echo a resolved Stack.Env.
package api

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/samishal1998/preview-stacks/packages/pstack/internal/auth"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/compose"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/events"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/exec"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/hostvars"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/inspect"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/jobs"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/js"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/jsonx"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/log"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/loki"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/nodestats"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/notify"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/readiness"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/redact"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/registries"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/registry"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/routing"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/scaler"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/scheduler"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/settings"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/spec"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/specs"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/sso"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/stack"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/store"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/swarm"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/terminal"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/webhooks"
)

// Options configure a server.
type Options struct {
	// DataDir is the registry root; deployments live under <DataDir>/deployments.
	DataDir string
	Port    int
	Host    string
	Token   string
	// RoutingDir is Traefik's dynamic-config directory. Default: the in-container mount path
	// /etc/traefik/dynamic; on a host-side run, <dataDir>/control/traefik-dynamic.
	RoutingDir string
	// RegistryDir is the DOCKER_CONFIG directory holding private-registry credentials. Default:
	// $DOCKER_CONFIG, else /docker-config.
	RegistryDir string
	// TerminalArgv opens a container shell. Default: terminal.ExecArgv — docker exec -i <id> <shell>,
	// or -it with the session's marker when tty is not "". Injectable for the same reason Runner is.
	TerminalArgv func(containerID, shell, tty string) []string
	// SignalsTickMs is how often to compare the swarm with the last comparison and emit the
	// difference. ZERO IS OFF, and off is the zero value on purpose: `serve` is the only caller
	// that turns it on.
	SignalsTickMs int64
	// StatsTickMs is how often statsLoop reads the agents' logs (routes_stats.go). Zero is off, like
	// SignalsTickMs: only `serve` turns it on.
	StatsTickMs int64

	// Readiness tuning; zero means the defaults (2s / 180s / 3 restarts).
	ReadinessPollMs    int64
	ReadinessTimeoutMs int64
	// ReadinessRestartLoop is the crash-loop threshold. Raise it on a SWARM host: without
	// `depends_on`, a dependent legitimately restarts while its database converges.
	ReadinessRestartLoop int64
	// LokiDir holds Loki's config.yaml and s3-credentials, which the Loki settings routes write.
	// Default: <DataDir>/control/loki. serve passes loki.Dir (PSTACK_LOKI_DIR, then /etc/loki).
	LokiDir string
	// LokiReadyTimeoutMs is how long an apply waits for Loki's /ready. Zero means 300000.
	LokiReadyTimeoutMs int64
	// LokiUID owns s3-credentials, so Loki can read it. Zero means 10001, grafana/loki's uid.
	LokiUID int
	// MaxJobs is how many lifecycle jobs RUN AT ONCE across every stack (PSTACK_MAX_JOBS); zero
	// means jobs.DefaultMaxRunning. Over the cap an accepted job WAITS for a slot — it is never
	// refused. Not to be confused with jobs.MaxJobs, which bounds retained transcripts and is not
	// tunable; the env name is the one the operator-facing contract fixed.
	//
	// It is now the DEFAULT rather than the authority: a `max_jobs` row in the settings table
	// outranks it (internal/settings), so an operator who set the cap in the UI is not overridden
	// by the container's environment on the next restart, and one who never opened the UI keeps
	// exactly this value. PUT /api/settings/max_jobs applies without a restart.
	MaxJobs int
	// OpenAPISpec is the API's own OpenAPI document, served at `/api/openapi.yaml` and, converted,
	// at `/api/openapi.json`. Passed in rather than imported so this package does not depend on the
	// root one — the same reason UIHTML and ShareHTML are options. Empty means the two routes 404.
	OpenAPISpec []byte
	// ProbeOff turns OFF `GET /api/probe/<id>`, the unauthenticated "is this preview serving"
	// route (routes_probe.go). Named for the off switch so the ZERO VALUE is the shipped
	// behaviour — every caller that does not care, tests included, gets the route without saying
	// so, and only `PSTACK_PROBE=off` has to be spelled out.
	ProbeOff bool
	// Domain is the preview domain (PSTACK_DOMAIN): share links and the SSO callback are built on
	// control.<domain>; without it the request's own origin is used.
	Domain string
	// MetricsURL is Traefik's Prometheus endpoint (PSTACK_TRAEFIK_METRICS). What sleep.idle reads.
	MetricsURL string
	// LokiURL replaces the address GET …/logs/query finds for Loki from docker (PSTACK_LOKI_URL). For
	// tests and the conformance harness; a host never sets it. Whether logging is on is still docker's.
	LokiURL string
	// Scheduler tuning — a minute on a host, milliseconds in a test.
	SchedulerTickMs int64
	SchedulerFetch  scheduler.Fetcher
	// SSO: how long a half-finished sign-in is remembered (default 300s) and how long a provider's
	// discovery document is trusted (default 1h). Zero = default.
	SSOStateTTLS     int64
	SSODiscoveryTTLS int64
	// Bus defaults to events.Default.
	Bus *events.Bus
	// Env is the process environment the server hands to hooks and reads variables from; nil
	// means os.Environ().
	Env map[string]string
	// Log receives the scheduler's and the SSO adoption lines (stderr on a host).
	Log func(string)
	// Version is what /api/health reports.
	Version string
	// UIHTML and ShareHTML are the two embedded pages.
	UIHTML    string
	ShareHTML string
}

// Server is one running control plane.
//
// Owner of writeMu: the registry/spec mutations that were racy check-then-acts in the reference
// (PUT/DELETE deployment, DELETE spec, the sleep record). Everything else has its own owner.
type Server struct {
	opts       Options
	env        map[string]string
	jobs       *jobs.Registry
	registry   *registry.Registry
	specs      *specs.SpecStore
	routing    *routing.RoutingStore
	registries *registries.RegistryAuthStore
	store      *store.Store
	auth       *auth.Auth
	settings   *settings.Settings
	hooks      *webhooks.Webhooks
	terminals  *terminal.Audit
	hostVars   *hostvars.HostVars
	readiness  *readiness.Watcher
	dispatcher *notify.Dispatcher
	detach     func()
	host       exec.Runner
	sleepIndex *scheduler.SleepIndex
	meter      *scheduler.TrafficMeter
	scheduler  *scheduler.Scheduler
	ssoClient  *sso.Client
	bus        *events.Bus
	ssoTTL     int64

	writeMu sync.Mutex

	// emptySince is node id → when a worker was first seen carrying no tasks, cleared the moment it
	// picks one up. Its own mutex: routes_signals.go's read and the signals ticker both touch it,
	// and neither has any business waiting on writeMu.
	emptyMu    sync.Mutex
	emptySince map[string]int64
	// signalsSent is what the ticker last told the world about, by signal id — so it can send the
	// change and nothing else. Empty at boot, which is why a restart re-raises whatever is still
	// true. Under emptyMu, like the clocks it is computed from.
	signalsSent map[string]signalPayload

	// statsMu owns stats, nodeMeta, selfKey, onSwarm, pressure, lastPrune, lastEmergency and
	// lastScheduled (routes_stats.go, pressure.go, prune.go). Written by statsTick and the prune
	// runner, read by the route. Its own mutex, never held across a docker call or an Emit (Go rule 14).
	statsMu sync.Mutex
	stats   *nodestats.Store
	// pressure is node key → the kinds it is in, judged on fresh batches only. Absent is none.
	pressure map[string][]nodestats.Kind
	// nodeMeta is node id → what `node ls` said, kept when docker does not answer. Empty on compose.
	nodeMeta map[string]nodeMeta
	// selfKey is the control-plane node: SwarmInfo's NodeID on swarm, the only batch's key on compose.
	selfKey string
	onSwarm bool
	// statsNow is the stats clock, a seam for tests. Not under statsMu: set once in New.
	statsNow func() int64
	// lastPrune is node key → its newest prune that reported; lastEmergency is node key → when its
	// last emergency prune started; lastScheduled is when the last scheduled one started, 0 until
	// the first tick (NP-R3). Memory only (invariant 10).
	lastPrune     map[string]pruneRecord
	lastEmergency map[string]int64
	lastScheduled int64
	// pruneRunning is true while a prune runs: at most one at a time.
	pruneRunning atomic.Bool
	// The prune's seams: its runner on a given ctx, and how maybePrune starts it (a goroutine; tests
	// run it in place, NP-R2). Set once in New.
	pruneRunner func(ctx context.Context) exec.Runner
	pruneStart  func(reason string, keys []string)

	// probeSem bounds concurrent /api/probe work. Buffered channel as a semaphore rather than a
	// mutex: the route must answer `busy` immediately instead of queueing, since the caller is a
	// polling loop and a queued probe is a probe that has already stopped being useful.
	probeSem chan struct{}

	// spec is the OpenAPI document and its JSON conversion, the latter computed on first request.
	spec *openAPIDoc

	// grafana: the control project runs a grafana container (inspect.GrafanaOn). It comes from docker,
	// never a setting. Writers are Start (once, before Serve) and reindexLoop (every tick). Request
	// goroutines read it, and atomic means no mutex.
	grafana atomic.Bool

	// waking is deployment id → what a request to its hostnames needs while it comes back: the
	// stack name (to read the readiness verdict) and the hostnames the sleep record carried. See
	// the sleep/wake section — the mapping has to outlive the record it came from.
	//
	// Its OWN mutex, deliberately not writeMu: reindex reads this map, and reindex is already
	// called with writeMu held (the DELETE route), so taking writeMu here would self-deadlock.
	// Lock order where both are held: writeMu, then wakeMu, never the reverse.
	wakeMu sync.Mutex
	waking map[string]wakingUp
	// routeWake is deployment id → the hosts and HostRegexp patterns its assigned routes serve, which
	// reindex adds to that deployment's sleeping or waking entry. renderCustomRoutes fills it, so the
	// request path never parses a compose file. Under wakeMu.
	routeWake map[string]scheduler.SleepEntry
	// routeRouters is stack → the routers its assigned routes render, so `sleep.idle` counts a
	// request through a route like one to the stack's own host. renderCustomRoutes fills it. Under wakeMu.
	routeRouters map[string][]string
	// routeView is route name → the hosts its last render served and the ones it lost, which
	// GET /api/custom-routes reports. renderCustomRoutes fills it. Under wakeMu.
	routeView map[string]routeServes

	// forwardTLS is the TLS config the forward transport starts from (forward.go): nil in production,
	// a test CA in tests. Set once after New, like host.
	forwardTLS *tls.Config
	// forwardNow is the clock forwardTouch reads: nil (time.Now) in production, set after New in a test.
	forwardNow func() int64
	// forwardTouched is when forwardTouch last wrote lastOkAt (unix ms; 0 = not since the setting
	// changed). Owned by forwardTouch; forwardPut and forwardDelete reset it.
	forwardTouched atomic.Int64

	// followers are the live `compose logs --follow` children, so stopping the server stops them.
	followMu  sync.Mutex
	followers map[int]func()
	followSeq int
	// streams counts the SSE/WS handlers in flight; Stop waits for them.
	streams sync.WaitGroup
	// terms are the open terminal sockets, closed with 1001 on Stop.
	termMu  sync.Mutex
	terms   map[int]func()
	termSeq int

	ctx    context.Context
	cancel context.CancelFunc
	http   *http.Server
	ln     net.Listener
	reidx  chan struct{}

	// lokiMu owns lokiGen and the two pending Loki saves, one per section (loki_apply.go). Its own
	// mutex: never held with writeMu, and never across jobs.Start or an Emit (Go rule 14).
	lokiMu      sync.Mutex
	lokiGen     uint64
	lokiChunks  *lokiEntry
	lokiStorage *lokiEntry
	// The apply's seams: its runner on a given ctx, the ready-poll interval, the clock.
	lokiRunner func(ctx context.Context) exec.Runner
	lokiPoll   time.Duration
	lokiNow    func() time.Time

	// scalerMu owns the scaler's in-memory half (routes_scaler.go): the last report and the
	// dismissed orphans. Never held across a docker call or an Emit (Go rule 14).
	scalerMu        sync.Mutex
	scalerLast      *scaler.Report
	scalerDismissed []string
}

// New wires a server. Nothing listens until Start.
func New(o Options) (*Server, error) {
	if o.Bus == nil {
		o.Bus = events.Default
	}
	if o.Log == nil {
		o.Log = func(l string) { fmt.Fprintln(os.Stderr, l) }
	}
	env := o.Env
	if env == nil {
		env = exec.Environ()
	}
	st, err := store.Open(o.DataDir)
	if err != nil {
		return nil, err
	}
	routingDir := o.RoutingDir
	if routingDir == "" {
		routingDir = "/etc/traefik/dynamic"
	}
	registryDir := o.RegistryDir
	if registryDir == "" {
		if v, ok := env["DOCKER_CONFIG"]; ok {
			registryDir = v
		} else {
			registryDir = "/docker-config"
		}
	}
	if o.TerminalArgv == nil {
		o.TerminalArgv = terminal.ExecArgv
	}
	if o.LokiDir == "" {
		o.LokiDir = filepath.Join(o.DataDir, "control", "loki")
	}
	if o.LokiReadyTimeoutMs <= 0 {
		o.LokiReadyTimeoutMs = 300_000
	}
	if o.LokiUID <= 0 {
		o.LokiUID = 10001
	}
	ctx, cancel := context.WithCancel(context.Background())
	// The cap the registry starts with is RESOLVED, not the raw option: database > PSTACK_MAX_JOBS
	// > jobs.DefaultMaxRunning. Handing o.MaxJobs straight to jobs.New would silently ignore a
	// stored value until someone PUT it again, which is the half of the contract that says an
	// operator's choice survives a restart.
	set := settings.New(st, o.MaxJobs)
	s := &Server{
		opts:        o,
		env:         env,
		jobs:        jobs.New(o.Bus, set.MaxJobs()),
		registry:    registry.New(o.DataDir),
		specs:       specs.New(o.DataDir),
		routing:     routing.New(routingDir),
		registries:  registries.New(registryDir),
		store:       st,
		auth:        auth.New(st),
		settings:    set,
		terminals:   terminal.NewAudit(st),
		hostVars:    hostvars.New(st),
		readiness:   readiness.New(readiness.Options{PollMs: o.ReadinessPollMs, TimeoutMs: o.ReadinessTimeoutMs, RestartLoop: o.ReadinessRestartLoop, Bus: o.Bus}),
		sleepIndex:  scheduler.NewSleepIndex(),
		waking:      map[string]wakingUp{},
		probeSem:    make(chan struct{}, probeSlots),
		emptySince:  map[string]int64{},
		signalsSent: map[string]signalPayload{},
		stats:       nodestats.NewStore(),
		pressure:    map[string][]nodestats.Kind{},
		nodeMeta:    map[string]nodeMeta{},
		statsNow:    func() int64 { return time.Now().UnixMilli() },
		spec:        newOpenAPIDoc(o.OpenAPISpec),
		ssoClient:   sso.NewClient(nil),
		bus:         o.Bus,
		followers:   map[int]func(){},
		terms:       map[int]func(){},
		ctx:         ctx,
		cancel:      cancel,
		reidx:       make(chan struct{}, 1),
	}
	s.registry.Env = env
	s.hooks = webhooks.New(st, notify.PublicConfig)
	if err := s.hooks.SettleInterrupted(); err != nil {
		o.Log("notify: could not settle interrupted deliveries: " + err.Error())
	}
	s.dispatcher = notify.New(s.hooks)
	// The bus is a singleton and this listener is per-server: the subscription ends with the server,
	// or one event fans out into every database any server ever opened.
	s.detach = o.Bus.On(func(e events.Event) { s.dispatcher.Dispatch(e) })
	// For host-level queries that belong to no deployment. BaseEnv is not optional: a runner built
	// without it hands bash an empty env — no PATH, no DOCKER_HOST — and the DELETE guard would
	// refuse forever.
	s.host = exec.New(exec.Options{Level: exec.Quiet, BaseEnv: env, Ctx: ctx})
	// Not s.host: an apply's runner stops with the ctx it is given (a job's, or the post-swap one).
	s.lokiRunner = func(runCtx context.Context) exec.Runner {
		return exec.New(exec.Options{Level: exec.Quiet, BaseEnv: env, Ctx: runCtx})
	}
	s.lastPrune, s.lastEmergency = map[string]pruneRecord{}, map[string]int64{}
	// The same quiet runner on env, on the prune's own ctx.
	s.pruneRunner = s.lokiRunner
	s.pruneStart = func(reason string, keys []string) { go s.prune(reason, keys) }
	s.lokiPoll = 2 * time.Second
	s.lokiNow = time.Now
	s.ssoTTL = 5 * 60
	if o.SSOStateTTLS > 0 {
		s.ssoTTL = o.SSOStateTTLS
	}
	if o.SSODiscoveryTTLS > 0 {
		s.ssoClient.SetDiscoveryTTL(o.SSODiscoveryTTLS * 1000)
	}
	s.meter = scheduler.NewTrafficMeter(o.MetricsURL, o.SchedulerFetch, o.Log)
	s.scheduler = scheduler.New(scheduler.Deps{
		List: func() ([]scheduler.Candidate, error) {
			metas, err := s.registry.List()
			if err != nil {
				return nil, err
			}
			out := make([]scheduler.Candidate, 0, len(metas))
			for _, m := range metas {
				out = append(out, scheduler.Candidate{ID: m.ID, Kind: m.Kind, Asleep: m.Sleep != nil})
			}
			return out, nil
		},
		Resolve: func(id string) (*spec.Stack, error) { return s.resolveDep(id, nil) },
		Runtime: s.runtimeView,
		IsBusy:  s.jobs.IsBusy,
		Sleep: func(id string, st *spec.Stack, reason string) {
			dep, err := s.registry.Get(id)
			if err == nil && dep != nil {
				s.startLifecycle(id, dep, st, jobs.Sleep, lifecycleOptions{By: "scheduler", Reason: reason, OnlyIfIdle: true})
			}
		},
		Meter:  s.meter,
		Log:    o.Log,
		TickMs: o.SchedulerTickMs,
	})
	s.reindex()
	// Point every added domain's console at the UI this host runs NOW. `pstack ui advanced` recreates
	// this container, so the rewrite on the way back up is what stops `control.<added-domain>` from
	// serving the old console after a UI switch. Idempotent: it rewrites the same bytes when nothing
	// changed, and does nothing at all when no domain has been added.
	s.reconcileDomains()
	// pstack-routes.yml from the custom_routes table, so the two heal.
	s.reconcileCustomRoutes()
	// Finish or undo a Loki apply this process died in, and apply a saved row the files do not match.
	// No docker command here: a job runs them, on its own goroutine.
	s.reconcileLoki()
	return s, nil
}

func orchestratorOf(st *spec.Stack) spec.Orchestrator {
	if st == nil || st.Compose == nil {
		return ""
	}
	return st.Compose.Orchestrator
}

// resolveDep is every registry.Resolve on this server, so a spec referencing ${vars.*}/${secrets.*}
// resolves identically on every route.
func (s *Server) resolveDep(id string, vars map[string]string) (*spec.Stack, error) {
	st, _, err := s.resolveDepAdded(id, vars)
	return st, err
}

// resolveDepAdded is resolveDep plus the services whose wildcard came from the host, not the spec.
func (s *Server) resolveDepAdded(id string, vars map[string]string) (*spec.Stack, []string, error) {
	hv, sec, err := s.hostVars.ResolveMaps()
	if err != nil {
		return nil, nil, err
	}
	st, err := s.registry.Resolve(id, vars, &spec.HostValues{Vars: hv, Secrets: sec})
	if err != nil {
		return nil, nil, err
	}
	added, err := s.hostSubdomains(id, st)
	return st, added, err
}

func (s *Server) hostValues() *spec.HostValues {
	hv, sec, _ := s.hostVars.ResolveMaps()
	if hv == nil {
		hv = map[string]string{}
	}
	if sec == nil {
		sec = map[string]string{}
	}
	return &spec.HostValues{Vars: hv, Secrets: sec}
}

func (s *Server) secretValues() []string {
	v, _ := s.hostVars.SecretValues()
	return v
}

// scrubbedSink scrubs host-secret VALUES from every job log line, at the one choke point all of
// up/down/verify write through: by-name redaction cannot catch a value, only content can.
type scrubbedSink struct {
	inner   log.Sink
	secrets []string
}

func (s scrubbedSink) Emit(level log.Level, message string) {
	s.inner.Emit(level, redact.RedactText(message, s.secrets...))
}

func (s *Server) scrub(inner log.Sink) log.Sink {
	secrets := s.secretValues()
	if len(secrets) == 0 {
		return inner
	}
	return scrubbedSink{inner: inner, secrets: secrets}
}

// runnerFor is a runner scoped to one deployment's directory. cwd is load-bearing: compose must be
// invoked from the deployment directory, and axis hooks run there too (inline shell or absolute
// paths only). ctx is present only for a job's own runner — the handle POST /api/jobs/:id/cancel
// pulls.
func (s *Server) runnerFor(st *spec.Stack, dir string, ctx context.Context) exec.Runner {
	if ctx == nil {
		ctx = context.Background()
	}
	return exec.New(exec.Options{Level: exec.Quiet, Cwd: dir, BaseEnv: exec.Merge(s.env, st.Env), Ctx: ctx})
}

// composeProjects: compose project names docker knows about, or nil when it could not answer.
// Best-effort by design — an old compose that cannot emit JSON yields nil so the response says
// "unknown" instead of confidently claiming nothing is running.
func (s *Server) composeProjects() map[string]bool {
	r := s.host.Run("docker compose ls --all --format json", exec.RunOptions{})
	if !r.OK {
		return nil
	}
	raw := strings.TrimSpace(r.Stdout)
	if raw == "" {
		raw = "[]"
	}
	var rows []struct {
		Name string `json:"Name"`
	}
	if err := jsonUnmarshal([]byte(raw), &rows); err != nil {
		return nil
	}
	names := map[string]bool{}
	for _, p := range rows {
		if p.Name != "" {
			names[p.Name] = true
		}
	}
	// Swarm stacks too. A daemon that is not a manager answers with an error, which here means "no
	// swarm stacks" — the compose answer above is still good.
	if st := s.host.Run("docker stack ls --format '{{.Name}}'", exec.RunOptions{}); st.OK {
		for _, n := range strings.Split(st.Stdout, "\n") {
			if n = strings.TrimSpace(n); n != "" {
				names[n] = true
			}
		}
	}
	return names
}

// containersFor: container ids belonging to a project, read straight from the labels. Used only by
// DELETE, where a wrong answer orphans containers: -a counts a stopped-but-present container, and
// nil means "docker could not answer" — never "empty".
func (s *Server) containersFor(stackName string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, label := range []string{"com.docker.compose.project=" + stackName, swarm.StackLabel + "=" + stackName} {
		r := s.host.Run("docker ps -aq --filter "+compose.Shq("label="+label), exec.RunOptions{})
		if !r.OK {
			return nil
		}
		for _, l := range strings.Split(r.Stdout, "\n") {
			if l = strings.TrimSpace(l); l != "" && !seen[l] {
				seen[l] = true
				out = append(out, l)
			}
		}
	}
	return out
}

// ── sleep / wake ────────────────────────────────────────────────────────────────────────────
//
// THE HOSTNAME MAPPING OUTLIVES THE SLEEP RECORD. A wake clears the record the moment `up` returns
// OK — which is when the containers are CREATED, not when the app answers. If the index forgot the
// hostname there, every request in the window between the two fell through wakeFor to the generic
// non-/api/ rule and served the CONTROL UI on a preview's hostname (the visitor's own report: a
// 502, then the control plane). So a woken deployment moves from `sleeping` to `waking` in the same
// index instead of leaving it, and only the READINESS watch — the one that already knows whether
// this stack came up — ends that state, in either direction.

func (s *Server) reindex() {
	metas, err := s.registry.List()
	if err != nil {
		return
	}
	entries := []scheduler.SleepEntry{}
	for _, m := range metas {
		if m.Sleep != nil {
			entries = append(entries, scheduler.SleepEntry{ID: m.ID, Hosts: m.Sleep.Hosts, Rules: m.Sleep.Rules})
		}
	}
	s.wakeMu.Lock()
	for _, w := range s.waking {
		entries = append(entries, w.entry)
	}
	// A route's hosts wake its deployment like the stack's own. Added here, not captured at sleep
	// time, so a move while asleep follows the assignment.
	for i, e := range entries {
		if r, ok := s.routeWake[e.ID]; ok {
			entries[i].Hosts = slices.Concat(e.Hosts, r.Hosts)
			entries[i].Rules = slices.Concat(e.Rules, r.Rules)
		}
	}
	s.wakeMu.Unlock()
	s.sleepIndex.Rebuild(entries)
}

// runtimeView is what the scheduler's tick reads of a deployment: its containers' start times and
// every router whose traffic keeps it awake, its own and its routes'.
func (s *Server) runtimeView(st *spec.Stack) (scheduler.RuntimeView, error) {
	rt := inspect.DeploymentRuntime(inspect.RuntimeArgs{Stack: st.Stack, Runner: s.host, Challenge: inspect.Unknown, Orchestrator: orchestratorOf(st)})
	view := scheduler.RuntimeView{Reachable: rt.Reachable, StartedAt: []*int64{}, Routers: []string{}}
	for _, c := range rt.Containers {
		view.StartedAt = append(view.StartedAt, c.StartedAt)
	}
	for _, r := range rt.Routes {
		view.Routers = append(view.Routers, r.Router)
	}
	s.wakeMu.Lock()
	view.Routers = append(view.Routers, s.routeRouters[st.Stack]...)
	s.wakeMu.Unlock()
	return view, nil
}

// wakingUp is a deployment whose sleep record is gone but which is not answering yet.
type wakingUp struct {
	// stack is the resolved stack name, kept because the readiness watch is keyed by it and a spec
	// that stopped resolving mid-wake must not turn the waking page into "cannot be resolved".
	stack string
	entry scheduler.SleepEntry
}

// clearSleep forgets the sleep record, reading the current one rather than the copy a request
// resolved earlier. `waking` keeps the hostnames it carried in the index — for a wake or an `up`,
// where the stack is coming back and its visitors must keep the waking page; a teardown passes
// false and the hostnames go, because nothing should wake what was deliberately removed.
func (s *Server) clearSleep(id, stack string, waking bool) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	now, err := s.registry.Get(id)
	asleep := err == nil && now != nil && now.Sleep != nil
	s.wakeMu.Lock()
	_, wasWaking := s.waking[id]
	if waking && asleep {
		s.waking[id] = wakingUp{stack: stack, entry: scheduler.SleepEntry{ID: id, Hosts: now.Sleep.Hosts, Rules: now.Sleep.Rules}}
	} else if !waking {
		delete(s.waking, id)
	}
	s.wakeMu.Unlock()
	if !asleep && !wasWaking {
		return
	}
	if asleep {
		if err := s.registry.SetSleep(id, nil); err != nil {
			s.opts.Log("sleep: could not clear the record of " + id + ": " + err.Error())
		}
	}
	s.reindex()
}

// forgetWaking drops a waking entry and rebuilds — the deployment is answering, is gone, or nothing
// is watching it any more. The rebuild is unconditional because it is also how a STALE index (a
// deployment deleted by hand) stops being consulted. Never holds wakeMu across reindex, which
// takes it.
func (s *Server) forgetWaking(id string) {
	s.wakeMu.Lock()
	delete(s.waking, id)
	s.wakeMu.Unlock()
	s.reindex()
}

func (s *Server) wakingOf(id string) (wakingUp, bool) {
	s.wakeMu.Lock()
	defer s.wakeMu.Unlock()
	w, ok := s.waking[id]
	return w, ok
}

// WakeRetryMs: after a failed wake, how long a request to the hostname waits before trying again.
const WakeRetryMs = 60_000

type lifecycleOptions struct {
	Verify *bool
	Force  *bool
	// Forget is `down` with { "forget": true }: after a teardown that finished clean — no failed
	// step, no leak — remove the deployment's record too, by the same rule DELETE applies. Anything
	// less keeps the record, so what was left behind stays visible and the teardown can be retried.
	// The route refuses it with verify off: forgetting without the check would hide a leak.
	Forget bool
	By     string
	Reason string
	// ReadinessTimeoutMs is the deadline of the watch an `up`/`wake` hands off to; 0 means the
	// watcher default. Set from `?timeout=` by the POST route only — the scheduler and the wake path
	// deliberately keep the default.
	ReadinessTimeoutMs int64
	// OnlyIfIdle refuses instead of queueing when the stack already has a job running or waiting.
	//
	// The two MACHINE callers set it; the operator's POST does not. A person asking twice means the
	// second one, which is what the queue is for. A browser fetching a sleeping page and its
	// subresources issues eight simultaneous GETs that all mean the SAME wake, and the scheduler's
	// sweep means "sleep this if it is still idle" — neither wants a second job accepted just
	// because the first has not dispatched yet.
	OnlyIfIdle bool
}

// startLifecycle starts a lifecycle job. ONE place, because three callers start them — the POST
// route, a request to a sleeping hostname (wake), and the scheduler (sleep) — and the per-stack
// lock, the readiness hand-off, the sleep record and the events must agree whoever asked.
func (s *Server) startLifecycle(id string, dep *registry.Deployment, st *spec.Stack, action jobs.Action, o lifecycleOptions) (jobs.Job, bool) {
	hostSecrets := s.secretValues()
	scrub := func(text string) string {
		if len(hostSecrets) == 0 {
			return text
		}
		// RedactCut: a step message is cut to 300 characters before it gets here.
		return redact.RedactCut(text, hostSecrets...)
	}
	orchestrator := orchestratorOf(st)
	work := func(rawSink log.Sink, ctx context.Context) (stack.Outcome, error) {
		sink := s.scrub(rawSink)
		runner := s.runnerFor(st, dep.Dir, ctx)
		switch action {
		case jobs.Up, jobs.Wake:
			// Before anything runs or is announced: a refused wake did not wake.
			if why, refused := s.capacityRefusal(orchestrator, s.statsNow()); refused {
				return stack.Outcome{OK: false, Steps: []stack.StepResult{{Axis: st.Stack, Phase: stack.PhaseCapacity, OK: false, Code: 1, Message: &why}}, Outputs: map[string]string{}}, nil
			}
			if action == jobs.Wake {
				s.bus.Emit("stack.woken", jsonx.O("stack", st.Stack, "deployment", id, "by", o.By))
			}
			outcome := stack.Up(st, runner, sink)
			// Readiness picks up exactly where the job stops: `compose up -d` returns once the
			// containers are CREATED. Only after a success, and NOT with the job's runner — a watch
			// outlives the deploy that started it.
			if outcome.OK {
				s.readiness.Start(st.Stack, s.runnerFor(st, dep.Dir, s.ctx), readiness.StartOptions{TimeoutMs: o.ReadinessTimeoutMs, Restart: true, Emit: true, Orchestrator: orchestrator})
				// The watch is started FIRST and the record cleared second, so the hostname is never
				// in neither state: wakeFor reads the sleep record, then the waking entry, then that
				// watch, and each hand-off is already in place when the next request asks.
				s.clearSleep(id, st.Stack, true)
				// A deploy can change the services a route mirrors, or claim a host a route serves.
				// A wake changes nothing.
				if action == jobs.Up {
					s.rerenderRoutes()
				}
			}
			return outcome, nil
		case jobs.Verify:
			return stack.Verify(st, runner, sink), nil
		case jobs.Sleep:
			// The hostnames BEFORE teardown: once the containers are gone nothing on the host
			// remembers which Host() rules were this stack's.
			rt := inspect.DeploymentRuntime(inspect.RuntimeArgs{Stack: st.Stack, Runner: s.host, Challenge: inspect.Unknown, Orchestrator: orchestrator})
			all := []string{}
			for _, r := range rt.Routes {
				all = append(all, r.Hosts...)
			}
			hosts, rules := scheduler.SplitHosts(all)
			previous := dep.Sleep
			s.readiness.Cancel(st.Stack)
			outcome := stack.Sleep(st, runner, sink)
			if outcome.OK {
				if len(hosts) == 0 && previous != nil {
					hosts = previous.Hosts
				}
				if len(rules) == 0 && previous != nil {
					rules = previous.Rules
				}
				record := &registry.SleepRecord{Since: time.Now().UnixMilli(), Reason: o.Reason, Hosts: dedupe(hosts), Rules: dedupe(rules)}
				s.writeMu.Lock()
				serr := s.registry.SetSleep(id, record)
				// Asleep supersedes waking: the record is the mapping again.
				s.wakeMu.Lock()
				delete(s.waking, id)
				s.wakeMu.Unlock()
				s.reindex()
				s.writeMu.Unlock()
				switch {
				case serr != nil:
					// No record, no wake index entry: a request would get the Down page, not a wake.
					sink.Emit(log.Warn, "torn down, but the sleep record was not written: "+serr.Error()+" — only POST …/wake (or up) brings it back")
				case len(record.Hosts) > 0 || len(record.Rules) > 0:
					names := append([]string{}, record.Hosts...)
					for _, r := range record.Rules {
						names = append(names, "/"+r+"/")
					}
					sink.Emit(log.Info, "asleep — a request to "+strings.Join(names, ", ")+" wakes it")
				default:
					sink.Emit(log.Info, "asleep — no hostnames were found on its containers, so only POST …/wake brings it back")
				}
				s.bus.Emit("stack.slept", jsonx.O("stack", st.Stack, "deployment", id, "reason", o.Reason, "hosts", record.Hosts))
			}
			return outcome, nil
		}
		// Teardown makes every pending readiness question moot.
		s.readiness.Cancel(st.Stack)
		verify, force := true, false
		if o.Verify != nil {
			verify = *o.Verify
		}
		if o.Force != nil {
			force = *o.Force
		}
		outcome := stack.Down(st, runner, stack.DownOptions{NoVerify: !verify, Force: force}, sink)
		// Torn down is not asleep, and not waking either: nothing should wake it.
		s.clearSleep(id, st.Stack, false)
		if o.Forget {
			s.forgetAfterDown(dep, st, outcome, sink)
		}
		return outcome, nil
	}
	return s.jobs.StartFor(id, st.Stack, action, work, scrub, o.OnlyIfIdle)
}

// forgetAfterDown is the second half of `down` with { "forget": true }. It runs inside the teardown
// job, which already holds the stack, and it forgets only what DELETE would: a teardown that proved
// itself clean, with docker confirming no container is left. Every other case keeps the record and
// says why in the job's own log, which is where the operator who asked is already looking.
func (s *Server) forgetAfterDown(dep *registry.Deployment, st *spec.Stack, outcome stack.Outcome, sink log.Sink) {
	switch containers := s.containersFor(st.Stack); {
	case !outcome.OK || outcome.Leaked():
		sink.Emit(log.Warn, "kept the record — the teardown did not finish clean, and forgetting it would hide what is left")
	case containers == nil:
		sink.Emit(log.Warn, "kept the record — docker did not answer, so "+st.Stack+" cannot be confirmed torn down")
	case len(containers) > 0:
		sink.Emit(log.Warn, "kept the record — "+st.Stack+" still has "+js.NumberString(float64(len(containers)))+" container(s)")
	default:
		if err := s.removeDeployment(dep, st); err != nil {
			sink.Emit(log.Warn, "kept the record — "+err.Error())
			return
		}
		sink.Emit(log.Info, "forgotten — the deployment's record is removed")
	}
}

func dedupe(xs []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// previewHostname reports whether a hostname is one the wake catch-all routes here — any depth under
// a domain this host answers on — and not one of the control plane's own.
func (s *Server) previewHostname(h string) bool {
	under := func(d string) bool {
		label, ok := strings.CutSuffix(h, "."+strings.ToLower(d))
		return d != "" && ok && label != ""
	}
	if under(s.opts.Domain) && !strings.Contains(strings.TrimSuffix(h, "."+strings.ToLower(s.opts.Domain)), ".") {
		// A nil store checks the primary's own names only, which is all one label under the primary
		// can be — so the console's own requests never read the domains file.
		return !(*routing.RoutingStore)(nil).IsControlHostname(h, s.opts.Domain)
	}
	if !strings.Contains(h, ".") || !(under(s.opts.Domain) || slices.ContainsFunc(s.routing.Domains(), under)) {
		return false
	}
	// Deeper names read the store: an added domain may sit under the primary (control.sub.<primary>).
	return !s.routing.IsControlHostname(h, s.opts.Domain)
}

// downPage is the Down page for h, a preview hostname nothing here serves: 503 with retry-after,
// which the browser retries.
func (s *Server) downPage(w http.ResponseWriter, h string) {
	w.Header().Set("content-type", "text/html; charset=utf-8")
	w.Header().Set("cache-control", "no-store")
	w.Header().Set("retry-after", "5")
	w.WriteHeader(503)
	_, _ = w.Write([]byte(scheduler.WakePage(h, "", scheduler.Down, "")))
}

// wakeFor answers a request for a sleeping stack's hostname: starts the wake (once) and answers the
// page that polls until Traefik routes the hostname to the app again. Returns false when the
// hostname is nobody's.
func (s *Server) wakeFor(w http.ResponseWriter, hostname string) bool {
	// The control plane's own hostnames are never a preview's to wake — on EVERY domain it answers
	// on, not just the one `init` rendered. Missing an added domain's `control.` here would hand the
	// console's own hostname to the sleep index and answer it with a waking page.
	if s.routing.IsControlHostname(hostname, s.opts.Domain) {
		return false
	}
	id := s.sleepIndex.Find(hostname)
	if id == "" {
		return false
	}
	page := func(state scheduler.WakeState, stackName, errText string) bool {
		h := w.Header()
		h.Set("content-type", "text/html; charset=utf-8")
		h.Set("cache-control", "no-store")
		h.Set("retry-after", "5")
		h.Set("x-pstack-wake", "1")
		w.WriteHeader(503)
		_, _ = w.Write([]byte(scheduler.WakePage(hostname, stackName, state, errText)))
		return true
	}
	dep, err := s.registry.Get(id)
	if err == nil && dep == nil {
		// Deleted. A read ERROR is NOT this: dropping a waking entry because one stat failed puts
		// the control UI back on the preview's hostname, which is the whole bug.
		s.forgetWaking(id)
		return false
	}
	if err != nil || dep.Sleep == nil {
		// Not asleep — but possibly WAKING. The sleep record goes the moment `up` reports OK, which
		// is when the containers are created; the app is not answering yet, Traefik has no route to
		// it yet, and the request is still this visitor's. Falling through here is what served them
		// the control plane's own UI on their preview's hostname.
		wk, ok := s.wakingOf(id)
		if !ok {
			s.reindex() // the index was stale — a hand edit is not a change it sees
			return false
		}
		rd, watching := s.readiness.Get(wk.stack)
		state, why, keep := wakeVerdict(rd, watching)
		if !keep {
			s.forgetWaking(id)
			return false
		}
		return page(state, wk.stack, why)
	}
	st, err := s.resolveDep(id, nil)
	if err != nil {
		return page(scheduler.Failed, id, "the deployment cannot be resolved: "+err.Error())
	}
	// LOAD-BEARING, and more so now that a second job for a busy stack QUEUES instead of being
	// refused: every request to a waking hostname arrives here, and without this guard each one
	// would accept another wake that supersedes the last. IsBusy covers queued as well as running,
	// which is exactly the window between acceptance and dispatch.
	if s.jobs.IsBusy(st.Stack) {
		return page(scheduler.Busy, st.Stack, "")
	}
	// The last wake failed? Say so instead of spinning forever — and do not try again for a minute.
	var last *jobs.Job
	for _, j := range s.jobs.List() {
		if j.Stack == st.Stack && (j.Action == jobs.Wake || j.Action == jobs.Up) {
			jj := j
			last = &jj
			break
		}
	}
	failedWhy := func(j *jobs.Job) string {
		if j.Outcome != nil {
			for _, step := range j.Outcome.Steps {
				if !step.OK {
					msg := "exit " + fmt.Sprint(step.Code)
					if step.Message != nil {
						msg = *step.Message
					}
					return string(step.Phase) + " " + step.Axis + ": " + msg
				}
			}
		}
		if j.Error != nil {
			return *j.Error
		}
		return ""
	}
	if last != nil && last.State == jobs.Failed {
		// StartedAt is a tri-state now (null while a job is queued). A FAILED job always ran, so
		// both are set here — the nil arm is what keeps the retry window from reading as 1970.
		ended := last.EndedAt
		if ended == nil {
			ended = last.StartedAt
		}
		if ended != nil && time.Now().UnixMilli()-*ended < WakeRetryMs {
			return page(scheduler.Failed, st.Stack, failedWhy(last))
		}
	}
	if _, ok := s.startLifecycle(id, dep, st, jobs.Wake, lifecycleOptions{By: "request:" + hostname, Reason: "request to " + hostname, OnlyIfIdle: true}); !ok {
		return page(scheduler.Busy, st.Stack, "")
	}
	if last != nil && last.State == jobs.Failed {
		return page(scheduler.Failed, st.Stack, failedWhy(last))
	}
	return page(scheduler.Waking, st.Stack, "")
}

// wakeVerdict is what a visitor to a WOKEN — not sleeping, not yet serving — hostname sees, decided
// by the readiness watch the wake handed off to. Pure, so the state machine is testable without a
// host: `watching` is readiness.Get's second return.
//
// keep=false means stop answering for this hostname and forget it: the stack is serving (Traefik
// has had the route since the container came up, so the next request lands on the app), or nothing
// is watching it any more and this process knows nothing Traefik does not.
//
// THE BOUND IS READINESS'S OWN DEADLINE. A deployment that never converges times out — 180s by
// default, PSTACK_READINESS_TIMEOUT_MS on the host — so the spinner cannot run forever. What
// replaces it is the FAILURE, and that one is kept: a broken preview's hostname must say what broke
// on every reload. Falling through instead would hand the visitor the control UI, which is the bug.
func wakeVerdict(rd readiness.StackReadiness, watching bool) (scheduler.WakeState, string, bool) {
	switch {
	case !watching:
		return "", "", false
	case rd.State == readiness.Watching:
		return scheduler.Starting, "", true
	case rd.State == readiness.Ready:
		return "", "", false
	}
	return scheduler.Failed, readinessWhy(rd), true
}

// readinessWhy is the sentence the failure page quotes: the first container readiness called failed
// — with its reason, which already names the exit code or the crash loop — else the deadline.
func readinessWhy(rd readiness.StackReadiness) string {
	for _, c := range rd.Containers {
		if !c.Failed || c.Reason == nil {
			continue
		}
		name := c.Name
		if c.Service != nil && *c.Service != "" {
			name = *c.Service
		}
		return name + ": " + *c.Reason
	}
	if rd.State == readiness.TimedOut {
		return "it did not start answering within " + scheduler.FormatDuration(rd.TimeoutMs)
	}
	return "it started, then stopped before it served anything"
}

// ── listening ───────────────────────────────────────────────────────────────────────────────

// Start binds and serves in the background. Port 0 picks a free port; Addr() says which.
func (s *Server) Start() error {
	ln, err := net.Listen("tcp", net.JoinHostPort(s.opts.Host, fmt.Sprint(s.opts.Port)))
	if err != nil {
		return err
	}
	s.ln = ln
	// WriteTimeout stays 0: the log follower lives for an hour. Per-request deadlines are set where
	// a route needs one.
	s.http = &http.Server{Handler: http.HandlerFunc(s.handle), ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 240 * time.Second}
	s.scheduler.Start()
	// Zero means off, and the default is zero: only `serve` turns this on, so a test server — and
	// the conformance suite boots dozens — never starts shelling out to docker on a timer.
	if s.opts.SignalsTickMs > 0 {
		go s.signalsLoop()
	}
	if s.opts.StatsTickMs > 0 {
		go s.statsLoop()
	}
	// Before Serve, so the first /api/health is already right.
	s.grafanaCheckIn()
	go s.reindexLoop()
	go func() { _ = s.http.Serve(ln) }()
	return nil
}

// Addr is the bound address.
func (s *Server) Addr() net.Addr {
	if s.ln == nil {
		return nil
	}
	return s.ln.Addr()
}

// recovered is the deferred recover every goroutine the server starts carries (Go rule 14): it logs
// the panic and runs then, so a panic costs one tick or one stream, never the process.
func (s *Server) recovered(what string, then func()) {
	if p := recover(); p != nil {
		s.opts.Log(fmt.Sprintf("%s: %v", what, p))
		if then != nil {
			then()
		}
	}
}

func (s *Server) reindexLoop() {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
			func() {
				defer s.recovered("reindex: tick failed", nil)
				s.reindex()
				// Not inside reindex(): request paths call that, and this is two docker calls. Still
				// needed after Start: `pstack logging` adds or removes grafana while pstack keeps running.
				s.grafanaCheckIn()
			}()
		}
	}
}

// grafanaCheckIn is Start's and reindexLoop's shared "ask docker, update s.grafana" step. A failed
// docker answer keeps the previous value: one flaky `docker ps` must not 404 Grafana for up to 30 s.
func (s *Server) grafanaCheckIn() {
	if on, ok := inspect.GrafanaOnChecked(s.host); ok {
		// `pstack logging` adds or removes grafana while pstack keeps running: the added domains' routers follow.
		if s.grafana.Swap(on) != on {
			s.reconcileDomains()
		}
	}
}

// Stop is the reference's `server.stop`: stop listening, close the streams, detach from the bus,
// stop the followers, the readiness watches, the scheduler and the reindex loop. Jobs derive from
// context.Background and outlive this on purpose.
func (s *Server) Stop() {
	s.detach()
	s.cancel()
	if s.http != nil {
		ctx, done := context.WithTimeout(context.Background(), 2*time.Second)
		_ = s.http.Shutdown(ctx)
		done()
		_ = s.http.Close()
	}
	s.termMu.Lock()
	terms := s.terms
	s.terms = map[int]func(){}
	s.termMu.Unlock()
	for _, closeConn := range terms {
		closeConn()
	}
	s.followMu.Lock()
	followers := s.followers
	s.followers = map[int]func(){}
	s.followMu.Unlock()
	for _, stop := range followers {
		stop()
	}
	s.streams.Wait()
	s.readiness.StopAll()
	s.scheduler.Stop()
	_ = s.store.Close()
}

// ── the handler ─────────────────────────────────────────────────────────────────────────────

var shareViewRe = regexp.MustCompile(`^/deployments/[^/]+/public-logs-view/?$`)

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	path := r.URL.EscapedPath()

	// A service hostname that reached THIS process came through the wake catch-all: its own router is
	// gone (container stopped, starting or unhealthy) or, on an added domain, never existed. r.Host,
	// not requestHost: forwardAuth's calls carry X-Forwarded-Host grafana.<domain> but Host pstack:7878.
	// loki. is 404, not 503: the loki driver does not retry a 404, so a push to a logging-off host
	// never delays a container stop. The prefix test comes first: IsControlHostname reads the domains file.
	if h := strings.ToLower(portRe.ReplaceAllString(r.Host, "")); (strings.HasPrefix(h, "grafana.") || strings.HasPrefix(h, "loki.")) && s.routing.IsControlHostname(h, s.opts.Domain) {
		if h == "grafana."+strings.ToLower(s.opts.Domain) {
			http.Error(w, "Grafana is not running.", 503)
		} else {
			http.Error(w, "Not found.", 404)
		}
		return
	}

	// Forwarding before wake-on-call, on purpose: waking a stack asleep here would start a stale copy
	// on the host being retired; B wakes its own. The row is read only for a preview hostname, so the
	// console's own requests never touch it. r.Host, for the reason the grafana. check above gives.
	// A request that says it was already forwarded is not forwarded again and not woken either: the
	// header is unauthenticated, so a host that forwards answers it with the Down page.
	h := strings.ToLower(portRe.ReplaceAllString(r.Host, ""))
	preview := s.previewHostname(h)
	if preview {
		if f := s.forwardRow(); f != nil {
			if _, fwd := r.Header[forwardedBy]; fwd {
				s.downPage(w, h)
			} else {
				s.forwardTraffic(w, r, f)
			}
			return
		}
	}

	// wake-on-call before the UI and the API: a request that reached this process through the
	// catch-all router carries a PREVIEW hostname, and if it belongs to a sleeping stack the whole
	// request is the visitor's. Cheap when nothing sleeps: one lookup.
	if s.sleepIndex.Size() > 0 {
		if h := requestHost(r); h != "" && s.wakeFor(w, h) {
			return
		}
	}

	// Any OTHER preview hostname here came through the same catch-all because its own router is gone:
	// a container crashed or stopped, or the preview no longer exists. The request is the visitor's,
	// and answering it with the UI — or, for /api/…, with this API — is the control plane on their
	// preview's URL.
	if preview {
		s.downPage(w, h)
		return
	}

	// The UI: a single embedded document, so there is no filesystem lookup and no path traversal
	// to contain. Every non-/api path serves it.
	if !strings.HasPrefix(path, "/api/") {
		page := s.opts.UIHTML
		if shareViewRe.MatchString(path) {
			page = s.opts.ShareHTML
		}
		w.Header().Set("content-type", "text/html; charset=utf-8")
		w.Header().Set("cache-control", "no-store")
		w.WriteHeader(200)
		_, _ = w.Write([]byte(page))
		return
	}

	if path == "/api/health" {
		s.health(w, r)
		return
	}

	// The probe, beside health and for the same reason: a caller that has no token still needs an
	// answer. It writes a status and no body, ever — see routes_probe.go.
	if s.probe(w, r, path) {
		return
	}

	// The API's own description, in both formats. Unauthenticated for the same reason: a client
	// generating against it has no token yet — see routes_openapi.go.
	if s.openAPI(w, r, path) {
		return
	}

	// Pre-gate: login, logout, bootstrap, the SSO round trip, and Grafana's verify and start
	// (routes_grafana.go). These run before the gate, or nobody could ever log in.
	if done := s.preGate(w, r, path); done {
		return
	}

	// THE GATE: every route below requires a principal, reads included.
	who := s.principal(r)
	if who == nil {
		writeError(w, 401, "unauthorized")
		return
	}
	if !shareAllows(who, r.Method, path) {
		writeError(w, 403, "this link is read-only and scoped to one deployment")
		return
	}
	// A principal is not enough for a write or an upgrade another origin's page sent: crosssite.go.
	if crossSite(r) {
		writeError(w, 403, "cross-origin request refused")
		return
	}
	// A share link gets the STORED variables only.
	vars := map[string]string{}
	if who.Kind != auth.KindShare {
		vars = varsFrom(r.URL.RawQuery)
	}
	if err := s.routes(w, r, path, who, vars); err != nil {
		s.fail(w, err)
	}
}

// fail maps a domain error to its status. A missing ${VAR} and a malformed spec are both the
// caller's problem, and both name the offending field — 400 with that text beats a 500 with none.
func (s *Server) fail(w http.ResponseWriter, err error) {
	var se *spec.Error
	if errors.As(err, &se) {
		writeError(w, 400, "spec: "+se.Msg)
		return
	}
	switch {
	case registry.IsError(err), routing.IsError(err), registries.IsError(err), sso.IsError(err),
		hostvars.IsError(err), auth.IsError(err), specs.IsError(err), webhooks.IsError(err), notify.IsError(err),
		settings.IsError(err), loki.IsError(err):
		writeError(w, 400, err.Error())
	default:
		writeError(w, 500, err.Error())
	}
}
