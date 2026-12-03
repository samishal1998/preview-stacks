//go:build linux

package terminal

import (
	"bytes"
	"context"
	"io"
	"os"
	osexec "os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/sys/unix"
)

// A real pty stands in for the operator's terminal: `in` is its slave, and what Attach did to the
// terminal is read back from the kernel.

func termiosOf(t *testing.T, f *os.File) unix.Termios {
	t.Helper()
	var tio *unix.Termios
	if err := control(f, func(fd int) (err error) { tio, err = unix.IoctlGetTermios(fd, unix.TCGETS); return }); err != nil {
		t.Fatal(err)
	}
	return *tio
}

func isRaw(tio unix.Termios) bool { return tio.Lflag&(unix.ICANON|unix.ECHO) == 0 }

// syncBuf is a stderr the test reads while Attach writes it.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never: " + what)
		}
	}
}

type result struct {
	code int
	err  error
}

// session starts Attach on a fresh 100×30 terminal against a server that answers with protos, says
// hello, and then runs script. It returns once the client has printed the hello — by then it has
// decided about raw mode.
func session(t *testing.T, protos []string, out *syncBuf, script func(ctx context.Context, c *websocket.Conn, read func() bool, s *seen)) (master, slave *os.File, s *seen, done chan result) {
	t.Helper()
	master, slave = openPTY(t, 100, 30)
	if _, ok := ttyState(slave); !ok {
		t.Skip("no stty here")
	}
	// s is set before Attach dials, and the handler only runs after that.
	base, s := termServerAs(t, protos, func(ctx context.Context, c *websocket.Conn, read func() bool) {
		_ = c.Write(ctx, websocket.MessageText, []byte("hello"))
		script(ctx, c, read, s)
	})
	errOut := &syncBuf{}
	done = make(chan result, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	go func() {
		code, err := Attach(ctx, base, "tok", "pstack/test", "d", "probe-app-1", "", slave, out, errOut)
		done <- result{code, err}
	}()
	waitFor(t, "the banner on stderr", func() bool { return strings.Contains(errOut.String(), "hello") })
	return master, slave, s, done
}

func TestAttachGoesRawOnlyWhenGivenAPty(t *testing.T) {
	for _, tc := range []struct {
		name   string
		protos []string
		raw    bool
	}{
		// negative control: never call rawMode → the remote pty echoes and the local one does too.
		{"the server gave a pty", []string{ProtoTTY, ProtoLine}, true},
		// negative control: go raw whenever stdin is a terminal → against a server that ignored the
		// offer nothing echoes and Enter sends CR to a shell with no line discipline.
		{"an older server answers nothing", nil, false},
		// negative control: the same, for a server that could not open a pty.
		{"the server answered line mode", []string{ProtoLine}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			_, slave, s, done := session(t, tc.protos, &syncBuf{}, func(ctx context.Context, c *websocket.Conn, _ func() bool, _ *seen) {
				<-release
				_ = c.Write(ctx, websocket.MessageText, exitFrame("3"))
				_ = c.Close(websocket.StatusNormalClosure, "shell exited")
			})
			before := termiosOf(t, slave)
			if tc.raw {
				// session() returned after the banner, and raw mode comes before the first read.
				if !isRaw(before) {
					t.Errorf("the terminal is not raw during a pty session")
				}
			} else if isRaw(before) {
				t.Errorf("the terminal went raw without a pty")
			}
			close(release)
			if r := <-done; r.err != nil || r.code != 3 {
				t.Fatalf("code %d, err %v", r.code, r.err)
			}
			if after := termiosOf(t, slave); isRaw(after) {
				t.Errorf("the terminal was left raw")
			}
			// A terminal asks for a pty, and says how big it is.
			if got := s.req.Header.Get("Sec-WebSocket-Protocol"); got != ProtoTTY+","+ProtoLine {
				t.Errorf("offered %q", got)
			}
			if q := s.req.URL.Query(); q.Get("cols") != "100" || q.Get("rows") != "30" {
				t.Errorf("asked %s, want cols=100&rows=30", s.req.URL.RawQuery)
			}
		})
	}
}

func TestAttachForwardsResizeAsText(t *testing.T) {
	// negative control: send the resize as a BINARY frame → the server types the JSON into the shell.
	// Drop the SIGWINCH handler → no frame at all.
	master, slave, s, done := session(t, []string{ProtoTTY}, &syncBuf{}, func(ctx context.Context, c *websocket.Conn, read func() bool, s *seen) {
		for read() {
			if _, f := s.lastFrame(); strings.Contains(f, "resize") {
				break
			}
		}
		_ = c.Write(ctx, websocket.MessageText, exitFrame("0"))
		_ = c.Close(websocket.StatusNormalClosure, "shell exited")
	})
	waitFor(t, "raw mode", func() bool { return isRaw(termiosOf(t, slave)) })
	if err := Resize(master, 132, 43); err != nil {
		t.Fatal(err)
	}
	// This process is not in the pty's session, so the kernel's SIGWINCH went nowhere: send our own.
	if err := syscall.Kill(os.Getpid(), syscall.SIGWINCH); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.err != nil || r.code != 0 {
		t.Fatalf("code %d, err %v", r.code, r.err)
	}
	if k, f := s.lastFrame(); k != websocket.MessageText || f != string(ResizeFrame(132, 43)) {
		t.Fatalf("the server read %v %q, want TEXT %s", k, f, ResizeFrame(132, 43))
	}
}

// boom is a stdout whose Write panics.
type boom struct{}

func (boom) Write([]byte) (int, error) { panic("stdout is gone") }

func TestAttachRestoresOnSignalAndPanic(t *testing.T) {
	// negative control: drop both `defer restore()` → the terminal stays raw in both cases. Drop the
	// guard around the frame write → the panic takes the test binary down.
	t.Run("a signal", func(t *testing.T) {
		_, slave, _, done := session(t, []string{ProtoTTY}, &syncBuf{}, func(ctx context.Context, c *websocket.Conn, read func() bool, _ *seen) {
			for read() {
			}
		})
		// Raw mode is entered after the handlers are installed, so SIGTERM cannot kill the test.
		waitFor(t, "raw mode", func() bool { return isRaw(termiosOf(t, slave)) })
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if r := <-done; r.code != 1 || r.err == nil || r.err.Error() != "interrupted" {
			t.Fatalf("code %d, err %v, want 1 interrupted", r.code, r.err)
		}
		if isRaw(termiosOf(t, slave)) {
			t.Fatal("the terminal was left raw after SIGTERM")
		}
	})
	t.Run("a panic", func(t *testing.T) {
		release := make(chan struct{})
		var out boom
		_, slave := openPTY(t, 100, 30)
		base, _ := termServerAs(t, []string{ProtoTTY}, func(ctx context.Context, c *websocket.Conn, read func() bool) {
			<-release
			_ = c.Write(ctx, websocket.MessageBinary, []byte("output"))
			for read() {
			}
		})
		done := make(chan result, 1)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		go func() {
			code, err := Attach(ctx, base, "tok", "pstack/test", "d", "probe-app-1", "", slave, out, &syncBuf{})
			done <- result{code, err}
		}()
		waitFor(t, "raw mode", func() bool { return isRaw(termiosOf(t, slave)) })
		close(release)
		if r := <-done; r.code != 1 || r.err == nil {
			t.Fatalf("code %d, err %v, want a failed session", r.code, r.err)
		}
		if isRaw(termiosOf(t, slave)) {
			t.Fatal("the terminal was left raw after a panic")
		}
	})
	// `pstack ssh host | head`: a write to fd 1 that nobody reads. It takes a process of its own — the
	// default action for that EPIPE is death by SIGPIPE, and no defer runs.
	// negative control: drop syscall.SIGPIPE from Attach's NotifyContext → the child dies of "signal:
	// broken pipe" and the terminal stays raw.
	t.Run("stdout closed", func(t *testing.T) {
		if base := os.Getenv("PSTACK_TEST_ATTACH_BASE"); base != "" { // the child
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if _, err := Attach(ctx, base, "tok", "pstack/test", "d", "probe-app-1", "", os.Stdin, os.Stdout, io.Discard); err != nil && err.Error() == "interrupted" {
				os.Exit(7)
			}
			os.Exit(8)
		}
		release := make(chan struct{})
		_, slave := openPTY(t, 100, 30)
		if _, ok := ttyState(slave); !ok {
			t.Skip("no stty here")
		}
		base, _ := termServerAs(t, []string{ProtoTTY}, func(ctx context.Context, c *websocket.Conn, read func() bool) {
			<-release
			_ = c.Write(ctx, websocket.MessageBinary, []byte("output"))
			for read() {
			}
		})
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		child := osexec.Command(os.Args[0], "-test.run=^TestAttachRestoresOnSignalAndPanic$/^stdout_closed$")
		child.Env = append(os.Environ(), "PSTACK_TEST_ATTACH_BASE="+base)
		child.Stdin, child.Stdout = slave, w
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		_, _ = r.Close(), w.Close() // the child's is the only write end, and nobody reads
		waitFor(t, "raw mode", func() bool { return isRaw(termiosOf(t, slave)) })
		close(release)
		werr := child.Wait()
		if isRaw(termiosOf(t, slave)) {
			t.Errorf("the terminal was left raw after stdout closed")
		}
		if child.ProcessState.ExitCode() != 7 {
			t.Errorf("the client ended with %v, want exit 7 (interrupted)", werr)
		}
	})
}
