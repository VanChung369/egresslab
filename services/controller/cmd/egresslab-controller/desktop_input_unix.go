//go:build unix

package main

import (
	"os"
	"syscall"
)

// desktopInput is stdin made pollable when it is the desktop app's pipe, so the IPC server can stop its
// reader. A terminal or a file stays as it is: its flags are shared with other processes.
func desktopInput() *os.File {
	info, err := os.Stdin.Stat()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		return os.Stdin
	}

	if syscall.SetNonblock(syscall.Stdin, true) != nil {
		return os.Stdin
	}

	return os.NewFile(uintptr(syscall.Stdin), "/dev/stdin")
}
