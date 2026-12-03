//go:build linux

package terminal

import (
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// OpenPTY opens a pty pair sized cols×rows. The caller gives slave to the child as all three of its
// stdio (with Setsid and Setctty, or neither a resize nor a hangup reaches it), closes its own copy
// after Start, and closes master when the session ends.
//
// Every ioctl goes through SyscallConn: File.Fd would switch master to blocking, and a blocked Read
// could then not be woken by Close.
func OpenPTY(cols, rows uint16) (master, slave *os.File, err error) {
	master, err = os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	n := 0
	if err = control(master, func(fd int) (err error) {
		if n, err = unix.IoctlGetInt(fd, unix.TIOCGPTN); err != nil {
			return err
		}
		if err = unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
			return err
		}
		return unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Col: cols, Row: rows})
	}); err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	// unix.Open, not os.OpenFile: the child inherits this description and must find it blocking.
	name := "/dev/pts/" + strconv.Itoa(n)
	fd, err := unix.Open(name, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	return master, os.NewFile(uintptr(fd), name), nil
}

// Resize tells the pty its window changed; the kernel then signals the foreground process group.
// Safe against a concurrent Close.
func Resize(master *os.File, cols, rows uint16) error {
	return control(master, func(fd int) error {
		return unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Col: cols, Row: rows})
	})
}

func control(f *os.File, fn func(fd int) error) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var ferr error
	if err := rc.Control(func(fd uintptr) { ferr = fn(int(fd)) }); err != nil {
		return err
	}
	return ferr
}
