//go:build !windows

package control

import "os"

// releaseProbeLock: flock is released by the last close of the file, which the caller does next.
func releaseProbeLock(*os.File) error { return nil }
