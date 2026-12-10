//go:build linux

package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/strictjson"
)

const (
	nsfsMagic    = 0x6e736673
	nsGetNSType  = 0xb703 // _IO(0xb7, 0x3)
	cloneNewNet  = 0x40000000
	netlinkLimit = time.Second
)

var nsidSeq atomic.Uint32

// kernelNetNSIdentity reads inode, nsid and token from the same namespace descriptor. The netlink
// socket used to resolve the NSID lives in the helper's own namespace.
type kernelNetNSIdentity struct {
	ip, nsenter, cat string
}

func newKernelNetNSIdentity(ip string) (kernelNetNSIdentity, error) {
	nsenter, err := findSystemBinary("nsenter")
	if err != nil {
		return kernelNetNSIdentity{}, err
	}

	cat, err := findSystemBinary("cat")
	return kernelNetNSIdentity{ip: ip, nsenter: nsenter, cat: cat}, err
}

// create pins a fresh namespace through a short-lived child before publishing its name. The marker
// records that namespace even if the helper stops immediately after iproute2 attaches the name.
func (k kernelNetNSIdentity) create(ctx context.Context, name string, record func(netnsIdentity) error) (netnsIdentity, error) {
	var id netnsIdentity
	if err := ctx.Err(); err != nil {
		return id, err
	}

	read, write, err := os.Pipe()
	if err != nil {
		return id, err
	}
	defer read.Close()
	defer write.Close()

	// Keep the PID and its namespace alive through the attach, independent of cancellation. The
	// child gets EOF on stdin if the helper exits, and has no input or network work to perform.
	holder := exec.Command(k.cat)
	holder.Stdin = read
	isolateFromTerminalSignals(holder)
	holder.SysProcAttr.Cloneflags = syscall.CLONE_NEWNET
	if err := holder.Start(); err != nil {
		return id, err
	}
	defer func() {
		_ = write.Close()
		_ = holder.Process.Kill()
		_ = holder.Wait()
	}()

	file, err := os.Open(fmt.Sprintf("/proc/%d/ns/net", holder.Process.Pid))
	if err != nil {
		return id, err
	}
	defer file.Close()

	if err := validateNamespaceHandle(file); err != nil {
		return id, err
	}
	if err := ensureNSID(int(file.Fd())); err != nil {
		return id, err
	}
	if id, err = handleIdentity(int(file.Fd())); err != nil {
		return id, err
	}

	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return id, err
	}
	token := "egresslab-" + hex.EncodeToString(raw[:])

	if _, err := k.runIP(ctx, file, "link", "set", "dev", "lo", "alias", token); err != nil {
		return id, err
	}
	if id.Token, err = k.loopbackAlias(ctx, file); err != nil {
		return id, err
	}
	if !id.valid() || id.Token != token {
		return id, errors.New("fresh namespace identity could not be read back")
	}
	if err := record(id); err != nil {
		return id, err
	}

	attachCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(attachCtx, k.ip, "netns", "attach", name, fmt.Sprint(holder.Process.Pid))
	isolateFromTerminalSignals(cmd)
	if output, err := cmd.CombinedOutput(); err != nil {
		return id, fmt.Errorf("publish pinned namespace: %w: %s", err, strings.TrimSpace(string(output)))
	}
	current, err := k.identify(ctx, name, true)
	if err != nil || !current.same(id, true) {
		return id, errors.Join(errors.New("published name does not identify the fresh namespace"), err)
	}

	return id, nil
}

func (k kernelNetNSIdentity) identify(ctx context.Context, name string, full bool) (netnsIdentity, error) {
	var id netnsIdentity

	read := func(file *os.File) error {
		var err error
		if id, err = handleIdentity(int(file.Fd())); err != nil || !full {
			return err
		}

		id.Token, err = k.loopbackAlias(ctx, file)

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

func (k kernelNetNSIdentity) listLinks(ctx context.Context, name string, want netnsIdentity) ([]byte, error) {
	var output []byte
	err := withOwnedNamespace(ctx, name, want, func(file *os.File) error {
		var err error
		output, err = k.runIP(ctx, file, "-details", "-json", "link", "show")
		return err
	})

	return output, err
}

func (kernelNetNSIdentity) hasProcesses(ctx context.Context, name string, want netnsIdentity) (bool, error) {
	var busy bool
	err := withOwnedNamespace(ctx, name, want, func(file *os.File) error {
		pinned, err := file.Stat()
		if err != nil {
			return err
		}

		processes, err := procDirectoryNames("/proc")
		if err != nil {
			return err
		}

		for _, process := range processes {
			if err := ctx.Err(); err != nil {
				return err
			}
			if _, err := strconv.Atoi(process); err != nil {
				continue
			}

			// A thread can enter a network namespace independently of the process leader.
			path := filepath.Join("/proc", process, "task")
			threads, err := procDirectoryNames(path)
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
				continue
			}
			if err != nil {
				return err
			}

			for _, thread := range threads {
				task := filepath.Join(path, thread)
				// Reading other UIDs' namespace links requires ptrace access (CAP_SYS_PTRACE
				// in the relevant user namespace or equivalent procfs access).
				current, err := os.Stat(filepath.Join(task, "ns", "net"))
				if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
					continue
				}
				if errors.Is(err, os.ErrPermission) {
					// procfs can report EACCES when the thread disappears during namespace lookup.
					// A thread still present might belong to this namespace, so preserve the error.
					if _, recheck := os.Stat(task); errors.Is(recheck, os.ErrNotExist) || errors.Is(recheck, syscall.ESRCH) {
						continue
					}
				}
				if err != nil {
					return err
				}
				if os.SameFile(pinned, current) {
					busy = true
					return nil
				}
			}
		}

		return nil
	})

	return busy, err
}

// Read the directory entries without statting them, so one exiting thread does not interrupt
// enumeration of the process's other threads.
func procDirectoryNames(path string) ([]string, error) {
	dir, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()

	return dir.Readdirnames(-1)
}

func withOwnedNamespace(ctx context.Context, name string, want netnsIdentity, use func(*os.File) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	return withPinnedName(name, func(file *os.File) error {
		id, err := handleIdentity(int(file.Fd()))
		if err != nil {
			return err
		}
		if !want.valid() || !want.same(id, false) {
			return fmt.Errorf("%w: %s does not name the recorded namespace", ErrNetNSStateUncertain, name)
		}

		return use(file)
	})
}

func handleIdentity(fd int) (netnsIdentity, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return netnsIdentity{}, err
	}

	nsid, err := nsidOfFD(fd)

	return netnsIdentity{Dev: uint64(st.Dev), Ino: uint64(st.Ino), NSID: nsid}, err
}

// withPinnedName runs fn on the pinned namespace. The name must still lead to it once fn ends.
func withPinnedName(name string, fn func(*os.File) error) error {
	return withNamespaceHandle(name, func(file *os.File) error {
		held, err := inodeOf(int(file.Fd()))
		if err != nil {
			return err
		}

		if err := fn(file); err != nil {
			return err
		}

		return withNamespaceHandle(name, func(again *os.File) error {
			now, err := inodeOf(int(again.Fd()))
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

func (k kernelNetNSIdentity) runIP(ctx context.Context, file *os.File, args ...string) ([]byte, error) {
	return k.runInNamespace(ctx, file, k.ip, args...)
}

func (k kernelNetNSIdentity) runInNamespace(ctx context.Context, file *os.File, command string, args ...string) ([]byte, error) {
	return k.runPinnedCommand(ctx, file, command, false, args...)
}

func (k kernelNetNSIdentity) runPinnedCommand(ctx context.Context, file *os.File, command string, requireQuiet bool, args ...string) ([]byte, error) {
	return k.runPinnedCommandWithInput(ctx, file, command, requireQuiet, nil, args...)
}

func (k kernelNetNSIdentity) runPinnedCommandWithInput(ctx context.Context, file *os.File, command string, requireQuiet bool,
	input io.Reader, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, k.nsenter, append([]string{"--net=/proc/self/fd/3", "--", command}, args...)...)
	cmd.ExtraFiles = []*os.File{file}
	cmd.Stdin = input
	isolateFromTerminalSignals(cmd)

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s in pinned namespace: %w: %s", filepath.Base(command), err, strings.TrimSpace(stderr.String()))
	}
	if requireQuiet && stderr.Len() != 0 {
		return nil, fmt.Errorf("%s reported a diagnostic in pinned namespace: %s", filepath.Base(command), strings.TrimSpace(stderr.String()))
	}

	return output, nil
}

func (k kernelNetNSIdentity) runHopProbeNFT(ctx context.Context, name string, want netnsIdentity, nft, script string, checkOnly bool) error {
	return withOwnedNamespace(ctx, name, want, func(file *os.File) error {
		token, err := k.loopbackAlias(ctx, file)
		if err != nil || token != want.Token {
			return errors.Join(fmt.Errorf("%w: %s does not hold the recorded namespace token", ErrNetNSStateUncertain, name), err)
		}
		args := []string{"-f", "-"}
		if checkOnly {
			args = append([]string{"--check"}, args...)
		}
		_, err = k.runPinnedCommandWithInput(ctx, file, nft, true, strings.NewReader(script), args...)
		return err
	})
}

// Once a lab has no processes, its closed clients may still be retransmitting FINs. If the
// tunnel is gone, their final ACK cannot arrive. Limit cleanup to the IPv4 states seen after
// managed traffic has stopped.
func (k kernelNetNSIdentity) abortClosingTCP(ctx context.Context, name string, want netnsIdentity) error {
	ss, err := findSystemBinary("ss")
	if err != nil {
		return err
	}

	// Leave most of the delete budget for the final identity check and kernel retirement proof.
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	return withOwnedNamespace(ctx, name, want, func(file *os.File) error {
		token, err := k.loopbackAlias(ctx, file)
		if err != nil {
			return err
		}
		if token != want.Token {
			return fmt.Errorf("%w: %s does not hold the recorded namespace token", ErrNetNSStateUncertain, name)
		}
		_, err = k.runInNamespace(ctx, file, ss, "-K4tnH", "state", "fin-wait-1", "state", "last-ack")
		return err
	})
}

func (k kernelNetNSIdentity) loopbackAlias(ctx context.Context, file *os.File) (string, error) {
	output, err := k.runIP(ctx, file, "-j", "link", "show", "dev", "lo")
	if err != nil {
		return "", err
	}

	var links []struct {
		Name  string `json:"ifname"`
		Alias string `json:"ifalias"`
	}

	if err := strictjson.RejectRepeatedKeys(output); err != nil {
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
func withNamespaceHandle(name string, fn func(*os.File) error) error {
	path := filepath.Join(netNSRunDir, name)

	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	if err := validateNamespaceHandle(file); err != nil {
		return err
	}

	return fn(file)
}

func validateNamespaceHandle(file *os.File) error {
	if err := CheckNetNamespaceFD(int(file.Fd())); err != nil {
		return fmt.Errorf("%s: %w", file.Name(), err)
	}

	return nil
}

// CheckNetNamespaceFD reads the descriptor's file system and namespace type, as readlink names a
// handle opened through a bind mount by its path.
func CheckNetNamespaceFD(fd int) error {
	var fs syscall.Statfs_t
	if err := syscall.Fstatfs(fd, &fs); err != nil {
		return err
	}

	kind, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), nsGetNSType, 0)
	if uint64(fs.Type) != nsfsMagic || errno != 0 || kind != cloneNewNet {
		return errors.New("not a network namespace")
	}

	return nil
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

	deadline := time.Now().Add(netlinkLimit)
	kernel := &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}
	seq := nsidSeq.Add(1)

	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return 0, 0, err
	}

	request := nsidRequest(msgType, flags, seq, attrs...)
	if err := netlinkIO(fd, syscall.SO_SNDTIMEO, deadline, func() error {
		return syscall.Sendto(fd, request, 0, kernel)
	}); err != nil {
		return 0, 0, err
	}

	buf := make([]byte, 4096)

	var n, recvFlags int
	var from syscall.Sockaddr
	err = netlinkIO(fd, syscall.SO_RCVTIMEO, deadline, func() error {
		var err error
		n, _, recvFlags, from, err = syscall.Recvmsg(fd, buf, nil, 0)
		return err
	})
	if err != nil {
		return 0, 0, err
	}

	if sender, ok := from.(*syscall.SockaddrNetlink); !ok || sender.Pid != 0 || recvFlags&syscall.MSG_TRUNC != 0 {
		return 0, 0, errors.New("nsid reply not from the kernel or truncated")
	}

	return parseNSIDReply(buf[:n], seq)
}

func netlinkIO(fd, option int, deadline time.Time, call func() error) error {
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return context.DeadlineExceeded
		}
		timeout := syscall.NsecToTimeval(remaining.Nanoseconds())
		if err := syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, option, &timeout); err != nil {
			return err
		}
		if err := call(); !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}
