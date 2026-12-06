//go:build linux

package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	nsfsMagic    = 0x6e736673
	nsGetNSType  = 0xb703 // _IO(0xb7, 0x3)
	cloneNewNet  = 0x40000000
	netlinkLimit = time.Second
)

var nsidSeq atomic.Uint32

// kernelNetNSIdentity reads inode and nsid through one handle of /run/netns/NAME and the token through
// iproute2, by name, while that handle stays open; the name must still lead to the handle's namespace
// afterwards. Its netlink socket lives in the helper's own namespace; nothing is opened inside the
// namespace and no handle outlives a call.
type kernelNetNSIdentity struct {
	run netNSCommand
}

func (k kernelNetNSIdentity) mark(ctx context.Context, name string) (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}

	token := "egresslab-" + hex.EncodeToString(raw[:])

	err := withPinnedName(name, func(fd int) error {
		if err := ensureNSID(fd); err != nil {
			return err
		}

		commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
		defer cancel()

		_, err := k.run(commandCtx, "-n", name, "link", "set", "dev", "lo", "alias", token)

		return err
	})

	return token, err
}

func (k kernelNetNSIdentity) identify(ctx context.Context, name string, full bool) (netnsIdentity, error) {
	var id netnsIdentity

	read := func(fd int) error {
		var err error
		if id, err = handleIdentity(fd); err != nil || !full {
			return err
		}

		id.Token, err = k.loopbackAlias(ctx, name)

		return err
	}

	var err error
	if full {
		err = withPinnedName(name, read)
	} else {
		err = withNamespaceHandle(name, read)
	}

	return id, err
}

func handleIdentity(fd int) (netnsIdentity, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return netnsIdentity{}, err
	}

	nsid, err := nsidOfFD(fd)

	return netnsIdentity{Dev: uint64(st.Dev), Ino: uint64(st.Ino), NSID: nsid}, err
}

// withPinnedName runs fn, which acts on name, while a handle keeps the namespace name led to alive, so
// its inode cannot be reused; then name must lead to that inode still.
func withPinnedName(name string, fn func(fd int) error) error {
	return withNamespaceHandle(name, func(fd int) error {
		held, err := inodeOf(fd)
		if err != nil {
			return err
		}

		if err := fn(fd); err != nil {
			return err
		}

		return withNamespaceHandle(name, func(again int) error {
			now, err := inodeOf(again)
			if err == nil && now != held {
				err = fmt.Errorf("%s changed namespace while read", name)
			}

			return err
		})
	})
}

func inodeOf(fd int) ([2]uint64, error) {
	var st syscall.Stat_t
	err := syscall.Fstat(fd, &st)

	return [2]uint64{uint64(st.Dev), uint64(st.Ino)}, err
}

func (k kernelNetNSIdentity) loopbackAlias(ctx context.Context, name string) (string, error) {
	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	output, err := k.run(commandCtx, "-n", name, "-j", "link", "show", "dev", "lo")
	if err != nil {
		return "", err
	}

	var links []struct {
		Name  string `json:"ifname"`
		Alias string `json:"ifalias"`
	}

	if err := requireUniqueKeys(output); err != nil {
		return "", err
	}

	if err := json.Unmarshal(output, &links); err != nil || len(links) != 1 || links[0].Name != "lo" {
		return "", errors.New("unexpected loopback listing")
	}

	return links[0].Alias, nil
}

func (kernelNetNSIdentity) nsidHeld(nsid int32) (bool, error) {
	got, errno, err := nsidRoundTrip(rtmGetNSID, 0, nsidAttr{netnsaNSID, nsid})

	switch {
	case err != nil:
		return false, err
	case errno == int32(syscall.ENOENT):
		return false, nil
	case errno != 0:
		return false, fmt.Errorf("nsid lookup: %w", syscall.Errno(errno))
	case got != nsid:
		return false, fmt.Errorf("nsid lookup answered %d for %d", got, nsid)
	}

	return true, nil
}

// withNamespaceHandle runs fn on a handle of name that is a network namespace's nsfs file, not a link.
// O_NONBLOCK: a FIFO put at the name must not block the open.
func withNamespaceHandle(name string, fn func(fd int) error) error {
	path := filepath.Join(netNSRunDir, name)

	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer syscall.Close(fd)

	var fs syscall.Statfs_t
	if err := syscall.Fstatfs(fd, &fs); err != nil {
		return err
	}

	kind, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), nsGetNSType, 0)
	if uint64(fs.Type) != nsfsMagic || errno != 0 || kind != cloneNewNet {
		return fmt.Errorf("%s is not a network namespace", path)
	}

	return fn(fd)
}

func nsidOfFD(fd int) (int32, error) {
	nsid, errno, err := nsidRoundTrip(rtmGetNSID, 0, nsidAttr{netnsaFD, int32(fd)})
	if err == nil && errno != 0 {
		err = fmt.Errorf("nsid read: %w", syscall.Errno(errno))
	}

	return nsid, err
}

// ensureNSID asks the kernel to pick an nsid unless one is assigned; one assigned meanwhile is as good.
func ensureNSID(fd int) error {
	nsid, err := nsidOfFD(fd)
	if err != nil || nsid >= 0 {
		return err
	}

	return assignNSID(fd)
}

func assignNSID(fd int) error {
	_, errno, err := nsidRoundTrip(rtmNewNSID, nlmFAck, nsidAttr{netnsaFD, int32(fd)}, nsidAttr{netnsaNSID, -1})
	if err == nil && errno != 0 && errno != int32(syscall.EEXIST) {
		err = fmt.Errorf("nsid assignment: %w", syscall.Errno(errno))
	}

	return err
}

// nsidRoundTrip sends one request on a fresh NETLINK_ROUTE socket and reads the kernel's one reply.
func nsidRoundTrip(msgType, flags uint16, attrs ...nsidAttr) (int32, int32, error) {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.NETLINK_ROUTE)
	if err != nil {
		return 0, 0, err
	}
	defer syscall.Close(fd)

	limit := syscall.NsecToTimeval(int64(netlinkLimit))
	kernel := &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}
	seq := nsidSeq.Add(1)

	if err := errors.Join(
		syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &limit),
		syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_SNDTIMEO, &limit),
		syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}),
	); err != nil {
		return 0, 0, err
	}

	if err := syscall.Sendto(fd, nsidRequest(msgType, flags, seq, attrs...), 0, kernel); err != nil {
		return 0, 0, err
	}

	buf := make([]byte, 4096)

	n, _, recvFlags, from, err := syscall.Recvmsg(fd, buf, nil, 0)
	if err != nil {
		return 0, 0, err
	}

	if sender, ok := from.(*syscall.SockaddrNetlink); !ok || sender.Pid != 0 || recvFlags&syscall.MSG_TRUNC != 0 {
		return 0, 0, errors.New("nsid reply not from the kernel or truncated")
	}

	return parseNSIDReply(buf[:n], seq)
}
