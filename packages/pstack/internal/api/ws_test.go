//go:build linux

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/samishal1998/preview-stacks/packages/pstack/internal/events"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/terminal"
)

// terminalHarness is a Server and a URL whose every upgrade is one runTerminal on a local `sh` — no
// docker, and reap nil for the same reason (the route computes it; conformance asserts it). ?tty=1
// asks for a pty. ended receives once per finished session.
func terminalHarness(t *testing.T) (s *Server, srv *httptest.Server, url string, ended chan struct{}) {
	t.Helper()
	s, err := New(Options{DataDir: t.TempDir(), Bus: events.New(), Log: func(string) {}})
	if err != nil {
		t.Fatal(err)
	}
	ended = make(chan struct{}, 1)
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := s.terminals.Open(terminal.OpenArgs{Actor: "t", Deployment: "d", Container: "c", ContainerID: "c", Shell: "sh"})
		if err != nil {
			t.Error(err)
			return
		}
		var master, slave *os.File
		if r.URL.Query().Get("tty") != "" {
			if master, slave, err = terminal.OpenPTY(80, 24); err != nil {
				t.Error(err)
				return
			}
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		s.runTerminal(conn, []string{"sh"}, nil, "sh", "c", id, master, slave)
		ended <- struct{}{}
	}))
	t.Cleanup(srv.Close)
	if m, sl, err := terminal.OpenPTY(80, 24); err != nil {
		t.Skip("no pty here: " + err.Error())
	} else {
		_, _ = m.Close(), sl.Close()
	}
	return s, srv, "ws" + strings.TrimPrefix(srv.URL, "http") + "/", ended
}

// Every way a terminal session ends gives back what it took: the pipes or the pty master, the three
// goroutines, the audit row's end. A local `sh` is the argv, so no docker is involved, and reap is
// nil for the same reason (the route computes it; conformance asserts it).
//
// negative control: drop `defer master.Close()` → the fd count stays up after the pty cases. Keep the
// server's copy of the slave open after Start → the master never reads EIO and no pty case ends. Return from the reader on a write error (as it did before the EOF frame) → "line,
// EOF then dropped" never notices the client leave and its sh is never killed.
func TestTerminalSessionsLeakNothing(t *testing.T) {
	s, srv, url, ended := terminalHarness(t)
	t.Cleanup(s.Stop)

	fds := func() int {
		d, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(d)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	// until reads frames until the session's text so far contains want.
	until := func(c *websocket.Conn, want string) string {
		var all strings.Builder
		for !strings.Contains(all.String(), want) {
			_, b, err := c.Read(ctx)
			if err != nil {
				t.Fatalf("waiting for %q after %q: %v", want, all.String(), err)
			}
			all.Write(b)
		}
		return all.String()
	}
	bin := websocket.MessageBinary
	for _, tc := range []struct {
		name, query string
		drive       func(c *websocket.Conn)
	}{
		{"line, exits", "", func(c *websocket.Conn) {
			_ = c.Write(ctx, bin, []byte("exit 3\n"))
			until(c, "shell exited (3)")
		}},
		{"line, EOF frame", "", func(c *websocket.Conn) {
			_ = c.Write(ctx, bin, []byte("cat; exit 4\n"))
			_ = c.Write(ctx, bin, nil)
			until(c, "shell exited (4)")
		}},
		{"line, dropped", "", func(c *websocket.Conn) {
			_ = c.Write(ctx, bin, []byte("echo GO-$((1+1))\n"))
			until(c, "GO-2")
			_ = c.CloseNow()
		}},
		{"line, EOF then dropped", "", func(c *websocket.Conn) {
			// `exec` so the one process holding the pipes is the one the server kills.
			_ = c.Write(ctx, bin, []byte("echo GO-$((1+1)); exec sleep 300\n"))
			until(c, "GO-2")
			_ = c.Write(ctx, bin, nil)
			_ = c.Write(ctx, bin, []byte("typed after the end of input\n")) // a failed write must not end the reader
			_ = c.CloseNow()
		}},
		{"pty, exits", "?tty=1", func(c *websocket.Conn) {
			_ = c.Write(ctx, bin, []byte("exit 5\r"))
			until(c, "shell exited (5)")
		}},
		{"pty, dropped", "?tty=1", func(c *websocket.Conn) {
			// Killing the session leader hangs the pty up: the child dies and the master reads EIO.
			_ = c.Write(ctx, bin, []byte("echo GO-$((1+1)); sleep 300\r"))
			until(c, "GO-2")
			_ = c.CloseNow()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime.GC()
			goroutines, open := runtime.NumGoroutine(), fds()
			c, _, err := websocket.Dial(ctx, url+tc.query, nil)
			if err != nil {
				t.Fatal(err)
			}
			tc.drive(c)
			_ = c.CloseNow()
			select {
			case <-ended:
			case <-time.After(10 * time.Second):
				t.Fatal("the session did not end")
			}
			srv.CloseClientConnections()
			deadline := time.Now().Add(10 * time.Second)
			for runtime.NumGoroutine() > goroutines || fds() > open {
				if time.Now().After(deadline) {
					t.Fatalf("leaked: %d goroutines (was %d), %d fds (was %d)", runtime.NumGoroutine(), goroutines, fds(), open)
				}
				time.Sleep(20 * time.Millisecond)
			}
			rows, err := s.terminals.Recent(1)
			if err != nil || rows[0].EndedAt == nil {
				t.Fatalf("the audit row was not closed: %+v %v", rows, err)
			}
		})
	}
}

// A client that sent more than the shell reads has the server's reader parked in a write to the
// shell, where no socket read can report the client leaving or the server stopping.
//
// negative control: drop the probe goroutine in runTerminal → both "drops" cases wait out their 20 s.
// Drop it and the cancel() in the stop closure → all four do.
func TestTerminalBackloggedSessionEnds(t *testing.T) {
	// The backlog itself is flow control, not a fault: a client that is still there keeps its session.
	// negative control: have the probe cancel() whatever its write returned → no exit status arrives.
	t.Run("line, the shell catches up", func(t *testing.T) {
		t.Parallel() // its own Server, like every case here
		s, _, url, _ := terminalHarness(t)
		t.Cleanup(s.Stop)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		c, _, err := websocket.Dial(ctx, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer c.CloseNow()
		// Four probe intervals of a shell that reads nothing, then all of it.
		_ = c.Write(ctx, websocket.MessageBinary, []byte("sleep 8; cat >/dev/null; exit 7\n"))
		go func() {
			for i, chunk := 0, make([]byte, 64<<10); i < 256 && c.Write(ctx, websocket.MessageBinary, chunk) == nil; i++ {
			}
			_ = c.Write(ctx, websocket.MessageBinary, nil)
		}()
		probes := 0
		for all := ""; !strings.Contains(all, "shell exited (7)"); {
			_, b, err := c.Read(ctx)
			if err != nil {
				t.Fatalf("the session ended after %q: %v", all, err)
			}
			if len(b) == 0 {
				probes++
			}
			all += string(b)
		}
		if probes == 0 {
			t.Fatal("no probe was sent, so this showed nothing")
		}
	})
	for _, tc := range []struct{ name, query, cmd string }{
		// `exec` so the one process holding the pipes is the one the server kills.
		{"line", "", "echo GO-$((1+1)); exec sleep 31337\n"},
		{"pty", "?tty=1", "stty raw -echo; echo GO-$((1+1)); exec sleep 31337\r"},
	} {
		for _, how := range []string{"the client drops", "the server stops"} {
			t.Run(tc.name+", "+how, func(t *testing.T) {
				t.Parallel()
				s, _, url, ended := terminalHarness(t)
				stopped := false
				t.Cleanup(func() {
					if !stopped {
						s.Stop()
					}
				})
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer cancel()
				c, _, err := websocket.Dial(ctx, url+tc.query, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer c.CloseNow()
				_ = c.Write(ctx, websocket.MessageBinary, []byte(tc.cmd))
				for all := ""; !strings.Contains(all, "GO-2"); {
					_, b, err := c.Read(ctx)
					if err != nil {
						t.Fatalf("waiting for the shell after %q: %v", all, err)
					}
					all += string(b)
				}
				// Flood until this side's own write blocks: every buffer on the way to the shell is full.
				var sent atomic.Int64
				go func() {
					for chunk := make([]byte, 64<<10); c.Write(ctx, websocket.MessageBinary, chunk) == nil; {
						sent.Add(1)
					}
				}()
				for last := int64(-1); ; {
					time.Sleep(time.Second)
					if n := sent.Load(); n == last && n > 0 {
						break
					} else {
						last = n
					}
				}
				if how == "the client drops" {
					_ = c.CloseNow()
				} else {
					stopped = true
					go s.Stop()
				}
				select {
				case <-ended:
				case <-time.After(20 * time.Second):
					t.Fatalf("the session did not end within 20s of %s, %d KiB unread", how, sent.Load()*64)
				}
			})
		}
	}
}
