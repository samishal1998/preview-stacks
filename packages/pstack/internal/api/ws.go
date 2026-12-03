package api

import (
	"context"
	"io"
	"net/http"
	"os"
	osexec "os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"

	"github.com/samishal1998/preview-stacks/packages/pstack/internal/auth"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/exec"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/inspect"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/js"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/jsonx"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/registry"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/terminal"
)

// terminalRoute is GET /api/deployments/:id/terminal — a shell in a container, over a WebSocket.
// THE CONTAINER NAME IS NOT TRUSTED: the request is matched against the containers this deployment
// actually OWNS, and anything else is a 404. The upgrade decision — auth, which deployment, which
// container, is it running — is made here, because once the socket is up the only way to say "no"
// is a close frame the client has to interpret.
func (s *Server) terminalRoute(w http.ResponseWriter, r *http.Request, dep *registry.Deployment, who *auth.Principal, vars map[string]string) error {
	q := r.URL.RawQuery
	shell, ok := query(q, "shell")
	if !ok {
		shell = "sh"
	}
	if !terminal.IsShell(shell) {
		writeError(w, 400, "shell must be one of: "+strings.Join(terminal.Shells, ", "))
		return nil
	}
	wanted, _ := query(q, "container")
	if wanted == "" {
		writeError(w, 400, "container is required")
		return nil
	}
	st, err := s.resolveDep(dep.ID, vars)
	if err != nil {
		return err
	}
	// Challenge unknown skips a docker call this route has no use for.
	rt := inspect.DeploymentRuntime(inspect.RuntimeArgs{Stack: st.Stack, Runner: s.host, Challenge: inspect.Unknown, Orchestrator: orchestratorOf(st)})
	if !rt.Reachable {
		writeError(w, 503, "docker did not answer, so ownership of this container could not be checked")
		return nil
	}
	c := findContainer(rt, wanted)
	if c == nil {
		writeJSON(w, 404, jsonx.O("error", `no container "`+wanted+`" in deployment `+dep.ID, "containers", containerNames(rt)))
		return nil
	}
	if !strings.HasPrefix(c.State, "running") {
		writeError(w, 409, `container "`+c.Name+`" is `+c.State+", not running")
		return nil
	}
	if c.Remote {
		writeJSON(w, 409, jsonx.O("error", `container "`+c.Name+`" runs on node `+nodeOf(c)+"; a terminal can only reach tasks on this node", "node", c.Node))
		return nil
	}
	actor := terminal.ActorOf(*who)
	// The row exists BEFORE the socket does: a session that dies on upgrade still happened.
	sessionID, err := s.terminals.Open(terminal.OpenArgs{Actor: actor, Deployment: dep.ID, Container: c.Name, ContainerID: c.ID, Shell: shell})
	if err != nil {
		return err
	}
	if !isUpgrade(r) {
		_ = s.terminals.Close(sessionID)
		writeError(w, 426, "this endpoint expects a websocket upgrade")
		return nil
	}
	// A pty only for a client that offers pstack.tty, and it is opened BEFORE the answer: the
	// subprotocol the handshake returns is the mode, so it must not promise what failed to open.
	// A client that offers nothing (the three UIs) is answered nothing and stays in line mode.
	protos := []string{terminal.ProtoLine}
	var master, slave *os.File
	if offers(r, terminal.ProtoTTY) {
		cols, rows := side(q, "cols", 80), side(q, "rows", 24)
		if master, slave, err = terminal.OpenPTY(cols, rows); err == nil {
			protos = []string{terminal.ProtoTTY, terminal.ProtoLine}
		}
	}
	// The library's Origin check stays off: handle() has already refused an upgrade another origin's
	// page sent (crosssite.go), and one rule decides, not two that disagree behind a proxy.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, Subprotocols: protos})
	if err != nil || conn.Subprotocol() != terminal.ProtoTTY {
		if master != nil {
			_, _ = master.Close(), slave.Close()
		}
		master, slave = nil, nil
	}
	if err != nil {
		_ = s.terminals.Close(sessionID)
		return nil
	}
	marker, reap := "", []string(nil)
	if master != nil {
		marker = strconv.FormatInt(sessionID, 10)
		reap = terminal.ReapArgv(c.ID, marker)
	}
	s.streams.Add(1)
	defer s.streams.Done()
	s.runTerminal(conn, s.opts.TerminalArgv(c.ID, shell, marker), reap, shell, c.Name, sessionID, master, slave)
	return nil
}

// offers reports whether the upgrade request lists proto among its subprotocols.
func offers(r *http.Request, proto string) bool {
	for _, h := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, p := range strings.Split(h, ",") {
			if strings.EqualFold(strings.TrimSpace(p), proto) {
				return true
			}
		}
	}
	return false
}

// side is one dimension of the client's window from the query: 1..1000, else def.
func side(rawQuery, key string, def uint16) uint16 {
	v, _ := query(rawQuery, key)
	if n := js.ParseNumber(v); n >= 1 && n <= 1000 {
		return uint16(n)
	}
	return def
}

// terminalProbeEvery is how often a session whose shell is not reading its input checks that the
// client is still there (runTerminal).
const terminalProbeEvery = 2 * time.Second

func isUpgrade(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

// runTerminal is the socket's life: the banner as a TEXT frame, shell output as BINARY frames
// (decoding to a string here would corrupt a multi-byte character split across two reads), input to
// the shell, and exactly one close.
//
// Line mode (master nil): three pipes, input through crToNl. Pty mode: slave is the shell's three
// stdio and its controlling terminal, master is read and written here, and closed on every path.
// reap, when not nil, is run once after a session the client dropped (terminal.ReapArgv).
func (s *Server) runTerminal(conn *websocket.Conn, argv, reap []string, shell, containerName string, sessionID int64, master, slave *os.File) {
	conn.SetReadLimit(16 << 20) // Bun's default
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wmu sync.Mutex
	write := func(kind websocket.MessageType, b []byte) bool {
		wmu.Lock()
		defer wmu.Unlock()
		wctx, done := context.WithTimeout(ctx, 10*time.Second)
		defer done()
		return conn.Write(wctx, kind, b) == nil
	}
	var closeOnce sync.Once
	closeWith := func(code websocket.StatusCode, reason string) {
		closeOnce.Do(func() {
			wmu.Lock()
			_ = conn.Close(code, reason)
			wmu.Unlock()
			_ = s.terminals.Close(sessionID)
		})
	}
	s.termMu.Lock()
	s.termSeq++
	tid := s.termSeq
	// The close first, so the client reads 1001; then cancel, because a reader parked in a write to
	// the shell is not in conn.Read to notice the close.
	s.terms[tid] = func() { closeWith(websocket.StatusGoingAway, "server stopping"); cancel() }
	s.termMu.Unlock()
	defer func() {
		s.termMu.Lock()
		delete(s.terms, tid)
		s.termMu.Unlock()
	}()

	cmd := osexec.Command(argv[0], argv[1:]...)
	cmd.Env = exec.EnvList(s.env)
	tty := master != nil
	var (
		stdin  io.WriteCloser
		outs   []io.Reader
		err    error
		banner = " — no TTY: no prompt, no job control, no curses UIs.\r\n"
	)
	if tty {
		defer master.Close()
		banner = ".\r\n"
		outs = []io.Reader{master}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
		// A session of its own with the slave as its controlling terminal — rule 15 says no Setpgid
		// for hooks, and this is the exception a terminal needs: without it the kernel has nobody to
		// send SIGWINCH to on a resize, and nobody to hang up when the leader is killed.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
		err = cmd.Start()
		_ = slave.Close() // the child has its own; this copy would keep the master from reading EOF
	} else {
		var stdout, stderr io.ReadCloser
		if stdin, err = cmd.StdinPipe(); err == nil {
			if stdout, err = cmd.StdoutPipe(); err == nil {
				if stderr, err = cmd.StderrPipe(); err == nil {
					outs = []io.Reader{stdout, stderr}
					err = cmd.Start()
				}
			}
		}
	}
	if err != nil {
		write(websocket.MessageText, []byte("\r\n[pstack] could not start a shell: "+err.Error()+"\r\n"))
		closeWith(websocket.StatusInternalError, "spawn failed")
		return
	}
	write(websocket.MessageText, []byte("[pstack] "+shell+" in "+containerName+banner))
	var pumps sync.WaitGroup
	pump := func(rd io.Reader) {
		defer pumps.Done()
		defer s.recovered("terminal: pump failed", cancel)
		buf := make([]byte, 32<<10)
		for {
			n, rerr := rd.Read(buf)
			if n > 0 {
				if !write(websocket.MessageBinary, append([]byte(nil), buf[:n]...)) {
					return
				}
			}
			if rerr != nil {
				return // a pipe's EOF; a pty's EIO once the last slave descriptor is gone
			}
		}
	}
	pumps.Add(len(outs))
	for _, rd := range outs {
		go pump(rd)
	}
	exited := make(chan int, 1)
	go func() {
		pumps.Wait()
		werr := cmd.Wait()
		code := 0
		if ee, ok := werr.(*osexec.ExitError); ok {
			code = ee.ExitCode()
		} else if werr != nil {
			code = -1
		}
		exited <- code
	}()
	// A shell that reads slower than the client sends parks the reader below in feed, and that is the
	// flow control: the socket is not read, so the client's own writes wait. But a socket that is not
	// read cannot report that the client left, so while one feed has been stuck for a whole interval
	// the socket is written instead — an empty BINARY frame, which is no output at all — and a failed
	// write ends the session.
	// ponytail: a peer that vanished without a FIN or RST (a pulled cable) fails no write until TCP
	// gives up. Upgrade path: a deadline on the backlog, which would also end a live session whose
	// shell is merely slow to read.
	var feeding atomic.Bool
	var fed atomic.Int64
	feed := func(w io.Writer, b []byte) {
		feeding.Store(true)
		_, _ = w.Write(b)
		feeding.Store(false)
		fed.Add(1)
	}
	go func() {
		defer s.recovered("terminal: probe failed", cancel)
		tick := time.NewTicker(terminalProbeEvery)
		defer tick.Stop()
		for last := int64(-1); ; {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			n := fed.Load()
			if feeding.Load() && n == last && !write(websocket.MessageBinary, nil) {
				cancel()
				return
			}
			last = n
		}
	}()
	// The reader runs until the socket ends, whatever a write to the shell returns: after an EOF
	// frame the shell is still running, and a client that then goes away must still cancel it.
	go func() {
		defer s.recovered("terminal: reader failed", cancel)
		for {
			kind, data, rerr := conn.Read(ctx)
			if rerr != nil {
				cancel()
				return
			}
			switch {
			case tty && kind == websocket.MessageText:
				// Control, and only this: a TEXT frame is never typed, so nothing the container
				// prints back (a terminal answerback travels as BINARY) can become one.
				if cols, rows, ok := terminal.ParseResize(data); ok {
					_ = terminal.Resize(master, cols, rows)
				}
			case tty:
				feed(master, data) // verbatim: the pty's line discipline is the real one
			case kind == websocket.MessageBinary && len(data) == 0:
				_ = stdin.Close() // end of input: the shell reads EOF, its output and status still come
			default:
				// Keystrokes go to the shell verbatim, except CR → NL: there is no line discipline
				// (that is what the missing pty WAS), so this one conversion is the whole fix.
				feed(stdin, CrToNl(data))
			}
		}
	}()
	select {
	case code := <-exited:
		write(websocket.MessageText, []byte("\r\n[pstack] shell exited ("+jsonx.NumberString(float64(code))+").\r\n"))
		closeWith(websocket.StatusNormalClosure, "shell exited")
	case <-ctx.Done():
		// The client went away (or the server is stopping): kill the shell.
		_ = cmd.Process.Kill()
		<-exited
		if reap != nil {
			rctx, done := context.WithTimeout(context.Background(), 5*time.Second)
			rc := osexec.CommandContext(rctx, reap[0], reap[1:]...)
			rc.Env = exec.EnvList(s.env)
			_ = rc.Run()
			done()
		}
		closeWith(websocket.StatusNormalClosure, "")
	}
}
