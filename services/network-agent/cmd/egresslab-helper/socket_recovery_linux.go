//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperipc"
)

const (
	socketRecoveryCommand     = "recover-stale-socket"
	socketRecoveryApproval    = "--approve"
	socketRecoveryTimeout     = time.Minute
	socketRecoveryDialTimeout = 2 * time.Second

	// O_PATH on every architecture a release is built for; syscall lacks it on linux/amd64.
	openPathOnly = 0x200000
)

var (
	errHelperSocketListening = errors.New("helper socket is listening")
	errHelperSocketChanged   = errors.New("helper socket changed during recovery")
	errHelperSocketUnsafe    = errors.New("unsafe helper socket; manual review required")
)

// socketRecovery removes the helper socket a killed helper left behind. Every helper holds the
// maintenance lock shared while it serves, so under the exclusive lock none can own the socket.
type socketRecovery struct {
	root, executable, path string
	owner                  uint32
	requireEmpty           func(context.Context) error
	dial                   func(ctx context.Context, path string) (net.Conn, error)
}

func dialHelperSocket(ctx context.Context, path string) (net.Conn, error) {
	dialer := net.Dialer{Timeout: socketRecoveryDialTimeout}
	return dialer.DialContext(ctx, "unix", path)
}

func (r socketRecovery) run(ctx context.Context) (bool, error) {
	lock, err := lockRuntimeInstallationMode(r.root, r.executable, r.owner, true, true)
	if err != nil {
		return false, err
	}
	defer lock.Close()

	return r.recover(ctx)
}

// recover runs under the exclusive maintenance lock. A socket is removed only while nothing
// listens on it, no lab resource remains, and it is still the inode first inspected. The O_PATH
// handle keeps that inode allocated, so a replacement can never reuse its number.
func (r socketRecovery) recover(ctx context.Context) (bool, error) {
	pinned, err := os.OpenFile(r.path, openPathOnly|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer pinned.Close()

	before, err := pinned.Stat()
	if err != nil {
		return false, err
	}
	if err := r.check(before); err != nil {
		return false, err
	}

	if err := r.requireEmpty(ctx); err != nil {
		return false, err
	}

	conn, err := r.dial(ctx, r.path)
	if err == nil {
		_ = conn.Close()
		return false, errHelperSocketListening
	}
	// Only a refused connection shows that nothing listens; a timeout or EACCES shows nothing.
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return false, fmt.Errorf("socket state unconfirmed: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	current, err := os.Lstat(r.path)
	if err != nil {
		return false, err
	}
	if err := r.check(current); err != nil {
		return false, err
	}
	if !os.SameFile(before, current) {
		return false, errHelperSocketChanged
	}

	if err := os.Remove(r.path); err != nil {
		return false, err
	}

	return true, nil
}

func (r socketRecovery) check(info os.FileInfo) error {
	if err := checkDirChain(filepath.Dir(r.path), r.root, r.owner); err != nil {
		return err
	}

	return validateRecoverySocket(info, r.owner)
}

func validateRecoverySocket(info os.FileInfo, owner uint32) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode() != os.ModeSocket|helperSocketMode || stat.Uid != owner || stat.Nlink != 1 {
		return errHelperSocketUnsafe
	}

	return nil
}

func runSocketRecovery() error {
	ctx, cancel := context.WithTimeout(context.Background(), socketRecoveryTimeout)
	defer cancel()

	recovery := socketRecovery{
		root: "/", executable: "/proc/self/exe", path: helperipc.SocketPath, owner: 0,
		requireEmpty: requireNoLabResources, dial: dialHelperSocket,
	}

	removed, err := recovery.run(ctx)
	if err != nil {
		return err
	}

	if removed {
		fmt.Println("Stale helper socket removed.")
	} else {
		fmt.Println("Helper socket already absent.")
	}

	return nil
}

func requireNoLabResources(ctx context.Context) error {
	items, err := scanLabResources(ctx)
	if err != nil {
		return err
	}

	if len(items) != 0 {
		return fmt.Errorf("recovery required: %d lab resources remain; run egresslab-lab-recover", len(items))
	}

	return nil
}
