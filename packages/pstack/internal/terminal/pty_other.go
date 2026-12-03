//go:build !linux

package terminal

import (
	"errors"
	"os"
)

// pstack serve runs in a Linux container; anywhere else the terminal stays in line mode.
var errNoPTY = errors.New("no pty on this platform")

func OpenPTY(cols, rows uint16) (master, slave *os.File, err error) { return nil, nil, errNoPTY }

func Resize(master *os.File, cols, rows uint16) error { return errNoPTY }
