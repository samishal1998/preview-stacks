// Package cli is argv, dispatch and exit codes. Logic belongs in the modules, not here.
//
// The parser is hand-rolled and positional: flags may appear ANYWHERE, including after the command
// word, `--ui` peeks ahead (a switch for build-image, a value for init), and unrecognised positional
// words accumulate into `cmd` and `sub`. Go's `flag` stops at the first non-flag argument and cobra
// would own the usage text — both would change observable behaviour that the CLI goldens pin.
package cli

import (
	"fmt"
	"net"
	"strings"

	"github.com/samishal1998/preview-stacks/packages/pstack/internal/exec"
)

// Exit codes. The distinct code for leaks lets CI treat "torn down but leaked" differently from
// "teardown errored", which are different problems with different owners.
const (
	ExitOK     = 0
	ExitFailed = 1
	ExitLeaked = 2
	ExitUsage  = 3
)

// Exit is how a command ends: a code and an optional stderr line (`pstack: <msg>`).
type Exit struct {
	Code int
	// Msg is printed to stderr prefixed with `pstack: ` when non-empty.
	Msg string
}

func (e *Exit) Error() string { return e.Msg }

// fail is the `pstack: <msg>` + exit 3 every usage error takes.
func fail(msg string) *Exit { return &Exit{Code: ExitUsage, Msg: msg} }

// Parsed is argv, resolved against the environment defaults.
type Parsed struct {
	Cmd          string
	Sub          string
	File         string
	DryRun       bool
	Level        exec.Level
	Overrides    map[string]string
	OverrideKeys []string
	NoVerify     bool
	Force        bool
	Domain       string
	AcmeEmail    string
	DNSProvider  string
	Challenge    string // http01 | dns01
	Orchestrator string // swarm | compose
	Logging      string // none | loki
	Scaler       string // on | off
	// IngressSubnet / SharedSubnet are the two networks' address ranges under swarm. "" = nobody
	// asked: init keeps an existing network and gives a new one the default. Normalised CIDR.
	IngressSubnet string
	SharedSubnet  string
	// PreviewsOn is where previews may run under swarm: workers | any. "" = nobody asked, and the
	// manager's availability is left as it is.
	PreviewsOn string
	// Arg is the third word: `pstack swarm previews <workers|any>`.
	Arg string
	// Extra is every positional word after Arg: `pstack route assign <name> <deployment>`.
	Extra    []string
	Distro   string
	Format   string
	Tag      string
	UI       string // basic | advanced | hearth
	UIImage  bool
	UIDist   string
	SSHKey   string
	Password string
	// AdminUser / AdminPassword / APIToken are cloud-init's credential flags. Deliberately WITHOUT
	// environment defaults, unlike --password (PSTACK_DASHBOARD_PASSWORD) beside them: an operator's
	// shell has PSTACK_TOKEN set precisely because it is talking to a host that already exists, and a
	// default would silently clone that host's bearer token into a new host's user-data. The pair
	// follows the token because they are the same decision — the credentials of one specific host.
	AdminUser     string
	AdminPassword string
	APIToken      string
	ConfigRepo    string
	// Config / ConfigURL are cloud-init's two ways to carry a `pull config` export onto a new host:
	// the sealed file itself, or a URL the host fetches at boot. Mutually exclusive, and both need
	// PSTACK_CONFIG_KEY — see cloudInit().
	//
	// The PASSPHRASE is deliberately not here and has no flag anywhere: argv is world-readable
	// through `ps`, so it comes from PSTACK_CONFIG_KEY or a no-echo prompt. Keeping it out of this
	// struct also keeps it out of the `t.Errorf("got %+v", p)` that every parser test does.
	Config    string
	ConfigURL string
	// ExtraDomains is `--extra-domain` (repeatable): additional hostnames this host answers on, in
	// place from the first boot rather than added afterwards.
	//
	// The case it exists for: the domain you actually want is still pointing at the OLD host, so you
	// stand up the new one with that domain as the primary — its routers exist immediately and start
	// working the moment DNS moves — and a temporary domain here to use meanwhile.
	//
	// It only ever ADDS. `init` merges these into whatever /api/domains already holds, because
	// removing a domain the operator added through the UI on a re-run would be exactly the silent
	// revert the guard exists to refuse.
	ExtraDomains []string
	// DNSTokenFile is `--dns-token-file`: the PATH to the DNS-01 credential, never the credential.
	// Same reasoning as the passphrase above — a secret in argv is readable by every user on the
	// box through `ps` for as long as the process lives. A path is not a secret, so it may travel
	// here; what it points at never enters this struct.
	DNSTokenFile string
	Out          string
	// In is `-i` — the file `push config` reads. The counterpart of Out.
	In     string
	Yes    bool
	To     string
	Resume bool
	// From / Via / SleepSource are migrate's and forward's addressing: per-invocation, so no env
	// default (route's flags and upgrade --to are the precedent). Their tokens are env-only.
	From        string
	Via         string
	SleepSource bool
	// Stack / App / Container / Shell are ssh's addressing: per-invocation like From and Via above,
	// so no env default.
	Stack     string
	App       string
	Container string
	Shell     string
	// JSON is `--json`: print the API's body instead of the terse lines (`route`).
	JSON bool
	// Typed records which value flags were spelled on the command line, for the commands that
	// must only act on an EXPLICIT --ui / --orchestrator (upgrade, ui).
	Typed map[string]bool
	// Help and Version short-circuit dispatch.
	Help    bool
	Version bool
}

// ParseArgs walks argv. `env` is os.LookupEnv-shaped so a test can pin the defaults.
func ParseArgs(argv []string, env func(string) (string, bool)) (*Parsed, *Exit) {
	get := func(k, def string) string {
		if v, ok := env(k); ok {
			return v
		}
		return def
	}
	or := func(k, def string) string { // the `||` sites: empty counts as unset
		if v, ok := env(k); ok && v != "" {
			return v
		}
		return def
	}
	p := &Parsed{
		File:        "preview.yml",
		Level:       exec.Normal,
		Overrides:   map[string]string{},
		Typed:       map[string]bool{},
		Domain:      get("PSTACK_DOMAIN", ""),
		AcmeEmail:   get("PSTACK_ACME_EMAIL", ""),
		DNSProvider: get("PSTACK_DNS_PROVIDER", ""),
		// HTTP-01 by default: it needs no DNS credential, so `init` works with nothing but a domain
		// pointed at the box.
		Challenge: or("PSTACK_CHALLENGE", "http01"),
		// Swarm by default for a NEW host. `upgrade` reads back what the host runs and ignores this.
		Orchestrator: or("PSTACK_ORCHESTRATOR", "swarm"),
		Format:       "command",
		Tag:          get("PSTACK_IMAGE", "pstack:local"),
		UI:           or("PSTACK_UI", "basic"),
		Logging:      or("PSTACK_LOGGING", "none"),
		Scaler:       or("PSTACK_SCALER", "off"),
		// Empty counts as unset: an exported-but-empty variable is not a request to recreate a network.
		IngressSubnet: or("PSTACK_INGRESS_SUBNET", ""),
		SharedSubnet:  or("PSTACK_SHARED_SUBNET", ""),
		PreviewsOn:    or("PSTACK_PREVIEWS_ON", ""),
		SSHKey:        get("PSTACK_SSH_KEY", ""),
		Password:      get("PSTACK_DASHBOARD_PASSWORD", ""),
		Distro:        get("PSTACK_DISTRO", "ubuntu"),
		To:            "latest",
	}
	var rest []string
	next := func(i *int, cur string) string {
		if *i+1 < len(argv) {
			*i++
			return argv[*i]
		}
		return cur
	}
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		switch a {
		case "-f", "--file":
			p.File = next(&i, p.File)
		case "--dry-run", "-n":
			p.DryRun = true
		case "-v", "--verbose":
			p.Level = exec.Verbose
		case "-q", "--quiet":
			p.Level = exec.Quiet
		case "--no-verify":
			p.NoVerify = true
		case "--force":
			p.Force = true
		case "--domain":
			p.Domain = next(&i, p.Domain)
		case "--acme-email":
			p.AcmeEmail = next(&i, p.AcmeEmail)
		case "--dns-provider":
			p.Typed["--dns-provider"] = true
			p.DNSProvider = next(&i, p.DNSProvider)
		case "--dns-token-file":
			p.DNSTokenFile = next(&i, p.DNSTokenFile)
		case "--extra-domain":
			if d := next(&i, ""); d != "" {
				p.ExtraDomains = append(p.ExtraDomains, d)
			}
		case "--tag":
			// Typed only with a value: a trailing bare --tag leaves the default in charge.
			p.Typed["--tag"] = i+1 < len(argv)
			p.Tag = next(&i, p.Tag)
		case "--ui-dist":
			p.UIDist = next(&i, p.UIDist)
		case "--ssh-key":
			p.SSHKey = next(&i, p.SSHKey)
		case "--password":
			p.Password = next(&i, p.Password)
		case "--admin-user":
			p.AdminUser = next(&i, p.AdminUser)
		case "--admin-password":
			p.AdminPassword = next(&i, p.AdminPassword)
		case "--api-token":
			p.APIToken = next(&i, p.APIToken)
		case "--config-repo":
			p.ConfigRepo = next(&i, p.ConfigRepo)
		case "--config":
			p.Config = next(&i, p.Config)
		case "--config-url":
			p.ConfigURL = next(&i, p.ConfigURL)
		case "-o", "--out":
			p.Out = next(&i, p.Out)
		case "-i", "--in":
			p.In = next(&i, p.In)
		case "-y", "--yes":
			p.Yes = true
		case "--to":
			p.Typed["--to"] = true
			p.To = next(&i, p.To)
		case "--from":
			p.From = next(&i, p.From)
		case "--via":
			p.Via = next(&i, p.Via)
		case "--stack":
			p.Stack = next(&i, p.Stack)
		case "--app":
			p.App = next(&i, p.App)
		case "--container":
			p.Container = next(&i, p.Container)
		case "--shell":
			p.Shell = next(&i, p.Shell)
		case "--sleep-source":
			p.SleepSource = true
		case "--resume":
			p.Resume = true
		case "--json":
			p.JSON = true
		case "--ui":
			// `build-image --ui` is a switch (build the SPA image); `init --ui <mode>` takes a value.
			// Peek rather than always consuming, so neither form has to be spelled differently.
			p.Typed["--ui"] = true
			if i+1 < len(argv) {
				n := argv[i+1]
				if n == "basic" || n == "advanced" || n == "hearth" {
					p.UI = n
					i++
					continue
				}
				if !strings.HasPrefix(n, "-") {
					return nil, fail(fmt.Sprintf(`--ui must be basic, advanced or hearth, got "%s"`, n))
				}
			}
			p.UIImage = true
		case "--challenge":
			p.Typed["--challenge"] = true
			c := next(&i, "")
			if c != "http01" && c != "dns01" {
				return nil, fail(fmt.Sprintf(`--challenge must be http01 or dns01, got "%s"`, c))
			}
			p.Challenge = c
		case "--distro":
			p.Distro = next(&i, "")
		case "--format":
			// Validated by JoinMaterial against its own list, so the CLI and the API cannot disagree.
			p.Format = next(&i, p.Format)
		case "--orchestrator":
			p.Typed["--orchestrator"] = true
			o := next(&i, "")
			if o != "swarm" && o != "compose" {
				return nil, fail(fmt.Sprintf(`--orchestrator must be swarm or compose, got "%s"`, o))
			}
			p.Orchestrator = o
		case "--ingress-subnet":
			p.IngressSubnet = next(&i, "")
		case "--shared-subnet":
			p.SharedSubnet = next(&i, "")
		case "--previews-on":
			p.PreviewsOn = next(&i, "")
		case "--logging":
			p.Typed["--logging"] = true
			l := next(&i, "")
			if l != "none" && l != "loki" {
				return nil, fail(fmt.Sprintf(`--logging must be none or loki, got "%s"`, l))
			}
			p.Logging = l
		case "--scaler":
			p.Typed["--scaler"] = true
			p.Scaler = next(&i, "")
		case "--set":
			kv := next(&i, "")
			eq := strings.IndexByte(kv, '=')
			if eq < 1 {
				return nil, fail(fmt.Sprintf(`--set expects KEY=VALUE, got "%s"`, kv))
			}
			k := kv[:eq]
			if _, seen := p.Overrides[k]; !seen {
				p.OverrideKeys = append(p.OverrideKeys, k)
			}
			p.Overrides[k] = kv[eq+1:]
		case "-h", "--help":
			p.Help = true
			// Keep whatever command was already named: `pstack init --help` is a request for
			// init's page, and returning here without this made every one of them the full manual.
			if len(rest) > 0 {
				p.Cmd = rest[0]
			}
			return p, nil
		case "-V", "--version":
			p.Version = true
			return p, nil
		default:
			if strings.HasPrefix(a, "-") {
				return nil, fail("unknown flag " + a)
			}
			rest = append(rest, a)
		}
	}
	if len(rest) > 0 {
		p.Cmd = rest[0]
	}
	if len(rest) > 1 {
		p.Sub = rest[1]
	}
	if len(rest) > 2 {
		p.Arg = rest[2]
	}
	if len(rest) > 3 {
		p.Extra = rest[3:]
	}
	if p.PreviewsOn != "" && p.PreviewsOn != "workers" && p.PreviewsOn != "any" {
		return nil, fail(fmt.Sprintf(`--previews-on must be workers or any, got "%s"`, p.PreviewsOn))
	}
	if p.PreviewsOn != "" && (p.Cmd == "init" || p.Cmd == "cloud-init") && p.Orchestrator == "compose" {
		return nil, fail("--previews-on needs swarm: under compose there is one node and no workers")
	}
	if p.Scaler != "on" && p.Scaler != "off" {
		return nil, fail(fmt.Sprintf(`--scaler must be on or off, got "%s"`, p.Scaler))
	}
	if p.Scaler == "on" && (p.Cmd == "init" || p.Cmd == "cloud-init") && p.Orchestrator == "compose" {
		return nil, fail("--scaler needs swarm: under compose there is one node and no workers")
	}
	// Checked after the walk so the environment's values get the same check as the flags'. Docker
	// would refuse a bad range too — but only after init had already taken the control stack down.
	for _, s := range []struct {
		flag string
		v    *string
	}{{"--ingress-subnet", &p.IngressSubnet}, {"--shared-subnet", &p.SharedSubnet}} {
		if *s.v == "" {
			continue
		}
		_, n, err := net.ParseCIDR(*s.v)
		if err != nil || n.IP.To4() == nil {
			return nil, fail(fmt.Sprintf(`%s must be an IPv4 range like 10.250.0.0/16, got "%s"`, s.flag, *s.v))
		}
		*s.v = n.String()
	}
	return p, nil
}

// SpecCommands read a spec; Commands is every command that exists. An unknown command must fail as
// unknown, never by hunting for a spec file — that bug shipped once.
var SpecCommands = []string{"up", "down", "verify", "status", "validate"}

// Commands in usage order.
var Commands = append(append([]string{}, SpecCommands...), "init", "serve", "build-image", "cloud-init", "dockerfile", "upgrade", "ui", "logging", "swarm", "pull", "push", "route", "forward", "migrate", "ssh", "scaler", "healthcheck", "api", "completion")

// IsCommand reports whether name is a known command.
func IsCommand(name string) bool {
	for _, c := range Commands {
		if c == name {
			return true
		}
	}
	return false
}

// IsSpecCommand reports whether name reads a spec.
func IsSpecCommand(name string) bool {
	for _, c := range SpecCommands {
		if c == name {
			return true
		}
	}
	return false
}

// Usage is the --help text, byte for byte.
func Usage(version string) string {
	return strings.Join([]string{
		"pstack " + version + " — declarative lifecycle for ephemeral preview stacks",
		"",
		"Usage: pstack <up|down|verify|status|validate|cloud-init|dockerfile|build-image|init|upgrade|ui|logging|swarm|pull|push|route|forward|migrate|ssh|scaler|serve|api|completion> [flags]",
		"",
		"Any command's own flags: pstack <command> --help",
		"",
		"Flags:",
		"  -f, --file <path>   spec file (default: preview.yml)",
		"  -n, --dry-run       print what would run, change nothing",
		"  -v, --verbose       echo commands and their output",
		"  -q, --quiet         suppress per-step chatter",
		"  -V, --version       print the version and exit",
		"      --set K=V       override/define a variable (repeatable)",
		"      --no-verify     down: skip the post-teardown leak check",
		"      --force         down: allow tearing down a `kind: shared` deployment",
		"",
		"",
		"dockerfile:  --ui [hearth]                  print the advanced (or hearth) UI Dockerfile instead",
		"",
		"build-image: --tag <name:tag>               (default pstack:local, = PSTACK_IMAGE)",
		"             --ui [hearth]                  build the advanced (or hearth) UI image instead",
		"             --ui-dist <path>               use a built UI dist from a specific path",
		"",
		"init flags: --domain <preview.example.com>  --acme-email <you@example.com>",
		"            --challenge http01|dns01        (default http01 — no DNS credential needed)",
		"            --ui basic|advanced|hearth      (default basic — embedded, no extra container)",
		"            --dns-provider <lego-code>      (dns01 only)",
		"            --extra-domain <host>           also answer on this domain (repeatable). For a primary",
		"                                            whose DNS still points elsewhere: its routers wait, this",
		"                                            one works now, and /api/domains drops it later.",
		"            --dns-token-file <path>         the DNS-01 credential, or PSTACK_DNS_TOKEN.",
		"                                            A path, never the token: argv is world-readable.",
		"            --orchestrator swarm|compose    (default swarm — one manager; workers join from the Swarm page)",
		"            --logging none|loki             (default none — Loki log shipping)",
		"            --scaler on|off                 (default off — swarm: add and remove workers)",
		"            --ingress-subnet <cidr>         swarm: preview-ingress's range (default 10.250.0.0/16)",
		"            --shared-subnet <cidr>          swarm: preview-shared's range (default 10.251.0.0/16). Given, a",
		"                                            network with another range is re-created — previews must be off it.",
		"            --previews-on workers|any       swarm: workers keeps previews off this manager (node label",
		"                                            pstack.previews=off); it runs only the control stack. Unset keeps it as is.",
		"",
		"cloud-init: --domain --acme-email [--distro ubuntu|debian|fedora|suse|arch|alpine] [--ssh-key] [--password] [--challenge] [--ui] [--orchestrator] [--logging] [--previews-on] [--scaler]",
		"            [--config-repo <git-url>]  [-o file]  [-y]   (-y = never prompt)",
		"            --admin-user <name> [--admin-password <pw>]  the first UI account, created on first boot",
		"            --api-token <PSTACK_TOKEN>   default: `init` generates one on the host and prints it once",
		"            Both land in the rendered file, which the provider stores as instance metadata.",
		"            --config <sealed-file>       apply a `pull config` export on first boot. The file",
		"                                         AND its passphrase both land in instance metadata.",
		"            --config-url <https://…>     fetch it at boot instead — only the passphrase is",
		"                                         embedded, so the payload stays off metadata.",
		"            Either way the passphrase comes from PSTACK_CONFIG_KEY, or a no-echo prompt when",
		"            it is unset and you are on a tty. There is no flag for it (see pull/push below).",
		"",
		"upgrade:    --to <version|latest>  (default latest)   [-n to print the plan and change nothing]",
		"            [--ui basic|advanced|hearth to override what it detects]  [--orchestrator swarm|compose to switch — previews must be down]",
		"            Reads control/.env for the token, domain and email so NOTHING rotates, rebuilds",
		"            the image and re-runs init. Over SSH — never from inside the control stack.",
		"",
		"ui:         pstack ui <basic|advanced|hearth>   switch which UI control.<domain> serves.",
		"            Reuses the stored token and domain; builds the SPA image when switching to",
		"            advanced. No version change — that is `upgrade`.",
		"",
		"logging:    pstack logging <loki|off>    Loki on this host, or off.",
		"            Reuses the stored token and domain.",
		"",
		"swarm:      pstack swarm [status]            the nodes previews run on (exit 1 if this is not a manager)",
		"            pstack swarm join                what a new worker runs — a SECRET",
		"              --format command|script|cloud-config|token   (default command)",
		"              --distro ubuntu|debian|fedora|suse|arch|alpine   (cloud-config only)",
		"              -o <file>                  write it to a file instead of stdout",
		"            pstack swarm previews workers|any",
		"                                             workers keeps previews off this manager; any undoes it",
		"",
		"pull/push:  pstack pull config -o <file>   seal EVERY credential on a host into one file",
		"            pstack push config -i <file>   apply one onto this host — creates, never overwrites",
		"            env: PSTACK_API_URL (e.g. https://api.<domain>) · PSTACK_TOKEN (root token only)",
		"                 PSTACK_CONFIG_KEY — the passphrase; prompted (no echo) when unset and on a tty.",
		"            There is no passphrase FLAG on purpose: argv is world-readable through `ps`.",
		"            `push` names every registry and notifier URL it is about to trust and asks first;",
		"            -y applies without asking and prints counts instead (a log is not a terminal).",
		"",
		"route:      pstack route ls                                  every route: name, stack, hosts",
		"            pstack route create <name> [<deployment>] [--force]",
		"            pstack route assign <name> <deployment> [--force]  --force moves a held route",
		"            pstack route unassign <name>",
		"            pstack route rm <name>",
		"            --json prints the API's body. env: PSTACK_API_URL · PSTACK_TOKEN",
		"",
		"forward:    pstack forward                                where this host forwards, if anywhere",
		"            pstack forward set <url> [--via <ip[:port]>]  send deploys and unserved visitors there",
		"            pstack forward off",
		"            env: PSTACK_API_URL · PSTACK_TOKEN · PSTACK_FORWARD_TOKEN (a user token on <url>)",
		"",
		"migrate:    pstack migrate --from <API URL> --to <API URL> [<id>...] [--sleep-source]",
		"            copy deployments and their state; newest wins, so a re-run catches up",
		"            --sleep-source   sleep pass: no copy; sleep each source copy the target holds",
		"            env: PSTACK_FROM_TOKEN · PSTACK_TO_TOKEN",
		"",
		"ssh:        pstack ssh <hostname> | --stack <deployment> --app <service>   a shell in that container",
		"            [--container <name>] [--shell sh|bash|ash|zsh|fish]",
		"            a terminal gets a pty; piped input is line mode. Exit: the shell's status.",
		"            env: PSTACK_API_URL · PSTACK_TOKEN",
		"",
		"api:        pstack api <group> <command>     every HTTP route as a command, generated from",
		"            packages/pstack/api/openapi.yaml. `pstack api --help` lists the groups.",
		"            env: PSTACK_API_URL · PSTACK_TOKEN (the host's, or a personal one)",
		"",
		"serve env:  PSTACK_TOKEN (required to bind off-loopback) · PSTACK_PORT (7878)",
		"            PSTACK_HOST (127.0.0.1) · PSTACK_DATA (/var/lib/pstack)",
		"            PSTACK_ORCHESTRATOR (compose) · PSTACK_DOMAIN · PSTACK_TRAEFIK_METRICS (for sleep.idle)",
		"            PSTACK_READINESS_POLL_MS · PSTACK_READINESS_TIMEOUT_MS · PSTACK_READINESS_RESTART_LOOP",
		"            PSTACK_SSO_STATE_TTL_S · PSTACK_SSO_DISCOVERY_TTL_S",
		"            PSTACK_MAX_JOBS (4) — lifecycle jobs running at once, across every stack",
		"",
		"scaler env: PSTACK_TOKEN (required, root) · PSTACK_API_URL (http://pstack:7878) · PSTACK_SCALER_STATE (/state)",
		"            the worker scaler, in the control stack's scaler container (pstack init --scaler on)",
		"",
		"healthcheck: GET /api/health on PSTACK_PORT, exit 0 or 1 — the container HEALTHCHECK.",
		"",
		"completion: pstack completion bash|zsh|fish   a script for your shell; each prints where to put it.",
		"",
		"Exit: 0 ok · 1 failed · 2 leaked · 3 bad spec/usage",
	}, "\n") + "\n"
}

// UnknownCommand is the refusal for a command this build does not have.
func UnknownCommand(cmd, version string) *Exit {
	return fail(fmt.Sprintf("unknown command \"%s\". This build is pstack %s — if you expected a newer command, the host is on an older version than you think (`pstack --version`).\n\nCommands: %s", cmd, version, strings.Join(Commands, ", ")))
}
