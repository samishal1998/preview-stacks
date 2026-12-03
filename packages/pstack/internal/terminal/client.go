package terminal

// The client half of the terminal route: what `pstack ssh` runs. It speaks the protocol
// internal/api/ws.go serves and changes nothing on the server.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
)

// Getter is one authenticated GET decoded into out; a non-2xx is an error carrying the API's sentence.
type Getter func(path string, out any) error

// Target is what the operator typed: a hostname, or a deployment and a service.
type Target struct{ Host, Stack, App, Container string }

// runtime is GET /api/deployments/:id/runtime, the fields read here.
type runtime struct {
	Orchestrator *string  `json:"orchestrator"`
	Reachable    bool     `json:"reachable"`
	Services     []string `json:"services"`
	Containers   []struct {
		Name    string  `json:"name"`
		Service *string `json:"service"`
		State   string  `json:"state"`
		Remote  bool    `json:"remote"`
		Job     bool    `json:"job"`
	} `json:"containers"`
	Routes []route `json:"routes"`
}

// route is a router as /runtime and /api/routing/live both report it.
type route struct {
	Container string   `json:"container"`
	Hosts     []string `json:"hosts"`
	Project   *string  `json:"project"`
}

// serves reports whether the API lists host among hosts. A "(pattern) …" entry is a HostRegexp's
// text, not a hostname, and matches nothing.
func serves(hosts []string, host string) bool {
	for _, h := range hosts {
		if !strings.HasPrefix(h, "(pattern) ") && strings.EqualFold(h, host) {
			return true
		}
	}
	return false
}

var errDocker = errors.New("docker did not answer")

// Resolve turns a hostname or (stack, app) into the deployment id and the container to exec in.
// A hostname is matched against the hosts the API reports — it is never split on "-", because
// both halves of <app>-<stack> may hold one.
func Resolve(get Getter, t Target) (deployment, container string, err error) {
	dep, app, host := t.Stack, t.App, ""
	if t.Host != "" {
		host = strings.ToLower(t.Host)
		if u, perr := url.Parse(host); perr == nil && u.Host != "" {
			host = u.Hostname()
		}
		host = strings.TrimSuffix(host, ".")
		if dep, host, err = deploymentOf(get, host); err != nil {
			return "", "", err
		}
	}
	if t.Container != "" {
		// The server matches it against what the deployment owns, and its 404 lists them.
		return dep, t.Container, nil
	}
	var rt runtime
	if err := get("/api/deployments/"+url.PathEscape(dep)+"/runtime", &rt); err != nil {
		return "", "", err
	}
	if !rt.Reachable {
		return "", "", errDocker
	}
	if host != "" {
		switch apps := servicesOf(rt, host); len(apps) {
		case 0:
			return "", "", errors.New("no running deployment serves " + t.Host)
		case 1:
			app = apps[0]
		default: // path routing: the host alone does not say which
			return "", "", errors.New(host + " is served by services " + strings.Join(apps, ", ") + " — use --stack " + dep + " --app <service>")
		}
	}
	var all, live []string
	for _, c := range rt.Containers {
		// A job's row is synthesised: no container answers to its name.
		if c.Service == nil || *c.Service != app || c.Job {
			continue
		}
		all = append(all, c.Name)
		if strings.HasPrefix(c.State, "running") && !c.Remote {
			live = append(live, c.Name)
		}
	}
	switch {
	case len(all) == 0:
		return "", "", errors.New(`no container for service "` + app + `" in deployment ` + dep + " (services: " + strings.Join(rt.Services, ", ") + ")")
	case len(live) > 1:
		return "", "", errors.New(`service "` + app + `" has ` + strconv.Itoa(len(live)) + " containers: " + strings.Join(live, ", ") + " — pass --container")
	case len(live) == 1:
		return dep, live[0], nil
	}
	// None is live: dial anyway, so the refusal is the server's own sentence (exited, or another node).
	return dep, all[0], nil
}

// servicesOf is the compose services behind every router that serves host, each once, sorted.
// Under swarm a router's subject IS the service; under compose it is a container, whose service
// is looked up.
func servicesOf(rt runtime, host string) []string {
	var out []string
	for _, r := range rt.Routes {
		if !serves(r.Hosts, host) {
			continue
		}
		svc := ""
		if rt.Orchestrator != nil && *rt.Orchestrator == "swarm" {
			svc = r.Container
		} else {
			for _, c := range rt.Containers {
				if c.Name == r.Container && c.Service != nil {
					svc = *c.Service
				}
			}
		}
		if svc != "" && !slices.Contains(out, svc) {
			out = append(out, svc)
		}
	}
	slices.Sort(out)
	return out
}

// deploymentOf finds which deployment serves host, and the host its own router answers on: host
// itself for a live router, the stack's generated host when host is a custom route's alias.
func deploymentOf(get Getter, host string) (dep, routed string, err error) {
	none := errors.New("no running deployment serves " + host)
	var live struct {
		Reachable bool    `json:"reachable"`
		Routes    []route `json:"routes"`
	}
	if err := get("/api/routing/live", &live); err != nil {
		return "", "", err
	}
	if !live.Reachable {
		return "", "", errDocker
	}
	for _, r := range live.Routes {
		if r.Project == nil || !serves(r.Hosts, host) {
			continue
		}
		var list struct {
			Deployments []struct {
				ID    string  `json:"id"`
				Stack *string `json:"stack"`
			} `json:"deployments"`
		}
		if err := get("/api/deployments", &list); err != nil {
			return "", "", err
		}
		var ids []string
		for _, d := range list.Deployments {
			if d.Stack != nil && *d.Stack == *r.Project {
				ids = append(ids, d.ID)
			}
		}
		switch len(ids) {
		case 0:
			return "", "", none // the control stack, or a container pstack did not deploy
		case 1:
			return ids[0], host, nil
		}
		return "", "", errors.New(host + " is stack " + *r.Project + ", shared by deployments " + strings.Join(ids, ", ") + " — use --stack")
	}
	// A custom route's alias is rendered into Traefik's file provider, so no label carries it.
	var routes []struct {
		Name       string   `json:"name"`
		Deployment *string  `json:"deployment"`
		Stack      *string  `json:"stack"`
		Hosts      []string `json:"hosts"`
	}
	if err := get("/api/custom-routes", &routes); err != nil {
		return "", "", err
	}
	for _, r := range routes {
		if r.Deployment == nil || r.Stack == nil || !serves(r.Hosts, host) {
			continue
		}
		var subs []struct {
			Service string `json:"service"`
			Host    string `json:"host"`
		}
		if err := get("/api/deployments/"+url.PathEscape(*r.Deployment)+"/subdomains", &subs); err != nil {
			return "", "", err
		}
		for _, s := range subs {
			// The alias is the generated host with the stack swapped for the route's name
			// (routing.AliasTarget.Host): rebuild it and compare whole, never parse it.
			own := s.Service + "-" + *r.Stack
			if strings.HasPrefix(s.Host, own) && strings.EqualFold(s.Service+"-"+r.Name+strings.TrimPrefix(s.Host, own), host) {
				return *r.Deployment, strings.ToLower(s.Host), nil
			}
		}
		return "", "", errors.New(host + " is route " + r.Name + " on " + *r.Deployment + " — use --stack " + *r.Deployment + " --app <service>")
	}
	return "", "", none
}

// exitNotice is the TEXT frame runTerminal ends a session with (internal/api/ws.go). The status
// travels nowhere else — the close frame carries none.
var exitNotice = regexp.MustCompile(`\[pstack\] shell exited \((-?\d+)\)\.`)

// eofInput is what local end-of-input becomes against a server that answers no subprotocol.
// ponytail: such a server (older than the empty-frame EOF) has no half-close, and closing the socket
// kills the shell and loses its output and status — so EOF is spelled as the shell's own `exit`.
// Ceiling: a program that is reading stdin (cat > file, psql) receives this text instead of an EOF.
// Upgrade path: upgrade the server; one that answers a subprotocol gets an empty BINARY frame.
var eofInput = []byte("\nexit\n")

// maxPending is how much output Attach holds for a stdout that is not being read.
// ponytail: past it the socket stops being read, and ten seconds later the server's write deadline
// (internal/api/ws.go) ends the session: "connection lost", exit 1. Upgrade path: the server waits.
const maxPending = 256 << 20

// Attach dials the terminal route and pumps: in → socket, BINARY frames → out, TEXT frames → errOut.
// It returns the remote shell's exit status, or 1 and why the session failed.
//
// When in is a terminal it asks for a pty, and only when the server's answer says it has one does
// the local terminal go raw (an older server ignores the offer and says so by answering nothing).
// Raw mode is undone on every way out: return, SIGINT/SIGTERM/SIGHUP, a stdout that was closed
// (SIGPIPE), a panic in any goroutine here.
// ponytail: no local escape sequence in raw mode, so a server that stops answering needs a `kill`
// from another terminal (SIGTERM restores). Upgrade path: ssh's `~.`.
func Attach(ctx context.Context, base, token, userAgent, deployment, container, shell string, in io.Reader, out, errOut io.Writer) (int, error) {
	u := base + "/api/deployments/" + url.PathEscape(deployment) + "/terminal?container=" + url.QueryEscape(container)
	if shell != "" {
		u += "&shell=" + url.QueryEscape(shell)
	}
	offer := []string{ProtoLine}
	f, _ := in.(*os.File)
	saved, onTTY := ttyState(f)
	if onTTY {
		offer = []string{ProtoTTY, ProtoLine}
		if cols, rows, ok := sizeOf(f); ok {
			u += "&cols=" + strconv.Itoa(int(cols)) + "&rows=" + strconv.Itoa(int(rows))
		}
	}
	// No Origin header: a bearer upgrade passes the cross-origin rule without one (api/crosssite.go).
	// A redirect is a failure, never a hop — following one would resend the token.
	conn, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{
		HTTPClient: &http.Client{
			Timeout:       30 * time.Second, // the handshake only
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		HTTPHeader:   http.Header{"Authorization": {"Bearer " + token}, "User-Agent": {userAgent}},
		Subprotocols: offer,
	})
	if err != nil {
		if resp == nil {
			return 1, err
		}
		var e struct {
			Error      string   `json:"error"`
			Containers []string `json:"containers"`
		}
		// The library keeps the first 1024 bytes of a refusal's body.
		if b, _ := io.ReadAll(resp.Body); json.Unmarshal(b, &e) != nil || e.Error == "" {
			return 1, errors.New("the API answered " + strconv.Itoa(resp.StatusCode))
		}
		if len(e.Containers) > 0 {
			e.Error += "\ncontainers: " + strings.Join(e.Containers, ", ")
		}
		return 1, errors.New(e.Error)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(16 << 20) // the server's own limit; the library's default is one pump buffer
	// The answer is the mode (terminal.go): "" is a server older than the subprotocols.
	proto := conn.Subprotocol()
	// A panic in a goroutine below ends the session instead of the process, so the defers run.
	guard := func() {
		if recover() != nil {
			_ = conn.CloseNow()
		}
	}
	interrupted, restore := func() bool { return false }, func() {}
	if proto == ProtoTTY {
		// The handlers first: once the terminal is raw, no signal may find the default action.
		parent := ctx
		var stop context.CancelFunc
		// SIGPIPE too: `pstack ssh host | head` writes to a stdout nobody reads, and unhandled that
		// write kills the process with the terminal still raw.
		ctx, stop = signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGPIPE)
		defer stop()
		interrupted = func() bool { return ctx.Err() != nil && parent.Err() == nil }
		restore = rawMode(f, saved)
		defer restore()
		winch := make(chan os.Signal, 1)
		signal.Notify(winch, syscall.SIGWINCH)
		defer signal.Stop(winch)
		go func() {
			defer guard()
			for {
				select {
				case <-ctx.Done():
					return
				case <-winch:
					if cols, rows, ok := sizeOf(f); ok {
						_ = conn.Write(ctx, websocket.MessageText, ResizeFrame(cols, rows))
					}
				}
			}
		}()
	}

	// The stdin pump, owned by this call: it ends on local EOF or when the socket does. Nothing
	// waits for it — a read from a terminal cannot be interrupted, and the process is about to exit.
	go func() {
		defer guard()
		buf := make([]byte, 32<<10)
		for {
			n, rerr := in.Read(buf)
			if n > 0 && conn.Write(ctx, websocket.MessageBinary, buf[:n]) != nil {
				return
			}
			if rerr != nil {
				eof := eofInput
				if proto != "" {
					eof = nil // an empty BINARY frame: the server closes the shell's stdin
				}
				_ = conn.Write(ctx, websocket.MessageBinary, eof)
				return
			}
		}
	}()

	// Frames are written by their own goroutine, in order, so the socket is read while stdout is
	// stalled (a pager, a slow pipe). Every return below waits for it to write what was received.
	type frame struct {
		w io.Writer
		b []byte
	}
	var (
		mu      sync.Mutex
		wake    = sync.NewCond(&mu)
		queue   []frame
		pending int
		ended   bool
		drained = make(chan struct{})
	)
	go func() {
		defer close(drained)
		mu.Lock()
		defer mu.Unlock()
		for {
			for len(queue) == 0 {
				if ended {
					return
				}
				wake.Wait()
			}
			f := queue[0]
			queue = queue[1:]
			mu.Unlock()
			func() {
				defer guard()
				_, _ = f.w.Write(f.b)
			}()
			mu.Lock()
			pending -= len(f.b)
			wake.Broadcast()
		}
	}()
	defer func() {
		mu.Lock()
		ended = true
		wake.Broadcast()
		mu.Unlock()
		<-drained
	}()
	defer restore() // again, so it runs before the drain: a stalled stdout must not keep the terminal raw
	emit := func(w io.Writer, b []byte) {
		mu.Lock()
		for pending > maxPending {
			wake.Wait()
		}
		queue = append(queue, frame{w, b})
		pending += len(b)
		wake.Broadcast()
		mu.Unlock()
	}

	status := -1
	for {
		kind, data, err := conn.Read(ctx)
		if err != nil {
			switch {
			case status >= 0 && status <= 255:
				return status, nil
			case status != -1:
				return 1, nil // a signal, or a status no process can have
			case websocket.CloseStatus(err) == websocket.StatusInternalError:
				return 1, errors.New("the shell did not start")
			case websocket.CloseStatus(err) == websocket.StatusGoingAway:
				return 1, errors.New("server stopping")
			case interrupted():
				return 1, errors.New("interrupted")
			}
			return 1, errors.New("connection lost: " + err.Error())
		}
		if kind == websocket.MessageBinary {
			// The shell's bytes, as they came: a character may be split across two frames.
			emit(out, data)
			continue
		}
		emit(errOut, data)
		// Only a TEXT frame is the server speaking; BINARY is the container and could say anything.
		if m := exitNotice.FindSubmatch(data); m != nil {
			if status, err = strconv.Atoi(string(m[1])); err != nil || status == -1 {
				status = -2
			}
		}
	}
}
