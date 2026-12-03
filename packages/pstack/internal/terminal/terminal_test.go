package terminal

import (
	"strings"
	"testing"
	"time"

	"github.com/samishal1998/preview-stacks/packages/pstack/internal/auth"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/jsonx"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/store"
)

// negative control: return who.User.Username for KindShare in ActorOf → the share case nil-derefs.
//
// MayOpenTerminal used to live here and is gone: it hard-coded "admin", which contradicted the
// agreed matrix once roles landed (a terminal is developer-and-above, because a developer can
// already run arbitrary compose through `up`). Who may open one is now one row in
// internal/api/permissions.go, and permissions_test.go asserts it — a second, weaker copy of an
// authorization rule is exactly the drift this codebase keeps closing.
func TestPrincipals(t *testing.T) {
	root := auth.Principal{Kind: auth.KindRoot}
	share := auth.Principal{Kind: auth.KindShare, Deployment: "pr-1"}
	user := auth.Principal{Kind: auth.KindUser, User: &auth.UserRow{Username: "bob", Role: "admin"}}
	if ActorOf(root) != "root (PSTACK_TOKEN)" || ActorOf(share) != "share-link (pr-1)" || ActorOf(user) != "bob" {
		t.Fatal("actorOf")
	}
	if !IsShell("bash") || IsShell("cmd") || IsShell(nil) || IsShell(1) {
		t.Fatal("isShell")
	}
}

// negative control: drop `-t` from the pty argv (docker then allocates no terminal in the
// container), or add anything to the line-mode one.
func TestExecArgv(t *testing.T) {
	if got := strings.Join(ExecArgv("abc; rm -rf /", "sh", ""), "\x00"); got != "docker\x00exec\x00-i\x00abc; rm -rf /\x00sh" {
		t.Fatalf("line mode %q: argv must not be re-split, and is what it always was", got)
	}
	if got := strings.Join(ExecArgv("abc", "bash", "17"), " "); got != "docker exec -it -e PSTACK_TERMINAL=17 abc bash" {
		t.Fatalf("pty mode %q", got)
	}
	if got := ReapArgv("abc; x", "17"); strings.Join(got[:5], "\x00") != "docker\x00exec\x00abc; x\x00sh\x00-c" || got[len(got)-1] != "17" || len(got) != 8 {
		t.Fatalf("reap %q", got)
	}
}

// negative control: accept a side of 0 → the kernel is told the window has no columns.
func TestParseResize(t *testing.T) {
	if c, r, ok := ParseResize(ResizeFrame(132, 43)); !ok || c != 132 || r != 43 {
		t.Fatalf("round trip: %d %d %v", c, r, ok)
	}
	if string(ResizeFrame(132, 43)) != `{"type":"resize","cols":132,"rows":43}` {
		t.Fatalf("frame %s", ResizeFrame(132, 43))
	}
	for _, bad := range []string{
		`{"type":"resize","cols":0,"rows":43}`, `{"type":"resize","cols":80,"rows":1001}`, `{"type":"resize","cols":-1,"rows":5}`,
		`{"type":"other","cols":80,"rows":24}`, `{"cols":80,"rows":24}`, `{"type":"resize","cols":"80","rows":24}`,
		`ls -la`, ``, `[80,24]`, `{"type":"resize","cols":70000,"rows":24}`,
	} {
		if _, _, ok := ParseResize([]byte(bad)); ok {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// negative control: drop `AND ended_at IS NULL` from Close → the second Close changes endedAt.
func TestAudit(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := NewAudit(s)
	id, err := a.Open(OpenArgs{Actor: "bob", Deployment: "pr-1", Container: "web-1", ContainerID: "abc", Shell: "sh"})
	if err != nil || id != 1 {
		t.Fatalf("open %d %v", id, err)
	}
	rows, _ := a.Recent(0)
	b, _ := jsonx.Marshal(rows)
	if !strings.HasPrefix(string(b), `[{"id":1,"actor":"bob","deployment":"pr-1","container":"web-1","shell":"sh","startedAt":`) || !strings.HasSuffix(string(b), `,"endedAt":null}]`) {
		t.Fatalf("recent %s", b)
	}
	if err := a.Close(id); err != nil {
		t.Fatal(err)
	}
	rows, _ = a.Recent(100)
	first := *rows[0].EndedAt
	// the second close must not move the timestamp
	time.Sleep(3 * time.Millisecond)
	_ = a.Close(id)
	rows, _ = a.Recent(100)
	if *rows[0].EndedAt != first {
		t.Fatal("close moved ended_at")
	}
	if empty, _ := NewAudit(s).Recent(1); empty == nil {
		t.Fatal("nil")
	}
}
