//go:build linux

package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
)

// Lock the marker directory itself so all participating helper and recovery processes use the same
// inode without creating another marker. A process crash closes the descriptor and drops the lock.
func lockNamespaceDirectory(ctx context.Context, path string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	fd, err := openNamespaceLockDirectory(path)
	if err != nil {
		return nil, fmt.Errorf("%w: open namespace lock: %w", ErrNetNSStateUncertain, err)
	}

	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = syscall.Close(fd)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: another process is changing namespace ownership", ErrNetNSBusy)
		}

		return nil, fmt.Errorf("%w: take namespace lock: %w", ErrNetNSStateUncertain, err)
	}

	return func() { _ = syscall.Close(fd) }, nil
}

func openNamespaceLockDirectory(path string) (int, error) {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return -1, err
	}

	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return -1, err
	}

	var info syscall.Stat_t
	if err := syscall.Fstat(fd, &info); err != nil {
		_ = syscall.Close(fd)
		return -1, err
	}

	if info.Uid != uint32(os.Geteuid()) || info.Mode&0o022 != 0 {
		_ = syscall.Close(fd)
		return -1, errors.New("unsafe namespace marker directory owner or permissions")
	}

	return fd, nil
}
