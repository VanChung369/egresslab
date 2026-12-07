//go:build linux

package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return -1, errors.New("namespace marker directory must be a clean absolute path below /")
	}

	const flags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_CLOEXEC | syscall.O_NOFOLLOW
	fd, err := syscall.Open("/", flags, 0)
	if err != nil {
		return -1, err
	}

	owner := uint32(os.Geteuid())
	if err := checkNamespaceLockDirectory(fd, owner, false); err != nil {
		_ = syscall.Close(fd)
		return -1, err
	}
	components := strings.Split(path[1:], "/")
	for i, component := range components {
		next, err := syscall.Openat(fd, component, flags, 0)
		if errors.Is(err, syscall.ENOENT) {
			if err = syscall.Mkdirat(fd, component, 0o700); err == nil || errors.Is(err, syscall.EEXIST) {
				next, err = syscall.Openat(fd, component, flags, 0)
			}
		}
		_ = syscall.Close(fd)
		if err != nil {
			return -1, fmt.Errorf("open directory component %q: %w", component, err)
		}
		if err := checkNamespaceLockDirectory(next, owner, i == len(components)-1); err != nil {
			_ = syscall.Close(next)
			return -1, fmt.Errorf("directory component %q: %w", component, err)
		}
		fd = next
	}

	return fd, nil
}

func checkNamespaceLockDirectory(fd int, owner uint32, leaf bool) error {
	var info syscall.Stat_t
	if err := syscall.Fstat(fd, &info); err != nil {
		return err
	}

	// In a root-owned sticky ancestor such as /tmp, an unprivileged user cannot replace a
	// child owned by root or the helper. The marker directory itself must be non-writable by others.
	stickyAncestor := !leaf && info.Uid == 0 && info.Mode&syscall.S_ISVTX != 0
	if (info.Uid != owner && (leaf || info.Uid != 0)) || (info.Mode&0o022 != 0 && !stickyAncestor) {
		return errors.New("unsafe namespace marker directory owner or permissions")
	}

	return nil
}
