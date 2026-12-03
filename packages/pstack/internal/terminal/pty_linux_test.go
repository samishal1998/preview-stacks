//go:build linux

package terminal

import (
	"bufio"
	"io"
	"os"
	osexec "os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// openPTY is OpenPTY, or a skip where the sandbox has no /dev/ptmx.
func openPTY(t *testing.T, cols, rows uint16) (master, slave *os.File) {
	t.Helper()
	master, slave, err := OpenPTY(cols, rows)
	if err != nil {
		t.Skip("no pty here: " + err.Error())
	}
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	return master, slave
}

// negative control: drop the TIOCSWINSZ in OpenPTY → the first size is "0 0". Make Resize a no-op →
// the second stays "30 100". Drop TIOCSPTLCK → the slave does not open.
func TestOpenPTY(t *testing.T) {
	master, slave := openPTY(t, 100, 30)
	// The child the server starts, in miniature: the slave as its controlling terminal.
	cmd := osexec.Command("sh", "-c", `test -t 0 && test -t 1 && stty size; read x; stty size`)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = slave.Close()
	lines := make(chan string, 8)
	go func() {
		defer close(lines) // the read ends (EIO) once the last slave descriptor is gone
		sc := bufio.NewScanner(master)
		for sc.Scan() {
			lines <- strings.TrimSpace(sc.Text())
		}
	}()
	next := func() string {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatal("the pty ended early")
			}
			return l
		case <-time.After(10 * time.Second):
			t.Fatal("nothing from the pty")
		}
		return ""
	}
	if got := next(); got != "30 100" {
		t.Fatalf("first size %q, want 30 100 — on a terminal, at the size it was opened with", got)
	}
	if err := Resize(master, 132, 43); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(master, "\n"); err != nil {
		t.Fatal(err)
	}
	for got := next(); got != "43 132"; got = next() { // the echoed newline comes first
		if got != "" {
			t.Fatalf("size after Resize %q, want 43 132", got)
		}
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	select {
	case _, ok := <-lines:
		if ok {
			t.Fatal("output after the last line")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the master read did not end when the child did")
	}
}

// negative control: open master with unix.Open + os.NewFile (a blocking descriptor) → Close does
// not wake the read, and a dropped session whose child keeps the slave open never ends.
func TestClosingThePTYMasterWakesItsReader(t *testing.T) {
	master, _ := openPTY(t, 80, 24) // the slave stays open: no EIO will come
	done := make(chan error, 1)
	go func() {
		_, err := master.Read(make([]byte, 16))
		done <- err
	}()
	time.Sleep(50 * time.Millisecond) // let the read park; either order must end it
	_ = master.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the read returned data")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not wake the read")
	}
}
