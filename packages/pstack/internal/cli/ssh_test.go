package cli

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"
)

// sshAPI is a fake host: one deployment `d` whose service `app` is container probe-app-1, and a
// terminal route that echoes what it was sent and ends with status 7. hits counts every request.
func sshAPI(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		switch r.URL.Path {
		case "/api/deployments/d/runtime":
			_, _ = w.Write([]byte(`{"id":"d","orchestrator":"compose","reachable":true,"services":["app"],"routes":[],
				"containers":[{"name":"probe-app-1","service":"app","state":"running","remote":false,"job":false}]}`))
		case "/api/deployments/d/terminal":
			if r.URL.Query().Get("container") != "probe-app-1" || r.URL.Query().Get("shell") != "bash" {
				w.WriteHeader(404)
				_, _ = w.Write([]byte(`{"error":"no container \"` + r.URL.Query().Get("container") + `\" in deployment d","containers":["probe-app-1"]}`))
				return
			}
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			ctx := context.Background()
			_, in, _ := c.Read(ctx)
			_ = c.Write(ctx, websocket.MessageBinary, append([]byte("got: "), in...))
			_ = c.Write(ctx, websocket.MessageText, []byte("\r\n[pstack] shell exited (7).\r\n"))
			_ = c.Close(websocket.StatusNormalClosure, "shell exited")
		default:
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":"no such deployment: x"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &hits
}

func runSSH(env map[string]string, stdin string, argv ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := Run(argv, IO{Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errOut, Env: func(k string) (string, bool) { v, ok := env[k]; return v, ok }})
	return code, out.String(), errOut.String()
}

func TestSSHMirrorsTheShellsStatus(t *testing.T) {
	// negative control: return nil from sshCmd whenever Attach has no error → exit 0 for a shell
	// that exited 7, and a script's `pstack ssh … && deploy` runs the deploy.
	base, _ := sshAPI(t)
	code, out, errOut := runSSH(map[string]string{"PSTACK_API_URL": base, "PSTACK_TOKEN": "tok"}, "echo hi\n",
		"ssh", "--stack", "d", "--app", "app", "--shell", "bash")
	if code != 7 {
		t.Fatalf("exit %d, want the shell's 7. stderr: %s", code, errOut)
	}
	if out != "got: echo hi\n" {
		t.Errorf("stdout %q", out)
	}
	if !strings.Contains(errOut, "shell exited (7)") || strings.Contains(errOut, "pstack: ") {
		t.Errorf("stderr %q: the server's notice, and no line of pstack's own", errOut)
	}
}

func TestSSHFailuresAreOneAndSayWhy(t *testing.T) {
	base, _ := sshAPI(t)
	env := map[string]string{"PSTACK_API_URL": base, "PSTACK_TOKEN": "tok"}
	for _, tc := range []struct {
		name string
		argv []string
		want string
	}{
		// negative control: exit with the usage code on a resolution failure → 3, and CI reads a
		// missing container as a typo in its own script.
		{"no such service", []string{"ssh", "--stack", "d", "--app", "web"}, `pstack: no container for service "web" in deployment d (services: app)`},
		// negative control: drop the containers line from the refusal → the names are not offered.
		{"the server's 404 and its container list", []string{"ssh", "--stack", "d", "--container", "nope", "--shell", "bash"}, "pstack: no container \"nope\" in deployment d\ncontainers: probe-app-1"},
		// negative control: build the Getter without apiError → the raw body is printed instead.
		{"the API's sentence for an unknown deployment", []string{"ssh", "--stack", "gone", "--app", "app"}, "pstack: no such deployment: x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, _, errOut := runSSH(env, "", tc.argv...)
			if code != ExitFailed || !strings.Contains(errOut, tc.want) {
				t.Fatalf("exit %d, stderr %q — want 1 and %q", code, errOut, tc.want)
			}
		})
	}
}

func TestSSHUsageErrorsAskNothing(t *testing.T) {
	base, hits := sshAPI(t)
	full := map[string]string{"PSTACK_API_URL": base, "PSTACK_TOKEN": "tok"}
	for _, tc := range []struct {
		name string
		env  map[string]string
		argv []string
		want string
	}{
		// negative control (the six usage rows): move the checks below Resolve → the runtime is
		// fetched first and hits is not 0.
		{"nothing to reach", full, []string{"ssh"}, "usage: pstack ssh"},
		{"a hostname and --stack", full, []string{"ssh", "app-d.preview.test", "--stack", "d", "--app", "app"}, "usage: pstack ssh"},
		{"a hostname and --app", full, []string{"ssh", "app-d.preview.test", "--app", "app"}, "usage: pstack ssh"},
		{"--app with no --stack", full, []string{"ssh", "--app", "app"}, "usage: pstack ssh"},
		{"--stack with neither --app nor --container", full, []string{"ssh", "--stack", "d"}, "usage: pstack ssh"},
		{"a second word", full, []string{"ssh", "app-d.preview.test", "ls"}, "usage: pstack ssh"},
		// negative control: leave the allowlist to the server → the 400 costs a request and an
		// audit row is never the issue, but hits is 1.
		{"a shell outside the allowlist", full, []string{"ssh", "--stack", "d", "--app", "app", "--shell", "evil"}, "--shell must be one of: sh, bash, ash, zsh, fish"},
		// negative control: drop "ssh" from the -n refusal list → a real shell opens on a dry run.
		{"-n", full, []string{"ssh", "-n", "--stack", "d", "--app", "app"}, "ssh has no dry run. Nothing ran."},
		// negative control: give PSTACK_API_URL a default → this dials it instead of refusing.
		{"no PSTACK_API_URL", map[string]string{"PSTACK_TOKEN": "tok"}, []string{"ssh", "--stack", "d", "--app", "app"}, "set PSTACK_API_URL"},
		// negative control: send an empty bearer → one request, and the API's 401 instead of what to set.
		{"no PSTACK_TOKEN", map[string]string{"PSTACK_API_URL": base}, []string{"ssh", "--stack", "d", "--app", "app"}, "set PSTACK_TOKEN — either the host's own token, or a personal one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := hits.Load()
			code, out, errOut := runSSH(tc.env, "", tc.argv...)
			if code != ExitUsage || !strings.Contains(errOut, tc.want) || out != "" {
				t.Fatalf("exit %d, stdout %q, stderr %q — want 3 and %q", code, out, errOut, tc.want)
			}
			if n := hits.Load() - before; n != 0 {
				t.Fatalf("%d requests were made before the refusal", n)
			}
		})
	}
}

func TestSSHHelpNamesEveryFlagItParses(t *testing.T) {
	// negative control: add a flag to ParseArgs and not to the page (or to `flags`) → the shell
	// never offers it and the page never mentions it.
	page, offered := CommandHelp("ssh"), strings.Join(completionFlags("ssh"), " ")
	for _, f := range []string{"--stack", "--app", "--container", "--shell"} {
		if !strings.Contains(page, f) || !strings.Contains(offered, f) || !strings.Contains(Usage("x"), f) {
			t.Errorf("%s: in the page %v, offered %v, in the manual %v", f, strings.Contains(page, f), strings.Contains(offered, f), strings.Contains(Usage("x"), f))
		}
	}
	if !strings.Contains(page, "a pty") || !strings.Contains(page, "line mode") || !strings.Contains(page, "Not SSH") {
		t.Errorf("the page must state both modes and what this is not:\n%s", page)
	}
}
