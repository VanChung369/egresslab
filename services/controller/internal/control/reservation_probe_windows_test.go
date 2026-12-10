package control

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

// releaseProbeLock unlocks the byte lockReservationFile took: a lock left to Close may be released
// only later, and the next child would find it busy.
func releaseProbeLock(file *os.File) error {
	unlock := syscall.NewLazyDLL(filepath.Join(os.Getenv("SystemRoot"), "System32", "kernel32.dll")).NewProc("UnlockFileEx")

	var overlapped syscall.Overlapped
	if result, _, err := unlock.Call(file.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&overlapped))); result == 0 {
		return fmt.Errorf("UnlockFileEx failed: %v", err)
	}

	return nil
}
