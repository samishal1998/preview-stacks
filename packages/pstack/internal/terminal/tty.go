package terminal

// The local terminal of `pstack ssh`, through stty(1) — the precedent is internal/cli's noEcho: a
// terminal binding is a dependency, and stty is on every platform a release is built for. Without
// stty nothing here reports a terminal, and the session is line mode.

import (
	"os"
	osexec "os/exec"
	"strconv"
	"strings"
	"sync"
)

func stty(f *os.File, args ...string) (string, error) {
	c := osexec.Command("stty", args...)
	c.Stdin = f
	c.Env = os.Environ()
	out, err := c.Output()
	return strings.TrimSpace(string(out)), err
}

// ttyState is f's terminal settings in stty's own encoding, or ok=false when f is no terminal.
func ttyState(f *os.File) (saved string, ok bool) {
	if f == nil {
		return "", false
	}
	// A pipe or a file cannot be a terminal, and refusing one costs no subprocess.
	if st, err := f.Stat(); err != nil || st.Mode()&os.ModeCharDevice == 0 {
		return "", false
	}
	saved, err := stty(f, "-g")
	return saved, err == nil && saved != ""
}

// rawMode hands every key to the remote pty unprocessed and returns what puts saved back, once.
func rawMode(f *os.File, saved string) (restore func()) {
	_, _ = stty(f, "raw", "-echo")
	var once sync.Once
	return func() { once.Do(func() { _, _ = stty(f, saved) }) }
}

// sizeOf is f's window.
func sizeOf(f *os.File) (cols, rows uint16, ok bool) {
	out, err := stty(f, "size")
	rc := strings.Fields(out)
	if err != nil || len(rc) != 2 {
		return 0, 0, false
	}
	r, rerr := strconv.ParseUint(rc[0], 10, 16)
	c, cerr := strconv.ParseUint(rc[1], 10, 16)
	return uint16(c), uint16(r), rerr == nil && cerr == nil && r > 0 && c > 0
}
