// Package initctl is `pstack init` — stand up the CONTROL stack on a host.
//
// ── WHY THIS LIVES IN THE CLI AND NOT IN THE API ──────────────────────────────────────────────
//
//	host (systemd / CLI)
//	  └─ pstack init ──▶ CONTROL stack: traefik + pstack (API + UI)
//	                                      │ manages
//	                                      ▼
//	                          shared + isolated deployments
//
// The running API manages every OTHER deployment. It must never manage the stack it is running
// in, because `up` on that project recreates the pstack container — killing the process halfway
// through the operation it was performing. The request never returns, the job transcript is lost
// with the process (job history is in-memory, invariant 10), and if the new image is broken the
// host is left with no control plane and no remote way to fix it: the only thing that could have
// repaired it was the thing that just died. So self-management is not a feature with a caveat,
// it is a way to brick a host from a browser tab.
//
// The host keeps that power. `init` runs over SSH, from systemd, or from CI-with-a-key — always
// from OUTSIDE the containers it is recreating, which is the only place a failed upgrade is
// recoverable.
//
// Everything here is idempotent: re-running `init` is the supported way to change the domain,
// rotate the token, or move to a new image.
//
// Init also replaces pstack-agent, the node reporter (step 5b, internal/nodestats), and is its only
// creator (invariant 12): never the API, since the agent's service and containers are host state like
// the control stack.
package initctl

import (
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	pstack "github.com/samishal1998/preview-stacks/packages/pstack"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/exec"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/js"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/nodestats"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/spec"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/swarm"
)

// ControlProject is the control stack's compose project name. Exported because the API reads it to
// SHOW the control stack's status — never to act on it. Keep it stable: it is how an operator
// finds the stack with `docker compose -p pstack-control …`.
const ControlProject = "pstack-control"

// The two external Docker networks, matching `docs/bootstrap.md` §1 and the per-PR compose
// contract in §5. They answer different questions — `preview-ingress` is "who may Traefik route
// to", `preview-shared` is "who may reach shared infrastructure" — so a per-PR service that needs
// the database but must not be publicly routable joins only the second.
//
// These names are a CONTRACT with every per-PR compose file, which must declare both as
// `external: true`. Declare a different name on one side and Compose silently creates
// `pr-123_preview-ingress` instead: the container comes up healthy and is unreachable (§10).
// Renaming them here is therefore a breaking change to every spec on the host.
const (
	netIngress = "preview-ingress"
	netShared  = "preview-shared"
	socket     = "/var/run/docker.sock"
)

// The two networks' address ranges under swarm, when nobody chose one.
//
// Docker's default for a swarm overlay network is a /24 — about 250 addresses — and every routed
// service in every preview takes at least one there, plus one per machine in the swarm. A busy host
// fills that honestly, and swarm also hands out addresses it never takes back: on one 0.39.0 host
// the /24 filled in nine days, and every routed service after that sat in `New` forever with the
// reason only in docker's own log (docs/preview-ingress-address-leak.md). A /16 is 65,534.
//
// Both sit inside swarm's default address pool (10.0.0.0/8) on purpose: a range docker manages is
// one it will not hand to another network later, where a range outside it could collide with the
// host's own LAN or docker's local bridges.
const (
	DefaultIngressSubnet = "10.250.0.0/16"
	DefaultSharedSubnet  = "10.251.0.0/16"
)

// Challenge is how Let's Encrypt verifies the domain.
type Challenge string

// UI is which web UI `control.<domain>` serves.
type UI string

// HasContainer is whether the UI runs as its own container (every mode but basic).
func (u UI) HasContainer() bool { return u == Advanced || u == Hearth }

// Logging is where preview containers' logs go. "" counts as LoggingNone.
type Logging string

const (
	HTTP01      Challenge = "http01"
	DNS01       Challenge = "dns01"
	Basic       UI        = "basic"
	Advanced    UI        = "advanced"
	Hearth      UI        = "hearth"
	LoggingNone Logging   = "none"
	Loki        Logging   = "loki"
)

// PushURLLabel is the label on the control stack's loki container that carries the push URL. Deploys
// read it off the RUNNING container, the way DetectChallenge reads Traefik's flags, so `pstack up` on
// the host and the API always agree and there is no setting to keep in step. The one spelling of the key.
const PushURLLabel = "pstack.logging.push-url"

// UILabel is the label on a hearth `advanced-ui` container that names it. Both container UIs share
// the service name, so the API reads this to tell them apart; advanced carries none.
const UILabel = "pstack.ui"

// GrafanaVersion is the Grafana image tag. Here, not beside swarm.LokiVersion: swarm needs Loki's tag
// for the plugin install line, and nothing in swarm uses Grafana.
const GrafanaVersion = "13.2.1"

// defaultImage is the image the control stack runs. Not an `init` option because it is a property
// of the *installation* (what you built or pulled), not of the host you are configuring; override
// with PSTACK_IMAGE when you publish the image somewhere.
func defaultImage() string {
	if v, ok := os.LookupEnv("PSTACK_IMAGE"); ok {
		return v
	}
	return "pstack:local"
}

// DNSTokenVar is lego's DNS-01 credential variable, per provider — the name Traefik expects the
// token under.
//
// ONLY the providers verified in `docs/bootstrap.md` §3 are listed. A wrong variable name fails
// as "propagation timeout", which sends you debugging DNS instead of a typo, so an unknown
// provider gets a CHANGEME line pointing at lego's list rather than a guess.
//
// "" (the TS's `null`) means the provider is *tokenless*: AWS satisfies the credential chain from
// an instance profile and GCP from the VM's attached service account, so there is nothing to
// write, nothing on disk, and nothing to rotate. Prefer those where you have the choice. Presence
// in the map is the "known" test; a lookup table, never ranged into output.
var DNSTokenVar = map[string]string{
	"cloudflare": "CF_DNS_API_TOKEN", // a single token with Zone:Read + DNS:Edit
	"hetzner":    "HETZNER_API_TOKEN",
	"route53":    "", // IAM instance profile
	"gcloud":     "", // Application Default Credentials
}

// Options are init's inputs.
type Options struct {
	// DataDir is where the control plane keeps its state — the same path the API reads as PSTACK_DATA.
	DataDir string
	// Domain is the apex of the preview domain, e.g. `preview.example.com`. The UI lands on `control.<domain>`.
	Domain string
	// AcmeEmail is the ACME registration address. Let's Encrypt mails expiry warnings here.
	AcmeEmail string
	// Challenge is how Let's Encrypt verifies the domain.
	//
	//   http01  DEFAULT. Zero credentials — Traefik answers a challenge on port 80. Works the
	//           moment DNS points at the box. CANNOT issue wildcards, so every hostname gets its
	//           own certificate, and Let's Encrypt allows only ~50 new certificates per registered
	//           domain per week. At 3 surfaces per PR that is ~16 PRs/week. It also cannot cover a
	//           hostname before its container exists, so a not-yet-deployed preview URL has no cert.
	//   dns01   One wildcard covers every present and future `*.<domain>` host: no per-PR issuance,
	//           no rate-limit ceiling, and a URL is valid before the stack is deployed. Costs a DNS
	//           API credential to obtain, store and rotate.
	//
	// Start on http01; move to dns01 when PR volume or pre-deploy URLs demand it.
	Challenge Challenge
	// UI is which web UI `control.<domain>` serves.
	//
	//   basic     DEFAULT. The UI embedded in the API bundle — no extra container, nothing else to
	//             build or pull. Enough to submit a deployment and watch a job.
	//   advanced  The standalone SPA (@samyx/preview-stacks-ui) as its OWN container, which the
	//             control stack gains a service for. Richer, but one more image to build and keep
	//             current, so it is opt-in rather than the default.
	//   hearth    The same, built on Hearth UI (@samyx/preview-stacks-ui-hearth). Same service name
	//             and routing as advanced; only the image differs (PSTACK_UI_HEARTH_IMAGE).
	//
	// Whichever is chosen, the API keeps serving the basic UI on `api.<domain>`, so a broken advanced image
	// never leaves the host with no usable interface.
	UI UI
	// Orchestrator is how previews are deployed on this host.
	//
	//   swarm    DEFAULT for a new host. This daemon becomes a one-node swarm manager; previews deploy
	//            as swarm stacks; workers can join later from the swarm panel. The control stack
	//            itself stays a plain compose project on the manager (it must never depend on the
	//            orchestrator it manages), and the two external networks become attachable overlays
	//            so its containers reach tasks on any node.
	//   compose  What every host before 0.26.0 ran. `pstack upgrade` keeps it: switching an existing
	//            host means recreating its networks, which needs every preview torn down first.
	Orchestrator spec.Orchestrator
	// Logging is where this host's previews' logs go.
	//
	//   none  DEFAULT ("" counts as none). The control stack and every deploy stay exactly what they
	//         were. .env still keeps LOKI_PUSH_PASSWORD if PSTACK_LOKI_PASSWORD is set, so a value
	//         survives `pstack logging off` for `pstack logging loki` to reuse.
	//   loki  A Loki service in the control stack, reachable only at loki.<domain>'s push path; its log
	//         plugin on this node; a push password in .env. Deploys give every service without its
	//         own `logging:` the loki driver.
	Logging Logging
	// Scaler adds the worker scaler service, its `scaler` network and <data>/scaler (0700). Swarm only.
	Scaler bool
	// DNSProvider is the lego DNS-01 provider code, e.g. `cloudflare`. Required for, and only used by, `dns01`.
	DNSProvider string
	// Token is the DNS-01 API token, and ONLY that — it is written to `dns.env` for Traefik and
	// never reused as the API's bearer token. Two different secrets, two different blast radii:
	// this one can edit a DNS zone, PSTACK_TOKEN can start privileged containers. Omit it for the
	// tokenless providers (route53, gcloud), which authenticate from the instance's own identity.
	Token string
	// DryRun: change nothing — print what would happen. Must match the flag the runner was built with.
	DryRun bool
	// Runner is from exec.New, so `--dry-run` behaves exactly as it does everywhere else.
	Runner exec.Runner
	// Out is where init's own lines go (stdout when nil). Pass the runner's Out so a dry-run
	// transcript interleaves in order.
	Out io.Writer
	// IngressSubnet and SharedSubnet are the networks' address ranges under swarm. "" means "nobody
	// asked": a new network gets the default above and an existing one is KEPT as it is, so
	// `pstack upgrade` never recreates a network on its own. A value is a request: a network whose
	// range differs is recreated, which needs every preview off it first.
	IngressSubnet string
	SharedSubnet  string
	// PreviewsOn is `workers` (label this manager off: control stack only), `any` (undo that) or ""
	// (nobody asked: availability is left alone, so `pstack upgrade` never changes it). Swarm only.
	PreviewsOn string
	// NoOOMProtect skips the dockerd oom_score_adj step (PSTACK_NO_OOM_PROTECT). For a host that
	// manages docker.service itself, and for every test that runs init as root.
	NoOOMProtect bool
	// AgentImage is the image pstack-agent runs in; "" is nodestats.AgentImage. From PSTACK_AGENT_IMAGE
	// only: no flag, no .env line, and `pstack upgrade` does not read it back, so an override must be
	// re-exported on every init and upgrade. Cloud-init does not pass it (NP-R6).
	AgentImage string
}

// randomHex is n random bytes, hex. Hex on purpose: `$` in a `.env` value is expanded by Compose, and
// the Loki push password also sits in a URL's userinfo, where a reserved character would break it.
func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// healthPoll is the wait between health probes. A var so a test may shorten it.
var healthPoll = 2 * time.Second

// Init stands up the control stack.
func Init(opts Options) error {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	dataDir, domain, acmeEmail, dnsProvider := opts.DataDir, opts.Domain, opts.AcmeEmail, opts.DNSProvider
	challenge, ui, orchestrator, logging, dryRun, runner := opts.Challenge, opts.UI, opts.Orchestrator, opts.Logging, opts.DryRun, opts.Runner
	image := defaultImage()
	uiImage := "pstack-ui:local"
	uiImageEnv := "PSTACK_UI_IMAGE"
	if ui == Hearth {
		uiImage, uiImageEnv = "pstack-ui-hearth:local", "PSTACK_UI_HEARTH_IMAGE"
	}
	if v, ok := os.LookupEnv(uiImageEnv); ok {
		uiImage = v
	}
	controlDir := filepath.Join(dataDir, "control")
	composePath := filepath.Join(controlDir, "docker-compose.yml")

	// The API's bearer token — deliberately NOT opts.Token, which is the DNS credential. Reusing
	// one secret for both would give whoever can edit a DNS zone the ability to start privileged
	// containers on this host.
	//
	// Generated when unset rather than left empty: the control stack binds 0.0.0.0 so Traefik can
	// reach it, and `serve` hard-exits (3) on a non-loopback bind with no PSTACK_TOKEN. An
	// unauthenticated API holding a read-write Docker socket must not be reachable, ever. Supply
	// your own through the environment (`PSTACK_TOKEN=… pstack init`) to keep an existing one.
	// `||` in the TS: an empty PSTACK_TOKEN counts as unset (rule 11).
	pstackToken := os.Getenv("PSTACK_TOKEN")
	generated := pstackToken == ""
	if generated {
		pstackToken = randomHex(24)
	}

	// The first admin account, from the environment for the same reason the token is: `serve` inside
	// the container reads these very names, so there is one spelling of them on the whole host and no
	// flag to keep in step. They are a PAIR — `serve` ignores a half of one — and never printed: a
	// generated token is printed once because nobody else has a copy, whereas this password came from
	// whoever ran init, and a credential with an owner has no business in a log.
	//
	// `pstack upgrade` re-runs init with only PSTACK_TOKEN in its environment, so an upgrade drops
	// these lines from .env. That is the wanted outcome, not an oversight: by then the account exists
	// and the bootstrap is inert (internal/auth), so keeping a spent password in a 0600 file buys
	// nothing.
	adminUser, adminPassword := os.Getenv("PSTACK_ADMIN_USER"), os.Getenv("PSTACK_ADMIN_PASSWORD")

	// Loki's push password, read regardless of --logging: `pstack logging off` re-runs Init with
	// PSTACK_LOKI_PASSWORD carrying back whatever .env already has, so the line survives that round
	// trip and `pstack logging loki` reuses it (only reachable by hand-editing .env otherwise — spec
	// "push password mismatch"). `||` like the token: a set one is kept, and only --logging loki
	// generates one when unset. 16 bytes is 128 bits, which is why Traefik's fast {SHA} check is no
	// weakness. Validated and checked before step 0 runs anything, because a set value always lands
	// in .env — where Compose expands `$` — and, under Loki, in the push URL's userinfo. The error
	// never echoes it.
	lokiPassword := os.Getenv("PSTACK_LOKI_PASSWORD")
	if lokiPassword == "" {
		if logging == Loki {
			lokiPassword = randomHex(16)
		}
	} else if len(lokiPassword) != 32 || strings.Trim(lokiPassword, "0123456789abcdef") != "" {
		return errors.New("PSTACK_LOKI_PASSWORD must be 32 lowercase hex characters, like LOKI_PUSH_PASSWORD in control/.env")
	}
	// Before anything runs or is made: a compose host must not get a 0700 scaler dir it cannot use.
	if opts.Scaler && orchestrator != spec.Swarm {
		return errors.New("--scaler needs swarm: under compose there is one node and no workers")
	}

	// ── 0. Preconditions ────────────────────────────────────────────────────────────────────────
	// Same shape and same reason as a spec's `requires:` — fail immediately, by name, before
	// anything is created, rather than deep inside a compose error nobody can read.
	// NOTE: under --dry-run these are skipped and report ok, like every other command. A green
	// dry-run proves ordering, never absence (AGENTS.md).
	type req struct{ name, assert, hint string }
	reqs := []req{
		{
			name:   "docker socket",
			assert: "test -S " + socket,
			hint:   "no Docker socket at " + socket + " — install Docker Engine first (docs/bootstrap.md §4).",
		},
		{
			name:   "compose plugin",
			assert: "docker compose version >/dev/null 2>&1",
			hint:   "the Compose v2 plugin is missing — install docker-compose-plugin.",
		},
		{
			name:   "control image",
			assert: "docker image inspect " + swarm.Shq(image) + " >/dev/null 2>&1",
			// Point at the command that needs nothing but this install. Telling an operator to clone
			// the source is what made a global install a dead end in the first place.
			hint: "image " + image + " not found — build it from this install: `pstack build-image`" +
				tagFlag(image, "pstack:local") +
				" (or pull it and pass PSTACK_IMAGE=<registry>/<image>)",
		},
	}
	// Only when the advanced UI is selected. Compose does not fail-fast on a missing image: it
	// tries to PULL `pstack-ui:local`, gets "pull access denied", and takes the WHOLE control stack
	// down with it — Traefik included. So an optional UI turned into a dead host. Check it here,
	// where the message can name the command that fixes it.
	if ui.HasContainer() {
		build, dflt := "`pstack build-image --ui`", "pstack-ui:local"
		if ui == Hearth {
			build, dflt = "`pstack build-image --ui hearth`", "pstack-ui-hearth:local"
		}
		reqs = append(reqs, req{
			name:   string(ui) + " UI image",
			assert: "docker image inspect " + swarm.Shq(uiImage) + " >/dev/null 2>&1",
			hint: "image " + uiImage + " not found — build it with " + build +
				tagFlag(uiImage, dflt) + ", " +
				"or re-run without --ui " + string(ui) + " to use the basic UI embedded in the API.",
		})
	}
	// With --logging loki, both images by name, for the advanced UI's reason above. They come from Docker
	// Hub, so a missing one is pulled here, where a failure names it, not inside `up`.
	if logging == Loki {
		lokiImage, grafanaImage := "grafana/loki:"+swarm.LokiVersion, "grafana/grafana:"+GrafanaVersion
		reqs = append(reqs,
			req{name: "loki image", assert: "docker image inspect " + swarm.Shq(lokiImage) + " >/dev/null 2>&1 || docker pull -q " + swarm.Shq(lokiImage) + " >/dev/null",
				hint: lokiImage + " could not be pulled — --logging loki needs Docker Hub from this host"},
			req{name: "grafana image", assert: "docker image inspect " + swarm.Shq(grafanaImage) + " >/dev/null 2>&1 || docker pull -q " + swarm.Shq(grafanaImage) + " >/dev/null",
				hint: grafanaImage + " could not be pulled — --logging loki needs Docker Hub from this host"},
		)
	}
	for _, r := range reqs {
		res := runner.Run(r.assert, exec.RunOptions{Label: "requires " + r.name})
		if !res.OK {
			return errors.New(r.name + ": " + r.hint)
		}
	}

	// ── 1. State directories ────────────────────────────────────────────────────────────────────
	// `deployments/` is the Registry's root (it joins dataDir + 'deployments'); `traefik-dynamic/`
	// is the file provider's watched directory, created empty so the mount does not fail.
	if err := ensureDir(out, filepath.Join(dataDir, "deployments"), dryRun, noMode); err != nil {
		return err
	}
	if err := ensureDir(out, filepath.Join(controlDir, "traefik-dynamic"), dryRun, noMode); err != nil {
		return err
	}
	// DOCKER_CONFIG for the API's docker client. 0700 because config.json holds registry credentials as
	// reversible base64 — see registries.
	if err := ensureDir(out, filepath.Join(controlDir, "docker"), dryRun, 0o700); err != nil {
		return err
	}
	// The SQLite home (accounts, sessions, tokens). 0700 for the same reason as the docker config:
	// WAL siblings carry live data, so the directory is the permission boundary, not the file.
	if err := ensureDir(out, filepath.Join(dataDir, "db"), dryRun, 0o700); err != nil {
		return err
	}
	// Loki's config, mounted as a DIRECTORY (a file mount keeps the old inode when the file is replaced
	// by rename). Made in every mode: pstack mounts it in every mode, so `pstack logging` never changes
	// pstack's service. Explicit 0755, not the umask: the image runs as uid 10001 and must traverse it,
	// and under umask 027/077 "left to the umask" renders 0700 root-owned — Loki can't read config.yaml
	// and crash-loops. Matches the deliberate 0644 on config.yaml itself.
	if err := ensureDir(out, filepath.Join(controlDir, "loki"), dryRun, 0o755); err != nil {
		return err
	}
	// The scaler's /state: Tofu state and the join token sit here, so 0700 like db/.
	if opts.Scaler {
		if err := ensureDir(out, filepath.Join(dataDir, "scaler"), dryRun, 0o700); err != nil {
			return err
		}
	}
	// Grafana's provisioned datasources, a directory mount for the same reason, and 0755 for the same
	// reason: Grafana runs as uid 472.
	if logging == Loki {
		if err := ensureDir(out, filepath.Join(controlDir, "grafana", "datasources"), dryRun, 0o755); err != nil {
			return err
		}
	}

	// ── 1a. Protect the daemon from the OOM killer ──────────────────────────────────────────────
	// On a host out of memory the kernel kills the process with the biggest score, and dockerd is
	// usually the biggest process there: its death takes the swarm manager (and every preview's
	// routing) with it. Never fatal — this is hardening, and a host without root or systemd runs fine
	// without it.
	if !opts.NoOOMProtect {
		protectDaemon(runner, out, dryRun)
	}

	// ── 1b. Swarm ───────────────────────────────────────────────────────────────────────────────
	// `swarm init` on a node that is already a manager fails, so it is guarded by the state docker
	// reports — this is the idempotent path. Leaving a swarm is never done here: that is a decision
	// with workers attached to it, and it belongs to an operator at a shell.
	if orchestrator == spec.Swarm {
		state := runner.Run("docker info --format '{{.Swarm.LocalNodeState}}'", exec.RunOptions{Label: "swarm state"})
		if strings.TrimSpace(state.Stdout) != "active" {
			r := runner.Run("docker swarm init", exec.RunOptions{Label: "swarm init"})
			if !r.OK {
				return errors.New("docker swarm init failed:\n" + exec.Indent(firstOf(r.Stderr, r.Stdout)) + "\n" +
					"  A host with several addresses needs --advertise-addr; run `docker swarm init --advertise-addr <ip>` " +
					"once by hand, then re-run pstack init.")
			}
		}
	}

	// ── 1b'. Where previews run ─────────────────────────────────────────────────────────────────
	// A drained or paused manager cannot start the control stack (swarm.UndrainSelf): turn it into
	// the label first, whatever --previews-on says. `any` below then labels it back on. Not under
	// --dry-run: what it would do depends on a docker answer a dry run never gets.
	if orchestrator == spec.Swarm && !dryRun {
		note, err := swarm.UndrainSelf(runner)
		if err != nil {
			return errors.New("could not make this manager active: " + err.Error())
		}
		if note != "" {
			fmt.Fprintln(out, "  "+note)
		}
	}
	// A node label: swarm's own state, it survives a restart, so this is applied once and never read
	// back. Every preview's placement excludes the label (swarm.PreviewsOffConstraint).
	if opts.PreviewsOn != "" {
		if orchestrator != spec.Swarm {
			return errors.New("--previews-on needs swarm: under compose there is one node and no workers")
		}
		note, err := swarm.SetPreviewsOn(runner, opts.PreviewsOn)
		if err != nil {
			return errors.New("could not set where previews run: " + err.Error())
		}
		where := map[string]string{"workers": "workers only", "any": "any node"}[opts.PreviewsOn]
		if dryRun {
			fmt.Fprintln(out, "  [dry-run] previews would run on "+where)
		} else {
			fmt.Fprintln(out, "  previews run on "+where)
		}
		if note != "" {
			fmt.Fprintln(out, "  "+note)
		}
	}

	// ── 1c. The Loki log plugin ─────────────────────────────────────────────────────────────────
	// Only with --logging loki, and fatal. Under compose every service given the loki driver fails to
	// CREATE without the plugin, so a host that says "logging on" but cannot run a logged preview is
	// worse than an init that stops here, before any config is written. The line is idempotent
	// (swarm.LokiPluginInstall), so re-running init is the retry. Workers get it from their join material.
	if logging == Loki {
		r := runner.Run(swarm.LokiPluginInstall, exec.RunOptions{Label: "loki log plugin"})
		if !r.OK {
			return errors.New("the loki log plugin did not install:\n" + exec.Indent(firstOf(r.Stderr, r.Stdout)) + "\n" +
				"  Run it by hand on this host, then re-run pstack init:\n" +
				"  " + swarm.LokiPluginInstall)
		}
	}

	// ── 2. External networks ────────────────────────────────────────────────────────────────────
	// `network create` exits non-zero when the network exists, and this must be re-runnable, so the
	// failure is swallowed — this is the idempotent path, not an ignored error.
	//
	// Under swarm they must be OVERLAY networks (a task on a worker is not on this host's bridge) and
	// `--attachable`, or the control stack's plain containers could not join them. A network that
	// exists with the other driver is the one thing that cannot be fixed quietly: it has to be removed,
	// which is only possible while nothing is attached — so the control stack is taken down for it,
	// and a preview still attached is a hard stop naming it.
	driver, createArgs := "bridge", ""
	if orchestrator == spec.Swarm {
		driver, createArgs = "overlay", "-d overlay --attachable "
	}
	subnets := map[string]string{netIngress: opts.IngressSubnet, netShared: opts.SharedSubnet}
	defaults := map[string]string{netIngress: DefaultIngressSubnet, netShared: DefaultSharedSubnet}
	var subnetNotes []string
	for _, net := range []string{netIngress, netShared} {
		have := runner.Run("docker network inspect -f '{{.Driver}}' "+net+" 2>/dev/null", exec.RunOptions{Label: "network " + net + " driver"})
		current := ""
		if have.OK {
			current = strings.TrimSpace(have.Stdout)
		}
		// Only a driver docker could have meant. Anything else is "could not tell", and a network that
		// cannot be read is not one to remove.
		if (current == "bridge" || current == "overlay") && current != driver {
			if foreign := attachedTo(runner, net); len(foreign) > 0 {
				keep := "compose"
				if current == "overlay" {
					keep = "swarm"
				}
				return fmt.Errorf("network %s is a %s network and must become %s for --orchestrator %s, "+
					"but these containers are attached to it: %s.\n"+
					"  Tear those previews down (pstack down / the API), then re-run init. Or keep the host as it "+
					"is with --orchestrator %s.", net, current, driver, orchestrator, strings.Join(foreign, ", "), keep)
			}
			// Only the control stack is on it: take that down (it is recreated below anyway), swap the network.
			runner.Run("docker compose -p "+ControlProject+" down 2>/dev/null || true", exec.RunOptions{Label: "control stack down (network swap)"})
			rm := runner.Run("docker network rm "+net, exec.RunOptions{Label: "network " + net + " rm"})
			if !rm.OK {
				return errors.New("could not replace network " + net + ":\n" + exec.Indent(firstOf(rm.Stderr, rm.Stdout)))
			}
		}
		// The address range, swarm only: a bridge network's comes from docker's local pools, which are
		// already /16s. An overlay that exists is kept unless a range was asked for and differs.
		subnetArg := ""
		if orchestrator == spec.Swarm {
			want, asked := subnets[net], subnets[net] != ""
			if !asked {
				want = defaults[net]
			}
			subnetArg = "--subnet " + want + " "
			if current == "overlay" {
				had := firstField(runner.Run("docker network inspect -f '{{range .IPAM.Config}}{{.Subnet}} {{end}}' "+net+" 2>/dev/null",
					exec.RunOptions{Label: "network " + net + " subnet"}).Stdout)
				switch {
				case asked && had != "" && had != want:
					if foreign := attachedTo(runner, net); len(foreign) > 0 {
						return fmt.Errorf("network %s is %s and you asked for %s, which means re-creating it, "+
							"but these are attached to it: %s.\n"+
							"  Put those previews to sleep or tear them down, then run this again.",
							net, had, want, strings.Join(foreign, ", "))
					}
					runner.Run("docker compose -p "+ControlProject+" down 2>/dev/null || true", exec.RunOptions{Label: "control stack down (network " + net + " resized)"})
					if rm := runner.Run("docker network rm "+net, exec.RunOptions{Label: "network " + net + " rm"}); !rm.OK {
						return errors.New("could not replace network " + net + ":\n" + exec.Indent(firstOf(rm.Stderr, rm.Stdout)))
					}
				case !asked && addressesIn(had) > 0 && addressesIn(had) < addressesIn(want):
					flag := "--ingress-subnet"
					if net == netShared {
						flag = "--shared-subnet"
					}
					subnetNotes = append(subnetNotes,
						"  note      "+net+" is "+had+": room for "+fmt.Sprint(addressesIn(had))+" addresses, and swarm takes one per routed",
						"            service and does not always give it back. When previews stick in `New`, sleep them and run",
						"            "+flag+" "+want+" (docs/preview-ingress-address-leak.md).")
				}
			}
		}
		runner.Run("docker network create "+createArgs+subnetArg+net+" 2>/dev/null || true", exec.RunOptions{Label: "network " + net})
	}

	// ── 3. Configuration ────────────────────────────────────────────────────────────────────────
	// The template's `${...}` placeholders are *Compose's* own interpolation, resolved from `.env` at
	// `up` time — never substituted here (invariant 6: exactly one interpolator, in spec).
	//
	// The two `#__MARKER__` lines are different: Compose cannot conditionally include CLI arguments,
	// and the ACME challenge changes both Traefik's flags and the router's TLS labels. So init
	// renders those two blocks and leaves everything else byte-for-byte.
	// strings.Replace with n=1, never regexp (rule 8): the TS used function replacements because
	// String.replace reads `$$` in a string replacement as one `$`, and the wake router's rule ends
	// in `$$` precisely so compose hands Traefik a literal `$`. Here `$` means nothing to
	// strings.Replace and everything to regexp — same invariant (18), inverted mechanism.
	template := pstack.ControlTemplate
	template = strings.Replace(template, "      #__ACME_CHALLENGE__", AcmeChallengeArgs(challenge, dnsProvider), 1)
	template = strings.Replace(template, "      #__ACME_ROUTER_TLS__", AcmeRouterLabels(challenge), 1)
	template = strings.Replace(template, "      #__CONTROL_UI_SERVICE__", ControlUIService(ui), 1)
	template = strings.Replace(template, "      #__SWARM_PROVIDER__", SwarmProviderArgs(orchestrator), 1)
	template = strings.Replace(template, "      #__WAKE_ROUTER__", WakeRouterLabels(domain), 1)
	// Loki, Grafana and the scaler ride on the last marker instead of adding one: every marker leaves a
	// line behind when off, so a new marker would change every existing host's file (and the 8 render
	// goldens). The other edits are anchors that LokiWiring and ScalerWiring check before replacing. All
	// are no-ops when off. Loki's wiring first: the scaler's network then lands before `logs`.
	template = strings.Replace(template, "#__ADVANCED_UI_SERVICE__", AdvancedUIService(ui)+LokiService(logging, challenge, lokiPassword)+GrafanaService(logging, challenge)+ScalerService(opts.Scaler), 1)
	template, err := LokiWiring(template, logging)
	if err != nil {
		return err
	}
	if template, err = ScalerWiring(template, opts.Scaler); err != nil {
		return err
	}
	if err := write(out, composePath, template, 0o644, dryRun); err != nil {
		return err
	}

	// The provider the existing dns.env was written for: .env's DNS_PROVIDER, read before this run
	// rewrites it. dns.env below is kept only when the provider has not changed.
	prevProvider := ""
	if raw, err := os.ReadFile(filepath.Join(controlDir, ".env")); err == nil {
		for _, l := range strings.Split(string(raw), "\n") {
			if v, ok := strings.CutPrefix(l, "DNS_PROVIDER="); ok {
				prevProvider = v
			}
		}
	}

	// 0600: this file holds PSTACK_TOKEN, and that token drives an API with a read-write Docker
	// socket — i.e. root on this host. Anyone who can read it owns the box.
	if err := write(out, filepath.Join(controlDir, ".env"), envFile(envValues{
		dataDir: dataDir, domain: domain, acmeEmail: acmeEmail, dnsProvider: dnsProvider, image: image,
		pstackToken: pstackToken, ui: ui, uiImage: uiImage, orchestrator: orchestrator,
		adminUser: adminUser, adminPassword: adminPassword, lokiPassword: lokiPassword,
	}), 0o600, dryRun); err != nil {
		return err
	}

	// Only meaningful for dns01; written either way so switching modes needs no extra step.
	//
	// Except for an unknown provider with no token: the operator renamed CHANGEME_VARIABLE_NAME by
	// hand, upgrade cannot read that name back, and a rewrite would drop their credential. So an
	// existing file written for the same provider is kept. Ceiling: an explicitly empty PSTACK_DNS_TOKEN cannot blank it, and extra
	// variables beside a KNOWN provider's token are still dropped.
	dnsPath := filepath.Join(controlDir, "dns.env")
	_, statErr := os.Stat(dnsPath)
	if _, known := DNSTokenVar[dnsProvider]; dnsProvider != "" && !known && opts.Token == "" && statErr == nil && prevProvider == dnsProvider {
		if dryRun {
			fmt.Fprintf(out, "  [dry-run] keep %s\n", dnsPath)
		}
	} else if err := write(out, dnsPath, dnsEnvFile(dnsProvider, opts.Token), 0o600, dryRun); err != nil {
		return err
	}

	// 0644, not 0600 like its neighbours: the Loki image runs as uid 10001 and must read it, and it holds
	// no credential. The password stays in .env and reaches Traefik only as a hash.
	//
	// Written only when absent. Once it exists it is the API's file (PUT /api/logging renders it): a
	// rewrite here would drop a saved S3 schema period and make every log in S3 unreadable. So a kept
	// file also skips write's re-chmod; the API writes it 0644.
	if logging == Loki {
		path := filepath.Join(controlDir, "loki", "config.yaml")
		if _, err := os.Stat(path); err == nil {
			if dryRun {
				fmt.Fprintf(out, "  [dry-run] keep %s\n", path)
			}
		} else if err := write(out, path, pstack.LokiConfig, 0o644, dryRun); err != nil {
			return err
		}
	}

	// Grafana's Loki datasource. 0644 like Loki's config: Grafana runs as uid 472, and the file holds no
	// credential. Always written: nothing else owns it.
	if logging == Loki {
		if err := write(out, filepath.Join(controlDir, "grafana", "datasources", "loki.yaml"), pstack.GrafanaDatasources, 0o644, dryRun); err != nil {
			return err
		}
	}

	// ── 4. Bring it up ──────────────────────────────────────────────────────────────────────────
	upCmd := "docker compose -p " + ControlProject + " -f " + swarm.Shq(composePath) + " up -d --remove-orphans"
	up := runner.Run(upCmd, exec.RunOptions{Label: "control stack up"})
	// A fresh attachable overlay is set up on this node by its first attachment, and a container
	// starting beside that one can get "network preview-ingress not found" (seen on a fresh Hetzner
	// host). `up -d` is idempotent: one retry.
	if said := up.Stderr + up.Stdout; !up.OK && strings.Contains(said, "network") && strings.Contains(said, "not found") {
		time.Sleep(healthPoll)
		up = runner.Run(upCmd, exec.RunOptions{Label: "control stack up"})
	}
	if !up.OK {
		return errors.New("control stack failed to start:\n" + exec.Indent(firstOf(up.Stderr, up.Stdout)))
	}

	// ── 5. Prove it ─────────────────────────────────────────────────────────────────────────────
	// `up -d` exits 0 as soon as the containers are *created*. A container that crash-loops still
	// gets you a zero here, so `init` would print success over a dead control plane. The image ships
	// a HEALTHCHECK against /api/health; wait for it and report what actually happened.
	if !dryRun {
		health := waitHealthy(runner)
		if health != "healthy" {
			return errors.New("control stack started but the API never became healthy (last state: " + health + ").\n" +
				"  docker compose -p " + ControlProject + " logs pstack\n" +
				"  docker compose -p " + ControlProject + " ps")
		}
	}

	// ── 5b. The node agent ──────────────────────────────────────────────────────────────────────
	// pstack-agent reports each node's disk, memory and load (internal/nodestats). This node always
	// runs it as a local container; on swarm a global service covers every other node
	// (`node.id!=<self>`), so the manager never reports twice. Never fatal: without the agent every guard is inert
	// (unknown is never pressure), which is the host's behaviour before 0.45.0. Init is the agent's
	// only creator (invariant 12), so `pstack upgrade`, `pstack ui` and `pstack logging` recreate it
	// by re-running this step.
	agentImage := firstOf(opts.AgentImage, nodestats.AgentImage)
	var agentNotes []string
	agentNote := func(what string, r exec.Result) {
		first, _, _ := strings.Cut(strings.TrimSpace(firstOf(r.Stderr, r.Stdout)), "\n")
		agentNotes = append(agentNotes, "  note      "+what+" did not start: "+first)
	}
	self := ""
	if orchestrator == spec.Swarm {
		self = strings.TrimSpace(runner.Run("docker info --format '{{.Swarm.NodeID}}'", exec.RunOptions{Label: "swarm node id"}).Stdout)
	}
	ctr := runner.Run(nodestats.AgentContainerCmd(pstack.AgentScript, agentImage), exec.RunOptions{Label: "node agent"})
	if !ctr.OK {
		agentNote(nodestats.AgentName, ctr)
	}
	if orchestrator == spec.Swarm {
		// A live "" would create the service with no constraint, and this node would report twice
		// (NP-R10). A dry run reads no id, so it prints the unconstrained form.
		if self == "" && !dryRun {
			agentNotes = append(agentNotes, "  note      "+nodestats.AgentName+" service not created: no swarm node id")
		} else if svc := runner.Run(nodestats.AgentServiceCmd(pstack.AgentScript, agentImage, self), exec.RunOptions{Label: "node agent service"}); !svc.OK {
			agentNote(nodestats.AgentName+" service", svc)
		}
	}

	// ── 6. What to do next ──────────────────────────────────────────────────────────────────────
	// control.<domain>, not the long-gone pstack.<domain> — the hostnames split when the API and UI
	// got their own routers.
	uiURL := "https://control." + domain
	apiURL := "https://api." + domain
	dry := ""
	if dryRun {
		dry = ", dry-run"
	}
	previews := "docker compose on this host"
	if orchestrator == spec.Swarm {
		previews = "docker stack deploy on this swarm (one manager; add workers from the Swarm page)"
	}
	lines := []string{
		"",
		"control stack up  (project " + ControlProject + dry + ")",
		"  config    " + composePath,
		"  registry  " + filepath.Join(dataDir, "deployments"),
		"  networks  " + netIngress + ", " + netShared + "   (" + driver + "; declare both as `external: true` in every per-PR compose file)",
	}
	lines = append(lines, subnetNotes...)
	lines = append(lines, "  previews  "+previews)
	// Only after the container started (a dry run's OK included): a failed agent leaves its note
	// alone, never a line that reads as live guards (NP-R11).
	if ctr.OK {
		lines = append(lines, "  agent     "+nodestats.AgentName+" ("+agentImage+")")
	}
	lines = append(lines, agentNotes...)
	if orchestrator == spec.Swarm {
		lines = append(lines, "            workers need "+swarm.PortList()+" open to and from this host")
	}
	if logging == Loki {
		lines = append(lines, "  logging   loki at https://loki."+domain+" (push only); services without `logging:` ship to it")
		lines = append(lines, "  grafana   https://grafana."+domain)
	}
	envPath := filepath.Join(controlDir, ".env")
	lines = append(lines,
		"",
		"next:",
		"  1. UI          "+uiURL,
		"     DNS must already answer for "+domain+" and *."+domain+"; the wildcard certificate is",
		"     requested on first request and can take a minute (docs/bootstrap.md §10 if it never arrives).",
		"  2. Health      curl -sf "+apiURL+"/api/health",
		"  3. Submit      curl -X PUT "+apiURL+"/api/deployments/<id> \\",
		`                   -H "Authorization: Bearer $PSTACK_TOKEN" \`,
		"                   -H 'content-type: application/json' \\",
		`                   -d '{"spec": "<preview.yml>", "compose": "<docker-compose.yml>"}'`,
		"                 then POST /api/deployments/<id>/up. A spec with `stack: pr-${PR}` needs",
		"                 its variables on every call (…?PR=7) — and the SAME ones on `down`, or",
		"                 teardown targets a different stack than deploy created. Full route list:",
		"                 the header of internal/api/server.go. Or just use the UI.",
		"  4. Upgrade     pstack upgrade  — reads this .env so the token, domain and challenge",
		"                 mode all survive. Never from inside the control stack; SSH in.",
		"  5. Rotate      PSTACK_TOKEN=<new> pstack init …  — re-running rewrites .env and recreates",
		"                 the container. Omit it entirely to be handed a fresh one. The only copy",
		"                 lives in "+envPath+" (0600); the DNS credential is a",
		"                 separate secret in dns.env and is not affected.",
		"",
	)
	if generated {
		lines = append(lines, "  PSTACK_TOKEN="+pstackToken+"\n  ^ generated — this is the ONLY time it is printed. Store it now.")
	} else {
		lines = append(lines, "  PSTACK_TOKEN: taken from the environment (stored 0600 in "+envPath+")")
	}
	lines = append(lines, "")
	fmt.Fprintln(out, strings.Join(lines, "\n"))
	return nil
}

// tagFlag is the ` --tag <image>` suffix a hint carries when the image is not the default.
func tagFlag(image, def string) string {
	if image == def {
		return ""
	}
	return " --tag " + image
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// waitHealthy polls the pstack container's HEALTHCHECK. Asking Compose for the id rather than
// assuming `<project>-<service>-1` keeps this correct if the container is renamed or scaled.
//
// Bounded at ~60s: the health check itself has a start period, and a control plane that needs
// longer than a minute to answer its own liveness route has something to say in its logs.
func waitHealthy(runner exec.Runner) string {
	probe := "cid=$(docker compose -p " + ControlProject + " ps -q pstack) && [ -n \"$cid\" ] && " +
		"docker inspect -f '{{.State.Health.Status}}' \"$cid\""
	last := "unknown"
	for i := 0; i < 30; i++ {
		r := runner.Run(probe, exec.RunOptions{Label: "health"})
		if s := strings.TrimSpace(r.Stdout); s != "" {
			last = s
		}
		if last == "healthy" {
			return last
		}
		// `unhealthy` is only reported after the start period AND the retry budget, so it is a verdict,
		// not a transient — waiting longer just delays the same error.
		if last == "unhealthy" {
			return last
		}
		time.Sleep(healthPoll)
	}
	return last
}

type envValues struct {
	ui            UI
	uiImage       string
	orchestrator  spec.Orchestrator
	dataDir       string
	domain        string
	acmeEmail     string
	dnsProvider   string
	image         string
	pstackToken   string
	adminUser     string
	adminPassword string
	lokiPassword  string
}

// envFile is the values every `${...}` in the compose template reads. Compose loads this from `.env`.
func envFile(v envValues) string {
	uiImage, uiVar := v.uiImage, "PSTACK_UI_IMAGE"
	if v.ui == Hearth {
		uiVar = "PSTACK_UI_HEARTH_IMAGE"
		if uiImage == "" {
			uiImage = "pstack-ui-hearth:local"
		}
	} else if uiImage == "" {
		uiImage = "pstack-ui:local"
	}
	lines := []string{
		"# Written by `pstack init`. Compose reads this file from the project directory at `up` time.",
		"# Re-run `pstack init` to change anything here rather than editing by hand — the two must agree.",
		"#",
		"# Compose expands `${...}` inside these values. A literal `$` must be written `$$`.",
		"",
		"DATA_DIR=" + v.dataDir,
		"DOMAIN=" + v.domain,
		// Only meaningful with --ui advanced; harmless otherwise, and having it present means
		// switching modes is a re-run of `init` rather than an .env edit.
		uiVar + "=" + uiImage,
		"ACME_EMAIL=" + v.acmeEmail,
		"DNS_PROVIDER=" + v.dnsProvider,
		"PSTACK_IMAGE=" + v.image,
		"# How previews deploy: swarm (docker stack deploy) or compose. `pstack upgrade` keeps it.",
		"PSTACK_ORCHESTRATOR=" + string(v.orchestrator),
		"",
		"# Root bearer token for the API. Every route except health, the probe, the OpenAPI description",
		"# and sign-in needs it, a session or a share link.",
		"PSTACK_TOKEN=" + v.pstackToken,
		"",
	}
	// The pair the compose template already passes through as ${PSTACK_ADMIN_USER:-} — until this was
	// written it resolved to nothing on every host, so the flags existed and the account never
	// appeared. Written only when BOTH are set: `serve` honours nothing less, and an empty
	// `PSTACK_ADMIN_PASSWORD=` line reads like a slot to fill in by hand, which is the one way to
	// create an account that does NOT work (the file is read at `up` time, and by then the users
	// table decides). After first boot these are inert; `POST /api/auth/bootstrap` is the other door.
	if v.adminUser != "" && v.adminPassword != "" {
		lines = append(lines,
			"# The first admin account, created on FIRST BOOT ONLY — honoured while the users table is",
			"# empty and inert forever after. Remove them once you have signed in; nothing re-reads them.",
			"PSTACK_ADMIN_USER="+v.adminUser,
			"PSTACK_ADMIN_PASSWORD="+v.adminPassword,
			"",
		)
	}
	// Present whenever a password exists — generated under --logging loki, or carried back on a
	// logging-off re-run — so a fresh host with none stays byte-identical. Compose interpolates it
	// into the loki container's push-url label; upgrade and `pstack logging` read it back.
	if v.lokiPassword != "" {
		lines = append(lines,
			"# Loki's push password. Every node's log plugin sends it; Traefik checks its {SHA} hash.",
			"# `pstack upgrade` and `pstack logging` keep it; turning Loki on generates one if none exists.",
			"LOKI_PUSH_PASSWORD="+v.lokiPassword,
			"",
		)
	}
	return strings.Join(lines, "\n")
}

// AcmeChallengeArgs is Traefik's ACME challenge flags for the chosen mode, at the template's indentation.
//
// HTTP-01 needs no credential: Traefik answers on the `web` entrypoint over port 80. The
// web→websecure redirect does NOT break it — Traefik installs an internal ACME router at maximum
// priority that bypasses the redirect for `/.well-known/acme-challenge/`. Port 80 must be reachable
// from the internet, which is the one hard requirement.
func AcmeChallengeArgs(challenge Challenge, provider string) string {
	if challenge == HTTP01 {
		return strings.Join([]string{
			"      - --certificatesresolvers.le.acme.httpchallenge=true",
			"      # Must be the :80 entrypoint, and :80 must be reachable from the internet.",
			"      - --certificatesresolvers.le.acme.httpchallenge.entrypoint=web",
		}, "\n")
	}
	// (The TS appended `provider ? '' : ''` — nothing either way; the provider reaches Traefik via
	// ${DNS_PROVIDER} in .env.)
	return strings.Join([]string{
		"      - --certificatesresolvers.le.acme.dnschallenge=true",
		"      - --certificatesresolvers.le.acme.dnschallenge.provider=${DNS_PROVIDER}",
		"      # Ask the authoritative resolvers directly so a stale local cache cannot fail the",
		"      # propagation check.",
		"      - --certificatesresolvers.le.acme.dnschallenge.resolvers=1.1.1.1:53",
		"      - --certificatesresolvers.le.acme.dnschallenge.propagation.delaybeforechecks=30s",
	}, "\n")
}

// AcmeRouterLabels is the TLS labels on the control router.
//
// dns01 requests ONE wildcard from a single always-on router; every other router (including every
// per-PR one) sets `tls=true` alone and inherits it by SNI. Adding `certresolver` to another router
// makes Traefik order a SEPARATE certificate for it — the rate-limit trap.
//
// http01 cannot do wildcards at all, so each router resolves its own certificate on first request.
func AcmeRouterLabels(challenge Challenge) string {
	if challenge == HTTP01 {
		return strings.Join([]string{
			"      # HTTP-01 cannot issue wildcards, so each hostname resolves its own certificate on its",
			"      # first HTTPS request. Per-PR routers therefore need `tls.certresolver=le` too — unlike",
			"      # the dns01 setup, where they must NOT have it.",
			"      - traefik.http.routers.pstack-ui.tls=true",
			"      - traefik.http.routers.pstack-ui.tls.certresolver=le",
			"      - traefik.http.routers.pstack-api.tls=true",
			"      - traefik.http.routers.pstack-api.tls.certresolver=le",
		}, "\n")
	}
	return strings.Join([]string{
		"      # THE ONE ROUTER THAT REQUESTS THE WILDCARD. Every other router — including every per-PR",
		"      # service — sets `tls=true` and NOTHING else, inheriting this certificate by SNI. Adding",
		"      # `certresolver` to a per-PR router orders a separate certificate and burns the",
		"      # ~50-per-week limit. The wildcard matches ONE label: `backend-pr-1.${DOMAIN}` is covered,",
		"      # `backend.pr-1.${DOMAIN}` is not — flatten per-PR hostnames with dashes.",
		"      - traefik.http.routers.pstack-ui.tls=true",
		"      - traefik.http.routers.pstack-ui.tls.certresolver=le",
		"      - traefik.http.routers.pstack-ui.tls.domains[0].main=${DOMAIN}",
		"      - traefik.http.routers.pstack-ui.tls.domains[0].sans=*.${DOMAIN}",
		"      - traefik.http.routers.pstack-api.tls=true",
	}, "\n")
}

// SwarmProviderArgs is Traefik's swarm provider, in swarm mode only. Both providers run: docker for
// the control stack's own containers (and any compose-mode preview), swarm for the stacks.
// `exposedbydefault=false` on both for the same reason — routing is opt-in.
func SwarmProviderArgs(orchestrator spec.Orchestrator) string {
	if orchestrator != spec.Swarm {
		return "      # (compose mode: no swarm provider)"
	}
	return strings.Join([]string{
		"      - --providers.swarm=true",
		"      - --providers.swarm.exposedbydefault=false",
		"      - --providers.swarm.network=preview-ingress",
	}, "\n")
}

// WakeRouterLabels is the catch-all router for wake-on-call. A Go regexp over any depth under the
// domain, so a sleeping stack's subdomain subtree (`a.web-pr-1.<d>`) wakes it too; the exact
// control routers still win on priority; `$$` is how a literal `$` survives compose's interpolation of this file, and the dots are
// escaped here (the template cannot, it only knows `${DOMAIN}`).
func WakeRouterLabels(domain string) string {
	re := spec.EscapeHostRegexp(domain)
	return strings.Join([]string{
		"      - traefik.http.routers.pstack-wake.rule=HostRegexp(`^([a-z0-9-]+\\.)+" + re + "$$`)",
		"      - traefik.http.routers.pstack-wake.priority=1",
		"      - traefik.http.routers.pstack-wake.entrypoints=websecure",
		"      - traefik.http.routers.pstack-wake.tls=true",
		"      - traefik.http.routers.pstack-wake.service=pstack",
	}, "\n")
}

// ControlUIService is which Traefik service `control.<domain>` routes to.
//
// The ROUTER stays on the pstack container in both modes so the TLS labels render identically;
// only its target changes. Traefik happily lets a router declared on one container reference a
// loadbalancer service declared on another, which keeps this a one-line swap.
func ControlUIService(ui UI) string {
	if ui.HasContainer() {
		return strings.Join([]string{
			"      # " + strings.ToUpper(string(ui)[:1]) + string(ui)[1:] + " UI selected: control.<domain> serves the SPA container below. The API",
			"      # still serves the basic UI on api.<domain>, so a broken UI image never leaves this",
			"      # host without an interface.",
			"      - traefik.http.routers.pstack-ui.service=advanced-ui",
		}, "\n")
	}
	return "      - traefik.http.routers.pstack-ui.service=pstack"
}

// controlLogCap is the json-file cap the template's pstack service carries, for the services init
// appends to it. Docker caps no container log by default; Traefik's is smaller, in the template.
const controlLogCap = "    logging:\n      driver: json-file\n      options:\n        max-size: 50m\n        max-file: \"3\""

// AdvancedUIService is the optional advanced-UI container. Omitted entirely in basic mode — not
// merely disabled.
//
// The service is named `advanced-ui` in both container modes: routing, the domains API and upgrade
// detection all target that name, and only the image differs.
func AdvancedUIService(ui UI) string {
	if !ui.HasContainer() {
		return ""
	}
	image, build := "${PSTACK_UI_IMAGE}", "pstack build-image --ui"
	if ui == Hearth {
		image, build = "${PSTACK_UI_HEARTH_IMAGE}", "pstack build-image --ui hearth"
	}
	var uiLabel []string
	if ui == Hearth {
		uiLabel = []string{"      - " + UILabel + "=hearth"}
	}
	return strings.Join(append(append([]string{
		"",
		"  # The opt-in " + string(ui) + " UI (`pstack init --ui " + string(ui) + "`). A static SPA behind nginx, which",
		"  # proxies /api/ back to the pstack container so the browser stays same-origin and needs no",
		"  # CORS. Build it with `" + build + "`.",
		"  advanced-ui:",
		"    image: " + image,
		"    restart: unless-stopped",
		controlLogCap,
		"    depends_on: [pstack]",
		"    networks: [preview-ingress]",
		"    labels:",
		"      - traefik.enable=true",
		"      - traefik.docker.network=preview-ingress",
		"      # No router here: control.<domain> is declared on the pstack container (so the TLS",
		"      # labels stay in one place) and points at this service by name.",
		"      - traefik.http.services.advanced-ui.loadbalancer.server.port=80",
	}, uiLabel...), ""), "\n")
}

// LokiService is the opt-in Loki container, appended after the advanced UI at the same marker.
// Omitted entirely unless logging is loki: the template gains no line of its own, so every host
// without it renders byte-identical.
//
// Pushes arrive through Traefik's websecure entrypoint. Traefik, Grafana and pstack (which reads the
// query API for GET …/logs/query) are the other members of the `logs` network. The password is hashed HERE because compose cannot hash: `{SHA}`, not bcrypt,
// because Traefik checks it on every push — about one per container per second — and a 128-bit
// random secret needs no slow hash. The discovery label keeps `${LOKI_PUSH_PASSWORD}` for compose to
// fill from .env, so the password itself is never in this file.
func LokiService(logging Logging, challenge Challenge, password string) string {
	if logging != Loki {
		return ""
	}
	sum := sha1.Sum([]byte(password))
	lines := []string{
		"",
		"  # Loki, opt-in (`pstack init --logging loki`). Every node's loki log plugin pushes the logs of",
		"  # each preview container here, through Traefik at loki.${DOMAIN}.",
		"  loki:",
		"    image: grafana/loki:" + swarm.LokiVersion,
		"    restart: unless-stopped",
		controlLogCap,
		"    # Traefik and pstack share this network; pstack reads the query API. Never preview-ingress: Loki has",
		"    # no auth, and every preview container sits on preview-ingress — any could read every stack's logs.",
		"    networks: [logs]",
		`    command: ["-config.file=/etc/loki/config.yaml"]`,
		"    environment:",
		"      GOMEMLIMIT: 1600MiB",
		// Read only with S3 storage, from the file the API writes. The env is fixed when the container is
		// created and survives `docker restart`, so init sets it, not the API's apply.
		"      AWS_SHARED_CREDENTIALS_FILE: /etc/loki/s3-credentials",
		"    volumes:",
		"      - ./loki:/etc/loki:ro      # the directory, not the file: a renamed-in file is not seen through a file mount",
		"      - loki:/loki",
		"    healthcheck:",
		`      test: ["CMD", "/usr/bin/loki", "-health"]   # distroless image: no shell, wget or curl`,
		"      start_period: 30s",
		"      interval: 30s",
		"      timeout: 10s",
		"      retries: 3",
		"    labels:",
		"      - traefik.enable=true",
		"      - traefik.docker.network=pstack-control_logs",
		"      - traefik.http.routers.pstack-loki.rule=Host(`loki.${DOMAIN}`) && PathPrefix(`/loki/api/v1/push`)",
		"      - traefik.http.routers.pstack-loki.entrypoints=websecure",
		"      # TLS follows the challenge: tls=true alone under DNS-01 (the wildcard covers loki.), plus",
		"      # its own certresolver under HTTP-01. Backwards orders a second certificate, or none at all.",
		"      - traefik.http.routers.pstack-loki.tls=true",
	}
	if challenge == HTTP01 {
		lines = append(lines, "      - traefik.http.routers.pstack-loki.tls.certresolver=le")
	}
	return strings.Join(append(lines,
		"      - traefik.http.routers.pstack-loki.middlewares=pstack-loki-auth",
		"      - traefik.http.middlewares.pstack-loki-auth.basicauth.users=pstack:{SHA}"+base64.StdEncoding.EncodeToString(sum[:]),
		"      - traefik.http.services.pstack-loki.loadbalancer.server.port=3100",
		"      # How deploys find Loki: pstack reads this label off the running container and hands it to",
		"      # every service it injects as loki-url.",
		"      - "+PushURLLabel+"=https://pstack:${LOKI_PUSH_PASSWORD}@loki.${DOMAIN}/loki/api/v1/push",
		"",
	), "\n")
}

// GrafanaService is the Grafana container, appended after LokiService at the same marker and, like it,
// omitted entirely unless logging is loki: Loki's query API is on the logs network only, so Grafana
// (and pstack's redacted GET …/logs/query) is how its logs are read. Sign-in is pstack's. Traefik's forwardAuth asks pstack about every request and
// Grafana trusts the two headers pstack answers with, so the network, the stripped headers and the
// router priority below are the whole of its auth. The block's comments say why each one holds.
func GrafanaService(logging Logging, challenge Challenge) string {
	if logging != Loki {
		return ""
	}
	lines := []string{
		"",
		"  # Grafana, with --logging loki: the reader for Loki. Signed in with pstack accounts (forwardAuth).",
		"  grafana:",
		"    image: grafana/grafana:" + GrafanaVersion + "    # not -slim (no bundled plugins), not -distroless (no curl for the health check)",
		"    restart: unless-stopped",
		controlLogCap,
		"    # The logs network ONLY. Never preview-ingress, never a published port: anything that reaches",
		"    # :3000 directly can send X-WEBAUTH-USER and be anyone. Only Traefik, Loki and pstack share it.",
		"    networks: [logs]",
		"    volumes:",
		"      - grafana:/var/lib/grafana      # users, preferences, and the Drilldown plugin download",
		"      - ./grafana/datasources:/etc/grafana/provisioning/datasources:ro",
		"    environment:",
		"      GF_SERVER_DOMAIN: grafana.${DOMAIN}",
		"      GF_SERVER_ROOT_URL: https://grafana.${DOMAIN}/",
		"      # Sign-in: Traefik's forwardAuth asks pstack, and pstack's answer is these two headers.",
		`      GF_AUTH_PROXY_ENABLED: "true"`,
		"      GF_AUTH_PROXY_HEADER_NAME: X-WEBAUTH-USER",
		"      GF_AUTH_PROXY_HEADER_PROPERTY: username",
		"      GF_AUTH_PROXY_HEADERS: Role:X-WEBAUTH-ROLE",
		`      GF_AUTH_PROXY_AUTO_SIGN_UP: "true"`,
		"      # false: no grafana_session of Grafana's own, so pstack decides EVERY request and a pstack",
		"      # sign-out applies on the next one.",
		`      GF_AUTH_PROXY_ENABLE_LOGIN_TOKEN: "false"`,
		"      # Never GF_AUTH_DISABLE_LOGIN: it unregisters the proxy client and silently turns sign-in off.",
		`      GF_AUTH_DISABLE_LOGIN_FORM: "true"`,
		`      GF_AUTH_DISABLE_SIGNOUT_MENU: "true"`,
		`      GF_AUTH_BASIC_ENABLED: "false"`,
		`      GF_AUTH_ANONYMOUS_ENABLED: "false"`,
		`      GF_USERS_ALLOW_SIGN_UP: "false"`,
		`      GF_USERS_ALLOW_ORG_CREATE: "false"`,
		"      GF_USERS_AUTO_ASSIGN_ORG_ROLE: Viewer",
		"      # No built-in `admin` row, so a pstack user named admin is a user, not the server admin.",
		`      GF_SECURITY_DISABLE_INITIAL_ADMIN_CREATION: "true"`,
		"      # Previews on *.${DOMAIN} are same-site with Grafana: SameSite does not stop their POSTs.",
		`      GF_SECURITY_CSRF_ALWAYS_CHECK: "true"`,
		`      GF_SECURITY_COOKIE_SECURE: "true"`,
		`      GF_SECURITY_DISABLE_GRAVATAR: "true"`,
		"      # Off: a WebSocket passes forwardAuth once, at the upgrade, and would outlive a pstack sign-out.",
		`      GF_LIVE_MAX_CONNECTIONS: "0"`,
		"      # Off: an Editor could publish log panels to snapshots.raintank.io, outside verify.",
		`      GF_SNAPSHOTS_EXTERNAL_ENABLED: "false"`,
		`      GF_ANALYTICS_REPORTING_ENABLED: "false"`,
		`      GF_ANALYTICS_CHECK_FOR_UPDATES: "false"`,
		`      GF_ANALYTICS_CHECK_FOR_PLUGIN_UPDATES: "false"`,
		`      GF_NEWS_NEWS_FEED_ENABLED: "false"`,
		`      GF_PLUGINS_PREINSTALL_AUTO_UPDATE: "false"`,
		"      # Default preinstalls with no datasource here. Logs Drilldown (grafana-lokiexplore-app) stays.",
		"      GF_PLUGINS_DISABLE_PLUGINS: grafana-pyroscope-app,grafana-exploretraces-app,grafana-metricsdrilldown-app,grafana-advisor-app",
		"    healthcheck:",
		`      test: ["CMD", "curl", "-fsS", "-o", "/dev/null", "http://localhost:3000/api/health"]`,
		"      start_period: 60s",
		"      interval: 30s",
		"      timeout: 5s",
		"      retries: 3",
		"    labels:",
		"      - traefik.enable=true",
		"      - traefik.docker.network=pstack-control_logs",
		"      - traefik.http.routers.pstack-grafana.rule=Host(`grafana.${DOMAIN}`)",
		"      # A deployment routed to grafana.<domain> before this release has a rule of the same length",
		"      # (autolabel's Host(`…`)), and equal priority is a coin toss for who gets the Grafana cookie.",
		"      - traefik.http.routers.pstack-grafana.priority=10000",
		"      - traefik.http.routers.pstack-grafana.entrypoints=websecure",
		"      # TLS follows the challenge, exactly like pstack-loki: tls=true alone under DNS-01 (the wildcard",
		"      # covers grafana.), plus its own certresolver under HTTP-01.",
		"      - traefik.http.routers.pstack-grafana.tls=true",
	}
	if challenge == HTTP01 {
		lines = append(lines, "      - traefik.http.routers.pstack-grafana.tls.certresolver=le")
	}
	return strings.Join(append(lines,
		"      - traefik.http.routers.pstack-grafana.middlewares=pstack-grafana-auth",
		"      # pstack, by service name, over preview-ingress, the network Traefik already reaches pstack on",
		"      # (the advanced UI's nginx dials the same name).",
		"      - traefik.http.middlewares.pstack-grafana-auth.forwardauth.address=http://pstack:7878/api/auth/grafana/verify",
		"      - traefik.http.middlewares.pstack-grafana-auth.forwardauth.trustForwardHeader=false",
		"      # EVERY header Grafana reads: header_name plus each GF_AUTH_PROXY_HEADERS value. Traefik deletes",
		"      # a listed header from the client's request unconditionally and passes an unlisted one through.",
		"      - traefik.http.middlewares.pstack-grafana-auth.forwardauth.authResponseHeaders=X-WEBAUTH-USER,X-WEBAUTH-ROLE",
		"      - traefik.http.services.pstack-grafana.loadbalancer.server.port=3000",
		"",
	), "\n")
}

// traefikBlock isolates the "  traefik:" service from the template: from its key to the line just
// before the next top-level (2-space-indented, non-blank-third-column) line — a service key or the
// header comment above one. Only the networks anchor needs this: it is byte-identical to the
// advanced UI's own networks line (AdvancedUIService), which sits later in the file. Scoping the
// check to Traefik's own block means a template edit that removes ONLY Traefik's copy fails by name,
// instead of the advanced UI's copy silently standing in for it.
func traefikBlock(template string) string { return blockOf(template, "traefik") }

// pstackBlock is traefikBlock for the "  pstack:" service: LokiWiring's and ScalerWiring's networks anchor.
func pstackBlock(template string) string { return blockOf(template, "pstack") }

func blockOf(template, key string) string {
	start := strings.Index(template, "  "+key+":\n")
	if start < 0 {
		return ""
	}
	lines := strings.Split(template[start:], "\n")
	end := len(lines)
	for i := 1; i < len(lines); i++ {
		if len(lines[i]) > 2 && lines[i][:2] == "  " && lines[i][2] != ' ' {
			end = i
			break
		}
	}
	return strings.Join(lines[:end], "\n")
}

// identity returns s: the "search the whole template" haystack for LokiWiring's anchors that have
// only one possible home.
func identity(s string) string { return s }

// LokiWiring is the rest of Loki's plumbing: Traefik and pstack join the `logs` network (pstack to
// read Loki's query API; owner, 2026-12-03), and the file declares the `loki` and `grafana` volumes
// and that network. pstack's line is the one logging-only difference in its service block, so
// `pstack logging loki|off` recreates pstack. Literal edits of lines the template already has,
// not new markers — every marker leaves a line behind when it renders "off", so a new one would change
// the compose file of every existing host.
//
// Each anchor is checked before it is replaced (strings.Replace with n=1, rule 8), so a template edit
// that moves one fails init by name instead of rendering a Loki that Traefik cannot reach. The
// networks anchor is checked inside `haystack`, scoped to Traefik's own block: the advanced UI's
// identical networks line would otherwise stand in for a Traefik line a template edit actually
// removed, passing the check and then getting edited in Traefik's place. Ordered, never a map (rule
// 5): the first missing anchor is the one named.
func LokiWiring(template string, logging Logging) (string, error) {
	if logging != Loki {
		return template, nil
	}
	for _, e := range []struct {
		what, anchor, with string
		haystack           func(string) string
	}{
		{"Traefik networks line", "    networks: [preview-ingress]\n", "    networks: [preview-ingress, logs]\n", traefikBlock},
		{"pstack networks line", "    networks: [preview-ingress, preview-shared]\n", "    networks: [preview-ingress, preview-shared, logs]\n", pstackBlock},
		{"letsencrypt volume", "volumes:\n  letsencrypt:\n", "volumes:\n  letsencrypt:\n  loki:\n  grafana:\n", identity},
		{"preview-shared network", "  preview-shared:\n    external: true\n", "  preview-shared:\n    external: true\n  logs: {}\n", identity},
	} {
		if !strings.Contains(e.haystack(template), e.anchor) {
			return "", fmt.Errorf("the control template has no %s (%q) for --logging loki to extend", e.what, e.anchor)
		}
		template = strings.Replace(template, e.anchor, e.with, 1)
	}
	return template, nil
}

// ScalerService is the opt-in worker scaler, appended after Grafana at the same marker. Omitted entirely
// when off, so every host without it renders byte-identical.
func ScalerService(on bool) string {
	if !on {
		return ""
	}
	return strings.Join([]string{
		"",
		"  # Worker scaler, opt-in (`pstack init --scaler on`). Adds and removes swarm workers through",
		"  # OpenTofu (docs/worker-scaler-design.md). No docker socket, no ports.",
		"  scaler:",
		"    image: ${PSTACK_IMAGE}",
		`    command: ["pstack", "scaler"]`,
		`    user: "0:0"`,
		"    restart: unless-stopped",
		"    stop_grace_period: 5m",
		controlLogCap,
		"    # Only pstack shares this network: the scaler sends the root token to pstack, and any preview",
		"    # on preview-ingress could answer to that name.",
		"    networks: [scaler]",
		"    environment:",
		"      PSTACK_API_URL: http://pstack:7878",
		"      PSTACK_TOKEN: ${PSTACK_TOKEN}",
		"    volumes:",
		"      - ${DATA_DIR}/scaler:/state",
		"    healthcheck:",
		"      disable: true   # the image's check polls an API this container does not serve",
		"",
	}, "\n")
}

// ScalerWiring is LokiWiring for the scaler: pstack joins the `scaler` network and the file declares
// it. Run after LokiWiring, so `scaler: {}` lands between `preview-shared` and `logs`. The networks
// anchor is checked inside pstack's own block, for traefikBlock's reason, and is a prefix with no `]`:
// LokiWiring has already put `, logs]` on that line when both are on.
func ScalerWiring(template string, on bool) (string, error) {
	if !on {
		return template, nil
	}
	for _, e := range []struct {
		what, anchor, with string
		haystack           func(string) string
	}{
		{"pstack networks line", "    networks: [preview-ingress, preview-shared", "    networks: [preview-ingress, preview-shared, scaler", pstackBlock},
		{"preview-shared network", "  preview-shared:\n    external: true\n", "  preview-shared:\n    external: true\n  scaler: {}\n", identity},
	} {
		if !strings.Contains(e.haystack(template), e.anchor) {
			return "", fmt.Errorf("the control template has no %s (%q) for --scaler on to extend", e.what, e.anchor)
		}
		template = strings.Replace(template, e.anchor, e.with, 1)
	}
	return template, nil
}

// dnsEnvFile is the DNS-01 credential, in its own file because Compose cannot build an environment
// key from a variable — and every provider names its token differently. `env_file:` is the native
// answer: arbitrary keys, one file, no interpolation of the key itself.
func dnsEnvFile(provider, token string) string {
	head := []string{
		"# DNS-01 credential for Traefik (lego). Written by `pstack init`, mode 0600.",
		"# Every lego variable also accepts a `_FILE` suffix if you would rather mount the secret.",
		"# Provider list + exact variable names: https://go-acme.github.io/lego/dns/",
		"",
	}
	varName, known := DNSTokenVar[provider]

	if known && varName == "" {
		return strings.Join(append(head,
			`# provider "`+provider+`" is tokenless: it authenticates from the instance's own identity`,
			"# (AWS instance profile / GCP attached service account). Nothing to store, nothing to rotate.",
			"",
		), "\n")
	}
	if !known {
		return strings.Join(append(head,
			`# provider "`+provider+`" is not one of the names verified in docs/bootstrap.md §3, so the`,
			"# variable it expects is NOT guessed here — a wrong name surfaces as an ACME \"propagation",
			"# timeout\", which sends you debugging DNS instead of this line.",
			"#",
			"# Look it up in lego's provider list above and replace CHANGEME_VARIABLE_NAME:",
			"CHANGEME_VARIABLE_NAME="+token,
			"",
		), "\n")
	}
	return strings.Join(append(head, varName+"="+token, ""), "\n")
}

// ensureDir is mkdir -p, or says what it would have made. A dry run that creates directories is
// not a dry run. mode < 0 means "no explicit mode".
func ensureDir(out io.Writer, path string, dryRun bool, mode os.FileMode) error {
	if dryRun {
		fmt.Fprintf(out, "  [dry-run] mkdir -p %s\n", path)
		return nil
	}
	if err := os.MkdirAll(path, 0o777); err != nil {
		return err
	}
	// Applied separately: `mkdir`'s mode is masked by the process umask, so a 0700 request can land as
	// 0755 — and this directory holds registry credentials.
	if mode != noMode {
		_ = os.Chmod(path, mode)
	}
	return nil
}

// noMode is ensureDir's "leave it to the umask" (the TS passed no mode argument).
const noMode os.FileMode = 1<<32 - 1

// write writes a file at an exact mode.
//
// `chmod` is separate and unconditional because a create-time mode applies only when the file is
// CREATED. `init` is meant to be re-run, so on the second pass a `.env` that someone loosened to
// 0644 would silently stay 0644 — the one file where that matters most.
func write(out io.Writer, path, body string, mode os.FileMode, dryRun bool) error {
	if dryRun {
		// `body.length` — UTF-16 units, not bytes: the compose file carries `—` and `═`.
		fmt.Fprintf(out, "  [dry-run] write %s (%d bytes, mode %s)\n", path, js.Len(body), strconv.FormatUint(uint64(mode), 8))
		return nil
	}
	if err := os.WriteFile(path, []byte(body), 0o666); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

// attachedTo names what besides the control stack is attached to a network: swarm services on any
// node, and plain containers on this one. Docker refuses to remove a network anything is attached
// to, so this is asked BEFORE the control stack goes down — finding out from `network rm` would leave
// the control plane down with the network still there.
func attachedTo(runner exec.Runner, net string) []string {
	var found []string
	members := runner.Run("docker network inspect -f '{{range .Containers}}{{.Name}} {{end}}' "+net,
		exec.RunOptions{Label: "network " + net + " members"})
	for _, n := range strings.Fields(members.Stdout) {
		if !strings.HasPrefix(n, ControlProject+"-") {
			found = append(found, n)
		}
	}
	// A service's tasks on a worker are invisible to `.Containers` above, which only sees this node.
	id := strings.TrimSpace(runner.Run("docker network inspect -f '{{.ID}}' "+net+" 2>/dev/null",
		exec.RunOptions{Label: "network " + net + " id"}).Stdout)
	if id == "" {
		return found
	}
	services := runner.Run("docker service ls -q 2>/dev/null | xargs -r docker service inspect --format '{{.Spec.Name}} {{range .Spec.TaskTemplate.Networks}}{{.Target}} {{end}}' 2>/dev/null",
		exec.RunOptions{Label: "services on " + net})
	for _, line := range strings.Split(services.Stdout, "\n") {
		f := strings.Fields(line)
		for _, target := range f[min(1, len(f)):] {
			if target == id || target == net {
				found = append(found, f[0])
				break
			}
		}
	}
	return found
}

func firstField(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return f[0]
	}
	return ""
}

// addressesIn is how many hosts a CIDR range holds, or 0 when it is not one.
func addressesIn(cidr string) int {
	_, n, err := net.ParseCIDR(cidr)
	if err != nil {
		return 0
	}
	ones, bits := n.Mask.Size()
	if bits-ones >= 31 {
		return 1 << 30
	}
	return 1<<(bits-ones) - 2
}

// DaemonOOMScoreAdjust is dockerd's oom_score_adj: well below every container's 0, so the kernel
// takes a preview's process first. Not -1000, which would exempt it from the killer entirely.
const DaemonOOMScoreAdjust = -900

// protectDaemonCmd writes a systemd drop-in (so the value survives a restart) and applies it to the
// running daemon through /proc (so no restart is needed — restarting dockerd on a loaded manager
// takes every task with it). Idempotent: the file is rewritten with the same bytes, and exit 7 means
// "not root, or no systemd" rather than a failure.
var protectDaemonCmd = fmt.Sprintf(`[ "$(id -u)" = 0 ] && [ -d /run/systemd/system ] || exit 7; `+
	`d=/etc/systemd/system/docker.service.d; `+
	`mkdir -p "$d" && printf '[Service]\nOOMScoreAdjust=%[1]d\n' > "$d/pstack-oom.conf" && systemctl daemon-reload || exit 1; `+
	`for p in $(pgrep -x dockerd); do echo %[1]d > /proc/$p/oom_score_adj; done; true`, DaemonOOMScoreAdjust)

func protectDaemon(runner exec.Runner, out io.Writer, dryRun bool) {
	if dryRun {
		fmt.Fprintln(out, fmt.Sprintf("  [dry-run] would protect docker from the OOM killer (OOMScoreAdjust=%d)", DaemonOOMScoreAdjust))
		return
	}
	res := runner.Run(protectDaemonCmd, exec.RunOptions{Label: "protect docker from the OOM killer"})
	switch {
	case res.OK:
		fmt.Fprintf(out, "  docker is protected from the OOM killer (OOMScoreAdjust=%d)\n", DaemonOOMScoreAdjust)
	case res.Code == 7:
		fmt.Fprintln(out, "  docker is not protected from the OOM killer: that needs root and systemd (OOMScoreAdjust="+strconv.Itoa(DaemonOOMScoreAdjust)+" on docker.service)")
	default:
		fmt.Fprintln(out, "  docker is not protected from the OOM killer: "+firstOf(res.Stderr, res.Stdout))
	}
}
