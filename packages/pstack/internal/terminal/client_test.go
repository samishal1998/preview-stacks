package terminal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// The shapes below are the API's own: runtimeSwarm is golden/host/expected/runtime-pr-1.json cut to
// the fields read; the compose one is inspect.ContainerInfo / RouteInfo by their json tags, and
// packages/conformance/test/cli-ssh.test.ts proves that shape against the real server.
const (
	runtimeSwarm = `{"id":"pr-1","orchestrator":"swarm","stack":"pr-1","reachable":true,"services":["app"],
		"containers":[{"id":"aaa111aaa111","name":"pr-1_app.1.taskaaa1","service":"app","state":"running","node":"fixture-mgr","remote":false,"job":false}],
		"routes":[{"router":"app-pr-1","container":"app","hosts":["app-pr-1.preview.example.com"]}]}`
	runtimeCompose = `{"id":"d","orchestrator":"compose","stack":"probe","reachable":true,"services":["app","db"],
		"containers":[{"id":"c0ffee123456","name":"probe-app-1","service":"app","state":"running","node":null,"remote":false,"job":false},
		              {"id":"dbdbdbdbdbdb","name":"probe-db-1","service":"db","state":"running","node":null,"remote":false,"job":false}],
		"routes":[{"router":"probe-app","container":"probe-app-1","hosts":["app-probe.preview.test","(pattern) ^.+\\.app-probe\\.preview\\.test$"]}]}`
	liveCompose = `{"reachable":true,"routes":[
		{"router":"pstack-ui","container":"pstack-control-pstack-1","hosts":["control.preview.test"],"project":"pstack-control"},
		{"router":"probe-app","container":"probe-app-1","hosts":["app-probe.preview.test","(pattern) ^.+\\.app-probe\\.preview\\.test$"],"project":"probe"}]}`
	liveSwarm   = `{"reachable":true,"routes":[{"router":"app-pr-1","container":"pr-1_app","hosts":["app-pr-1.preview.example.com"],"project":"pr-1"}]}`
	liveNone    = `{"reachable":true,"routes":[]}`
	deployments = `{"deployments":[{"id":"broken","stack":null},{"id":"d","stack":"probe"},{"id":"pr-1","stack":"pr-1"}]}`
)

// fakeAPI answers each path with its JSON and records what was asked. An unknown path is an error,
// so a wrong path fails the test rather than passing on a default.
func fakeAPI(answers map[string]string) (Getter, *[]string) {
	var asked []string
	return func(path string, out any) error {
		asked = append(asked, path)
		body, ok := answers[path]
		if !ok {
			return errors.New("no fake for " + path)
		}
		return json.Unmarshal([]byte(body), out)
	}, &asked
}

func TestResolve(t *testing.T) {
	many := `{"id":"d","orchestrator":"compose","stack":"probe","reachable":true,"services":["app"],"routes":[],"containers":[
		{"name":"probe-app-1","service":"app","state":"running","remote":false,"job":false},
		{"name":"probe-app-2","service":"app","state":"running","remote":false,"job":false}]}`
	withJob := `{"id":"d","orchestrator":"swarm","stack":"probe","reachable":true,"services":["app"],"routes":[],"containers":[
		{"name":"probe_app","service":"app","state":"complete","remote":false,"job":true},
		{"name":"probe_app.1.t1","service":"app","state":"exited","remote":false,"job":false}]}`
	noneLive := `{"id":"d","orchestrator":"swarm","stack":"probe","reachable":true,"services":["app"],"routes":[],"containers":[
		{"name":"probe_app.1.t1","service":"app","state":"exited","remote":false,"job":false},
		{"name":"probe_app.2.t2","service":"app","state":"running","remote":true,"job":false}]}`
	routes := `[{"name":"spare","deployment":null,"stack":null,"hosts":[]},
		{"name":"checkout","deployment":"d","stack":"probe","hosts":["app-checkout.preview.test","*.app-checkout.preview.test"]}]`
	subdomains := `[{"service":"db","host":"db-probe.preview.test","subdomains":null,"from":null},{"service":"app","host":"app-probe.preview.test","subdomains":null,"from":null}]`
	// One host on two routers: path routing across two services, and one service's two entrypoints.
	shared := func(first, second string) string {
		return `{"id":"d","orchestrator":"compose","stack":"probe","reachable":true,"services":["api","web"],"containers":[
			{"name":"probe-web-1","service":"web","state":"running","remote":false,"job":false},
			{"name":"probe-api-1","service":"api","state":"running","remote":false,"job":false}],
			"routes":[{"router":"a","container":"` + first + `","hosts":["probe.preview.test"]},{"router":"b","container":"` + second + `","hosts":["probe.preview.test"]}]}`
	}
	liveShared := `{"reachable":true,"routes":[{"router":"a","container":"probe-web-1","hosts":["probe.preview.test"],"project":"probe"}]}`

	for _, tc := range []struct {
		name    string
		target  Target
		answers map[string]string
		dep, c  string
		err     string // a substring; "" means no error
		asked   int    // -1: not checked
	}{
		// negative control: take routes[].container as the service on compose too → no container
		// has service "probe-app-1" and this fails.
		{"compose host is the container its router names", Target{Host: "app-probe.preview.test"},
			map[string]string{"/api/routing/live": liveCompose, "/api/deployments": deployments, "/api/deployments/d/runtime": runtimeCompose},
			"d", "probe-app-1", "", 3},
		// negative control: drop the lowercase / URL / trailing-dot normalisation → no route matches.
		{"a URL, capitals and a trailing dot are the same host", Target{Host: "https://App-Probe.preview.test./x"},
			map[string]string{"/api/routing/live": liveCompose, "/api/deployments": deployments, "/api/deployments/d/runtime": runtimeCompose},
			"d", "probe-app-1", "", 3},
		// negative control: drop the swarm branch (look the router's subject up as a container
		// name) → "app" is no container and this fails.
		{"swarm host is the task of the service its router names", Target{Host: "app-pr-1.preview.example.com"},
			map[string]string{"/api/routing/live": liveSwarm, "/api/deployments": deployments, "/api/deployments/pr-1/runtime": runtimeSwarm},
			"pr-1", "pr-1_app.1.taskaaa1", "", 3},
		// negative control: split the name on "-" into app + stack → deployment pr-1 and service
		// app both exist, so a split resolves it; the API reports no such host, so it must not.
		{"a host the API does not report is never dash-split onto a stack", Target{Host: "app-pr-1.preview.example.com"},
			map[string]string{"/api/routing/live": liveNone, "/api/deployments": deployments, "/api/deployments/pr-1/runtime": runtimeSwarm, "/api/custom-routes": `[]`},
			"", "", "no running deployment serves app-pr-1.preview.example.com", 2},
		// negative control: stop skipping "(pattern) " entries → the pattern text matches itself.
		{"a HostRegexp entry never matches", Target{Host: `(pattern) ^.+\.app-probe\.preview\.test$`},
			map[string]string{"/api/routing/live": liveCompose, "/api/deployments": deployments, "/api/custom-routes": `[]`},
			"", "", "no running deployment serves", 2},
		// negative control: accept a route whose project is no deployment's stack → the control
		// stack's own host resolves to a deployment and this fails.
		{"a host the control stack serves is no deployment's", Target{Host: "control.preview.test"},
			map[string]string{"/api/routing/live": liveCompose, "/api/deployments": deployments, "/api/custom-routes": `[]`},
			"", "", "no running deployment serves control.preview.test", -1},
		// negative control: compare the alias against row.host unchanged → app-checkout never
		// equals app-probe and this falls to the hint.
		{"a custom route's alias is the service it stands for", Target{Host: "app-checkout.preview.test"},
			map[string]string{"/api/routing/live": liveNone, "/api/custom-routes": routes, "/api/deployments/d/subdomains": subdomains, "/api/deployments/d/runtime": runtimeCompose},
			"d", "probe-app-1", "", 4},
		// negative control: return the first subdomain row when none matches → db is picked.
		{"a custom route host no service generates names the route", Target{Host: "app-checkout.preview.test"},
			map[string]string{"/api/routing/live": liveNone, "/api/custom-routes": routes, "/api/deployments/d/subdomains": `[{"service":"db","host":"db-probe.preview.test"}]`},
			"", "", "app-checkout.preview.test is route checkout on d — use --stack d --app <service>", -1},
		// negative control: let --container lose to the router's container → probe-app-1 is returned.
		{"--container wins over the host's own container", Target{Host: "app-probe.preview.test", Container: "probe-db-1"},
			map[string]string{"/api/routing/live": liveCompose, "/api/deployments": deployments, "/api/deployments/d/runtime": runtimeCompose},
			"d", "probe-db-1", "", -1},
		// negative control: return the first deployment when two share the stack → "a" is shelled.
		{"a stack two deployments share is refused by name", Target{Host: "app-probe.preview.test"},
			map[string]string{"/api/routing/live": liveCompose, "/api/deployments": `{"deployments":[{"id":"a","stack":"probe"},{"id":"b","stack":"probe"}]}`},
			"", "", "deployments a, b", -1},
		// negative control: return the first router's service → probe-web-1 or probe-api-1, by
		// docker's listing order, and no error.
		{"a host two services share is refused by name", Target{Host: "probe.preview.test"},
			map[string]string{"/api/routing/live": liveShared, "/api/deployments": deployments, "/api/deployments/d/runtime": shared("probe-web-1", "probe-api-1")},
			"", "", "probe.preview.test is served by services api, web — use --stack d --app <service>", 3},
		// negative control: count routers instead of services → one service's two routers are refused.
		{"two routers of one service on a host are that service", Target{Host: "probe.preview.test"},
			map[string]string{"/api/routing/live": liveShared, "/api/deployments": deployments, "/api/deployments/d/runtime": shared("probe-web-1", "probe-web-1")},
			"d", "probe-web-1", "", 3},

		// negative control: match on name instead of service → "app" is no container name.
		{"--stack --app is the service's one container", Target{Stack: "d", App: "app"},
			map[string]string{"/api/deployments/d/runtime": runtimeCompose}, "d", "probe-app-1", "", 1},
		// negative control: return the first of several → no error, probe-app-1.
		{"several containers need --container", Target{Stack: "d", App: "app"},
			map[string]string{"/api/deployments/d/runtime": many}, "", "", `service "app" has 2 containers: probe-app-1, probe-app-2 — pass --container`, 1},
		// negative control: stop excluding job rows → the synthesised row, which no container
		// answers to, is the first candidate and is what gets dialled.
		{"a job's synthesised row is never the container", Target{Stack: "d", App: "app"},
			map[string]string{"/api/deployments/d/runtime": withJob}, "d", "probe_app.1.t1", "", 1},
		// negative control: fail locally when none is live → the server's 409 sentence is never seen.
		{"none live still names one, so the server refuses in its own words", Target{Stack: "d", App: "app"},
			map[string]string{"/api/deployments/d/runtime": noneLive}, "d", "probe_app.1.t1", "", 1},
		// negative control: return "" for an unknown service → the dial asks for container "".
		{"no container for the service lists the services", Target{Stack: "d", App: "web"},
			map[string]string{"/api/deployments/d/runtime": runtimeCompose}, "", "", `no container for service "web" in deployment d (services: app, db)`, 1},
		// negative control: fetch the runtime anyway → one GET, and a viewer-only failure before
		// the server could answer with its own container list.
		{"--stack --container asks nothing", Target{Stack: "d", Container: "probe-app-1"},
			map[string]string{}, "d", "probe-app-1", "", 0},
		// negative control: ignore reachable → "no container for service" blames the stack when docker is down.
		{"docker not answering is said", Target{Stack: "d", App: "app"},
			map[string]string{"/api/deployments/d/runtime": `{"id":"d","reachable":false,"containers":[],"routes":[],"services":[]}`},
			"", "", "docker did not answer", 1},
		// negative control: the same, on the hostname path → "no running deployment serves".
		{"docker not answering is said for a host too", Target{Host: "app-probe.preview.test"},
			map[string]string{"/api/routing/live": `{"reachable":false,"routes":[]}`}, "", "", "docker did not answer", 1},
		// negative control: build the path without url.PathEscape → the fake has no "/api/deployments/a/b/runtime".
		{"the deployment id is one path segment", Target{Stack: "a/b", App: "app"},
			map[string]string{"/api/deployments/a%2Fb/runtime": runtimeCompose}, "a/b", "probe-app-1", "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			get, asked := fakeAPI(tc.answers)
			dep, c, err := Resolve(get, tc.target)
			if tc.err == "" && err != nil {
				t.Fatalf("unexpected error: %v (asked %v)", err, *asked)
			}
			if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Fatalf("error = %v, want one containing %q (got %q, %q; asked %v)", err, tc.err, dep, c, *asked)
			}
			if tc.err == "" && (dep != tc.dep || c != tc.c) {
				t.Fatalf("got (%q, %q), want (%q, %q)", dep, c, tc.dep, tc.c)
			}
			if tc.asked >= 0 && len(*asked) != tc.asked {
				t.Fatalf("asked %d times, want %d: %v", len(*asked), tc.asked, *asked)
			}
		})
	}
}

// termServer is a fake terminal route: it accepts the upgrade and hands the socket to script.
// The request it saw and every client frame script read are returned for assertions.
type seen struct {
	mu     sync.Mutex
	req    *http.Request
	frames []string
	kinds  []websocket.MessageType // one per frame: an empty BINARY frame is invisible in input()
}

func (s *seen) got() ([]websocket.MessageType, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]websocket.MessageType(nil), s.kinds...), append([]string(nil), s.frames...)
}

func (s *seen) input() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.frames, "")
}

func termServer(t *testing.T, script func(ctx context.Context, c *websocket.Conn, read func() bool)) (string, *seen) {
	t.Helper()
	return termServerAs(t, nil, script)
}

// termServerAs answers the upgrade with the first of protos the client offered; nil is a server
// older than the subprotocols.
func termServerAs(t *testing.T, protos []string, script func(ctx context.Context, c *websocket.Conn, read func() bool)) (string, *seen) {
	t.Helper()
	s := &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.req = r.Clone(context.Background())
		s.mu.Unlock()
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, Subprotocols: protos})
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		script(ctx, c, func() bool {
			k, b, err := c.Read(ctx)
			if err != nil {
				return false
			}
			s.mu.Lock()
			s.frames = append(s.frames, string(b))
			s.kinds = append(s.kinds, k)
			s.mu.Unlock()
			return true
		})
	}))
	t.Cleanup(srv.Close)
	return srv.URL, s
}

func attach(t *testing.T, base, stdin string) (int, error, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	code, err := Attach(ctx, base, "tok", "pstack/test", "pr 1", "probe-app-1", "bash", strings.NewReader(stdin), &out, &errOut)
	return code, err, out.String(), errOut.String()
}

func exitFrame(n string) []byte { return []byte("\r\n[pstack] shell exited (" + n + ").\r\n") }

func TestAttachSpeaksTheRoute(t *testing.T) {
	// negative control: send an Origin header, drop the bearer, or decode BINARY frames to a string
	// per frame (the "é" below is split across two frames) — each fails its own assertion.
	var s *seen
	base, s := termServer(t, func(ctx context.Context, c *websocket.Conn, read func() bool) {
		_ = c.Write(ctx, websocket.MessageText, []byte("[pstack] bash in probe-app-1 — no TTY\r\n"))
		for !strings.Contains(s.input(), "exit") && read() {
		}
		_ = c.Write(ctx, websocket.MessageBinary, []byte("caf\xc3"))
		_ = c.Write(ctx, websocket.MessageBinary, []byte("\xa9\x00\xff\n"))
		_ = c.Write(ctx, websocket.MessageText, exitFrame("7"))
		_ = c.Close(websocket.StatusNormalClosure, "shell exited")
	})
	code, err, out, errOut := attach(t, base, "echo café\n")
	if err != nil || code != 7 {
		t.Fatalf("code %d, err %v", code, err)
	}
	if out != "caf\xc3\xa9\x00\xff\n" {
		t.Errorf("stdout %q is not the BINARY frames byte for byte", out)
	}
	if !strings.Contains(errOut, "no TTY") || !strings.Contains(errOut, "shell exited (7)") || strings.Contains(errOut, "caf") {
		t.Errorf("stderr %q: the TEXT frames and nothing else", errOut)
	}
	r := s.req
	if got := r.Header.Get("Authorization"); got != "Bearer tok" {
		t.Errorf("Authorization %q", got)
	}
	if _, has := r.Header["Origin"]; has {
		t.Errorf("an Origin header was sent: %q — a bearer upgrade sends none (crosssite.go)", r.Header.Get("Origin"))
	}
	if r.Header.Get("User-Agent") != "pstack/test" {
		t.Errorf("User-Agent %q", r.Header.Get("User-Agent"))
	}
	if r.URL.EscapedPath() != "/api/deployments/pr%201/terminal" || r.URL.Query().Get("container") != "probe-app-1" || r.URL.Query().Get("shell") != "bash" {
		t.Errorf("asked %s", r.URL.String())
	}
	// stdin is forwarded as typed; against a server that answers no subprotocol, as this one, local
	// EOF becomes the shell's own exit.
	if got := s.input(); got != "echo café\n\nexit\n" {
		t.Errorf("the shell was sent %q", got)
	}
}

// lastFrame is the newest client frame the fake server read.
func (s *seen) lastFrame() (websocket.MessageType, string) {
	k, f := s.got()
	if len(f) == 0 {
		return 0, ""
	}
	return k[len(k)-1], f[len(f)-1]
}

func TestAttachEOFIsAnEmptyFrameWhenAcknowledged(t *testing.T) {
	// negative control: always send eofInput → the server reads "\nexit\n" where the empty frame
	// should be, and the word reaches whatever the shell was running.
	var s *seen
	base, s := termServerAs(t, []string{ProtoTTY, ProtoLine}, func(ctx context.Context, c *websocket.Conn, read func() bool) {
		for read() {
			if k, f := s.lastFrame(); k == websocket.MessageBinary && f == "" {
				break
			}
		}
		_ = c.Write(ctx, websocket.MessageText, exitFrame("4"))
		_ = c.Close(websocket.StatusNormalClosure, "shell exited")
	})
	code, err, _, _ := attach(t, base, "cat\n")
	if err != nil || code != 4 {
		t.Fatalf("code %d, err %v", code, err)
	}
	if got := s.input(); got != "cat\n" {
		t.Errorf("the shell was sent %q, want the stdin bytes and nothing else", got)
	}
	if k, f := s.lastFrame(); k != websocket.MessageBinary || f != "" {
		t.Errorf("the last frame is %v %q, want an empty BINARY one", k, f)
	}
	// A stdin that is no terminal never asks for a pty.
	if got := s.req.Header.Get("Sec-WebSocket-Protocol"); got != ProtoLine {
		t.Errorf("offered %q, want %q", got, ProtoLine)
	}
}

func TestAttachEOFIsExitForAnOlderServer(t *testing.T) {
	// negative control: always send the empty frame → an older server writes nothing to the shell,
	// which never ends; here the server reads an empty frame where "\nexit\n" should be.
	var s *seen
	base, s := termServer(t, func(ctx context.Context, c *websocket.Conn, read func() bool) {
		for !strings.Contains(s.input(), "exit") && read() {
			if _, f := s.lastFrame(); f == "" {
				break
			}
		}
		_ = c.Write(ctx, websocket.MessageText, exitFrame("0"))
		_ = c.Close(websocket.StatusNormalClosure, "shell exited")
	})
	if code, err, _, _ := attach(t, base, "ls\n"); err != nil || code != 0 {
		t.Fatalf("code %d, err %v", code, err)
	}
	if got := s.input(); got != "ls\n\nexit\n" {
		t.Errorf("the shell was sent %q", got)
	}
}

func TestAttachExitCodeComesOnlyFromATextFrame(t *testing.T) {
	// negative control: match the exit notice on BINARY frames too → the container's own output
	// decides pstack's exit code: 0 instead of 3 in the first case, 0 and no error in the second.
	spoof := []byte("\r\n[pstack] shell exited (0).\r\n")
	base, _ := termServer(t, func(ctx context.Context, c *websocket.Conn, read func() bool) {
		_ = c.Write(ctx, websocket.MessageBinary, spoof)
		_ = c.Write(ctx, websocket.MessageText, exitFrame("3"))
		_ = c.Close(websocket.StatusNormalClosure, "shell exited")
	})
	if code, err, _, _ := attach(t, base, ""); err != nil || code != 3 {
		t.Fatalf("code %d, err %v — want 3", code, err)
	}
	base, _ = termServer(t, func(ctx context.Context, c *websocket.Conn, read func() bool) {
		_ = c.Write(ctx, websocket.MessageBinary, spoof)
		_ = c.Close(websocket.StatusNormalClosure, "")
	})
	code, err, out, _ := attach(t, base, "")
	if err == nil || !strings.Contains(err.Error(), "connection lost") || code == 0 {
		t.Fatalf("code %d, err %v — a socket that ends with no notice is a lost connection", code, err)
	}
	if out != string(spoof) {
		t.Errorf("stdout %q", out)
	}
}

func TestAttachMapsHowTheSessionEnded(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script func(ctx context.Context, c *websocket.Conn)
		code   int
		err    string
	}{
		// negative control: return the notice's number unchecked → -1 leaves as the process status.
		{"a signalled shell is 1", func(ctx context.Context, c *websocket.Conn) {
			_ = c.Write(ctx, websocket.MessageText, exitFrame("-1"))
			_ = c.Close(websocket.StatusNormalClosure, "shell exited")
		}, 1, ""},
		// negative control: drop the 0..255 bound → 4096 is returned and the OS truncates it to 0.
		{"a status no process can have is 1", func(ctx context.Context, c *websocket.Conn) {
			_ = c.Write(ctx, websocket.MessageText, exitFrame("4096"))
			_ = c.Close(websocket.StatusNormalClosure, "shell exited")
		}, 1, ""},
		// negative control: treat every close as "connection lost" → the operator is not told the
		// shell never started.
		{"spawn failed", func(ctx context.Context, c *websocket.Conn) {
			_ = c.Write(ctx, websocket.MessageText, []byte("\r\n[pstack] could not start a shell: no such file\r\n"))
			_ = c.Close(websocket.StatusInternalError, "spawn failed")
		}, 1, "the shell did not start"},
		// negative control: the same, for 1001.
		{"server stopping", func(ctx context.Context, c *websocket.Conn) {
			_ = c.Close(websocket.StatusGoingAway, "server stopping")
		}, 1, "server stopping"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, _ := termServer(t, func(ctx context.Context, c *websocket.Conn, _ func() bool) { tc.script(ctx, c) })
			code, err, _, _ := attach(t, base, "")
			if code != tc.code {
				t.Errorf("code %d, want %d", code, tc.code)
			}
			if (tc.err == "") != (err == nil) || (err != nil && err.Error() != tc.err) {
				t.Errorf("err %v, want %q", err, tc.err)
			}
		})
	}
}

func TestAttachSurfacesARefusalInTheServersWords(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		// negative control: report "the API answered 409" for every refusal → the sentence is lost.
		{"409 verbatim", 409, `{"error":"container \"pr-1_app.2.t2\" runs on node w1; a terminal can only reach tasks on this node","node":"w1"}`,
			`container "pr-1_app.2.t2" runs on node w1; a terminal can only reach tasks on this node`},
		// negative control: drop the containers line → the operator is not told what to pass.
		{"404 lists the containers", 404, `{"error":"no container \"x\" in deployment d","containers":["probe-app-1","probe-db-1"]}`,
			"no container \"x\" in deployment d\ncontainers: probe-app-1, probe-db-1"},
		// negative control: print the body when it is not the API's JSON → a proxy's HTML page on stderr.
		{"a body that is not the API's is only its status", 502, `<html>bad gateway</html>`, "the API answered 502"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			code, err, _, _ := attach(t, srv.URL, "")
			if err == nil || err.Error() != tc.want || code == 0 {
				t.Fatalf("code %d, err %q, want %q", code, err, tc.want)
			}
		})
	}
}

func TestAttachNeverFollowsARedirect(t *testing.T) {
	// negative control: drop CheckRedirect → the bearer token is resent to the redirect's target,
	// which answers the upgrade, and this returns 0.
	var leaked string
	other, _ := termServer(t, func(ctx context.Context, c *websocket.Conn, _ func() bool) {
		_ = c.Write(ctx, websocket.MessageText, exitFrame("0"))
		_ = c.Close(websocket.StatusNormalClosure, "shell exited")
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("Authorization")
		http.Redirect(w, r, other+r.URL.RequestURI(), http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	code, err, _, _ := attach(t, srv.URL, "")
	if err == nil || err.Error() != "the API answered 307" || code == 0 || leaked != "Bearer tok" {
		t.Fatalf("code %d, err %v", code, err)
	}
}

func TestAttachTakesAFrameLargerThanTheLibrarysDefault(t *testing.T) {
	// negative control: drop SetReadLimit → the library's 32768-byte default closes the socket on
	// this frame ("read limited") and the session is lost mid-output.
	big := bytes.Repeat([]byte("0123456789"), 4096) // 40 KiB
	base, _ := termServer(t, func(ctx context.Context, c *websocket.Conn, _ func() bool) {
		_ = c.Write(ctx, websocket.MessageBinary, big)
		_ = c.Write(ctx, websocket.MessageText, exitFrame("0"))
		_ = c.Close(websocket.StatusNormalClosure, "shell exited")
	})
	code, err, out, _ := attach(t, base, "")
	if err != nil || code != 0 || out != string(big) {
		t.Fatalf("code %d, err %v, %d bytes of %d", code, err, len(out), len(big))
	}
}

// gate is a stdout whose reader has stalled: its first Write blocks until open is closed.
type gate struct {
	open <-chan struct{}
	bytes.Buffer
}

func (g *gate) Write(b []byte) (int, error) {
	<-g.open
	return g.Buffer.Write(b)
}

func TestAttachKeepsReadingWhileStdoutIsStalled(t *testing.T) {
	// negative control: write each frame to stdout inside the read loop → the socket is not read
	// while stdout is blocked, the server's write deadline expires, and the session ends in
	// "connection lost" with the output cut short. Return without draining → fewer bytes than sent.
	const frames = 1024 // × 32 KiB = 32 MiB: more than loopback's buffers hold
	frame := bytes.Repeat([]byte("x"), 32<<10)
	open := make(chan struct{})
	base, _ := termServer(t, func(ctx context.Context, c *websocket.Conn, _ func() bool) {
		defer close(open) // stdout resumes only once the server is done, or has given up
		for i := 0; i < frames; i++ {
			wctx, done := context.WithTimeout(ctx, 2*time.Second) // ws.go's per-write deadline, shortened
			err := c.Write(wctx, websocket.MessageBinary, frame)
			done()
			if err != nil {
				return
			}
		}
		_ = c.Write(ctx, websocket.MessageText, exitFrame("6"))
		_ = c.Close(websocket.StatusNormalClosure, "shell exited")
	})
	out := &gate{open: open}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	code, err := Attach(ctx, base, "tok", "pstack/test", "d", "probe-app-1", "", strings.NewReader(""), out, io.Discard)
	if err != nil || code != 6 || out.Len() != frames*len(frame) {
		t.Fatalf("code %d, err %v, %d bytes of %d", code, err, out.Len(), frames*len(frame))
	}
}
