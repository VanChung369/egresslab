//go:build linux

package dialtrace

import (
	"syscall"
	"unsafe"
)

const clockMonotonic = 1

// Now reads CLOCK_MONOTONIC in nanoseconds, one clock for every process on this kernel outside a
// time namespace (ip netns exec creates none). Zero, a missing stamp, if the call fails.
func Now() int64 {
	var ts syscall.Timespec

	if _, _, errno := syscall.RawSyscall(syscall.SYS_CLOCK_GETTIME, clockMonotonic, uintptr(unsafe.Pointer(&ts)), 0); errno != 0 {
		return 0
	}

	return ts.Nano()
}
