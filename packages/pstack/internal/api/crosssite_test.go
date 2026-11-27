package api

import (
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/samishal1998/preview-stacks/packages/pstack/internal/auth"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/events"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/exec"
)

// csRefused is this rule's 403, apart from the role gate's and a share link's.
const csRefused = `"error": "cross-origin request refused"`

// csDo is one request through handle() on host, with headers h as key, value pairs.
func csDo(s *Server, method, path, host, body string, h ...string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = host
	for i := 0; i+1 < len(h); i += 2 {
		req.Header.Set(h[i], h[i+1])
	}
	s.handle(rec, req)
	return rec
}

// csUsers is the usernames on s.
func csUsers(t *testing.T, s *Server) []string {
	t.Helper()
	rows, err := s.auth.ListUsers()
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(rows))
	for i, u := range rows {
		names[i] = u.Username
	}
	return names
}

// negative control: drop the crossSite call from handle() → every refused row answers 201 and the
// account exists; drop the bearer test → the bearer row is 403; drop the Origin arm → the three
// Origin rows are 201; compare hostnames without the port → the other-port row is 201; refuse
// GET too → the read is 403.
func TestCrossSiteWritesAreRefused(t *testing.T) {
	s := signalsServer(t)
	_, session, _ := grafanaAccount(t, s, "ada", auth.Admin)
	cookie := "pstack_session=" + session
	const host = "control.preview.example.com"

	for i, tc := range []struct {
		name, host string
		h          []string
		code       int
	}{
		{"same-site", host, []string{"cookie", cookie, "sec-fetch-site", "same-site"}, 403},
		{"cross-site", host, []string{"cookie", cookie, "sec-fetch-site", "cross-site"}, 403},
		{"same-origin", host, []string{"cookie", cookie, "sec-fetch-site", "same-origin"}, 201},
		{"none", host, []string{"cookie", cookie, "sec-fetch-site", "none"}, 201},
		{"neither header", host, []string{"cookie", cookie}, 201},
		{"a bearer with same-site", host, []string{"authorization", "Bearer t0ken", "sec-fetch-site", "same-site"}, 201},
		{"another origin", host, []string{"cookie", cookie, "origin", "https://pr-1.preview.example.com"}, 403},
		{"another port", "10.0.0.5:7878", []string{"cookie", cookie, "origin", "http://10.0.0.5:9000"}, 403},
		{"a null origin", host, []string{"cookie", cookie, "origin", "null"}, 403},
		{"its own origin", host, []string{"cookie", cookie, "origin", "https://" + host}, 201},
		{"its own origin and port", "10.0.0.5:7878", []string{"cookie", cookie, "origin", "http://10.0.0.5:7878"}, 201},
		// Sec-Fetch-Site decides when present: a dev proxy rewrites Host and leaves Origin.
		{"same-origin behind a proxy that rewrites Host", "127.0.0.1:7878", []string{"cookie", cookie, "sec-fetch-site", "same-origin", "origin", "http://localhost:5273"}, 201},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := "user-" + strconv.Itoa(i)
			rec := csDo(s, "POST", "/api/users", tc.host, `{"username":"`+name+`","password":"correct-horse","role":"admin"}`, tc.h...)
			if rec.Code != tc.code {
				t.Fatalf("POST /api/users = %d, want %d: %s", rec.Code, tc.code, rec.Body)
			}
			made := false
			for _, u := range csUsers(t, s) {
				made = made || u == name
			}
			if made != (tc.code == 201) {
				t.Fatalf("account exists = %v after a %d", made, rec.Code)
			}
			if tc.code == 403 && !strings.Contains(rec.Body.String(), csRefused) {
				t.Fatalf("body = %s", rec.Body)
			}
		})
	}

	t.Run("a read is not refused", func(t *testing.T) {
		if rec := csDo(s, "GET", "/api/users", host, "", "cookie", cookie, "sec-fetch-site", "same-site"); rec.Code != 200 {
			t.Fatalf("GET /api/users = %d: %s", rec.Code, rec.Body)
		}
	})
}

// negative control: drop isUpgrade from crossSite → a refused upgrade reaches the terminal route:
// not 403, and a session row.
func TestCrossSiteTerminalUpgradeIsRefused(t *testing.T) {
	s := signalsServer(t)
	_, session, _ := grafanaAccount(t, s, "ada", auth.Admin)
	crDeploy(t, s, "pr-1", "myapp-pr-1", crCompose)
	// One running container the deployment owns, so an upgrade that is let through opens a session.
	f := exec.NewFake(nil, "")
	f.Answer = func(cmd string) (exec.Result, bool) {
		switch {
		case strings.HasPrefix(cmd, "docker ps -aq"):
			return exec.Result{OK: true, Stdout: "c0ffee123456"}, true
		case strings.HasPrefix(cmd, "docker inspect"):
			return exec.Result{OK: true, Stdout: `[{"Id":"c0ffee123456","Name":"/myapp-pr-1-web-1","Config":{"Image":"nginx","Labels":{"com.docker.compose.service":"web","com.docker.compose.project":"myapp-pr-1"}},"State":{"Status":"running"},"NetworkSettings":{"Networks":{},"Ports":{}}}]`}, true
		}
		return exec.Result{}, false
	}
	s.host = f
	const host = "control.preview.example.com"
	upgrade := func(h ...string) *httptest.ResponseRecorder {
		return csDo(s, "GET", "/api/deployments/pr-1/terminal?container=myapp-pr-1-web-1", host, "",
			append([]string{"cookie", "pstack_session=" + session, "upgrade", "websocket", "connection", "Upgrade"}, h...)...)
	}
	rows := func() int {
		t.Helper()
		got, err := s.terminals.Recent(500)
		if err != nil {
			t.Fatal(err)
		}
		return len(got)
	}

	for _, h := range [][]string{{"sec-fetch-site", "same-site"}, {"origin", "https://pr-1.preview.example.com"}} {
		if rec := upgrade(h...); rec.Code != 403 || !strings.Contains(rec.Body.String(), csRefused) {
			t.Fatalf("%v = %d: %s", h, rec.Code, rec.Body)
		}
	}
	if n := rows(); n != 0 {
		t.Fatalf("%d terminal sessions after refused upgrades", n)
	}
	// The same upgrade from its own origin is let through. The recorder cannot be hijacked, so the
	// handshake fails after the row is written.
	if rec := upgrade("origin", "https://"+host); rec.Code == 403 || rows() != 1 {
		t.Fatalf("own origin = %d, %d terminal sessions", rec.Code, rows())
	}
}

// negative control: skip the crossSite call in handle() when s.opts.Token is empty → the cross-site
// POST answers 201 and the account exists.
func TestCrossSiteAppliesWithNoToken(t *testing.T) {
	s, err := New(Options{DataDir: t.TempDir(), RoutingDir: t.TempDir(), Bus: events.New(), Log: func(string) {}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	post := func(name string, h ...string) *httptest.ResponseRecorder {
		return csDo(s, "POST", "/api/users", "127.0.0.1:7878", `{"username":"`+name+`","password":"correct-horse"}`, h...)
	}

	if rec := post("eve", "sec-fetch-site", "cross-site"); rec.Code != 403 || !strings.Contains(rec.Body.String(), csRefused) {
		t.Fatalf("cross-site = %d: %s", rec.Code, rec.Body)
	}
	if rec := post("eve", "origin", "https://example.org"); rec.Code != 403 {
		t.Fatalf("another origin = %d: %s", rec.Code, rec.Body)
	}
	if got := csUsers(t, s); len(got) != 0 {
		t.Fatalf("accounts = %v", got)
	}
	if rec := post("ada"); rec.Code != 201 {
		t.Fatalf("neither header = %d: %s", rec.Code, rec.Body)
	}
}
