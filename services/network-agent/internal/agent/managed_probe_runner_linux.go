//go:build linux

package agent

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const managedProbeBinary = "/usr/local/bin/egresslab-probe"

// verifyProbeBinary requires a root-owned, executable regular file without setuid or setgid, in
// directories that root owns and nobody else can write, up to "/".
func verifyProbeBinary(binary string) error {
	if !filepath.IsAbs(binary) {
		return ErrManagedProbeUnavailable
	}

	for path := filepath.Clean(binary); ; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if err != nil {
			return ErrManagedProbeUnavailable
		}

		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != 0 || info.Mode().Perm()&0o022 != 0 {
			return ErrManagedProbeUnavailable
		}

		if path == filepath.Clean(binary) {
			if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 ||
				info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
				return ErrManagedProbeUnavailable
			}
		} else if !info.IsDir() {
			return ErrManagedProbeUnavailable
		}

		if path == "/" {
			return nil
		}
	}
}

type boundedProbeOutput struct{ buf bytes.Buffer }

func (b *boundedProbeOutput) Write(data []byte) (int, error) {
	if len(data) > maxEgressProbeBytes-b.buf.Len() {
		return 0, errors.New("probe output limit exceeded")
	}

	return b.buf.Write(data)
}

// The worker's raw stderr never reaches the helper log.
func managedProbeFailureReason(stderr string) string {
	line := strings.TrimSpace(stderr)

	for reason, known := range managedProbeReasons {
		if line == known.line {
			return reason
		}
	}

	switch line {
	case "probe must not run as root", "probe must have no supplementary groups", "unexpected probe privileges",
		"incomplete probe privilege information":
		return "WORKER_PRIVILEGE_CHECK_FAILED"
	case "cannot inspect probe privileges":
		return "WORKER_STATUS_UNAVAILABLE"
	case "invalid probe arguments", "unknown probe source", "invalid probe destination":
		return "WORKER_INVALID_REQUEST"
	default:
		return "WORKER_EXECUTION_FAILED"
	}
}

func managedProbeWorkerError(stderr string) error {
	return probeSourceFailure(managedProbeFailureReason(stderr), ErrManagedProbeFailed)
}

type managedProbeProcessRunner func(ctx context.Context, namespace string, workerArgs ...string) ([]byte, error)

func managedProbeWorkerArgs(uid, gid int, workerArgs ...string) []string {
	return append([]string{
		"--reuid=" + strconv.Itoa(uid),
		"--regid=" + strconv.Itoa(gid),
		"--clear-groups",
		"--inh-caps=-all",
		"--ambient-caps=-all",
		"--bounding-set=-all",
		"--no-new-privs",
		"--",
		managedProbeBinary,
	}, workerArgs...)
}

func runManagedProbeCommand(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	isolateFromTerminalSignals(cmd)

	// No proxy, TLS, HOME or loader variables are inherited.
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/nonexistent", "LANG=C", "LC_ALL=C"}
	cmd.WaitDelay = time.Second

	var output, stderr boundedProbeOutput
	cmd.Stdout = &output
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, errors.Join(ErrManagedProbeFailed, ctx.Err())
		}
		return nil, managedProbeWorkerError(stderr.buf.String())
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return output.buf.Bytes(), nil
}

func validManagedProbeCredentials(uid, gid int) bool {
	return uid > 0 && gid > 0 && uint64(uid) < uint64(^uint32(0)) && uint64(gid) < uint64(^uint32(0))
}

// newSystemManagedProbeProcessRunner runs the worker as probeUID:probeGID with no supplementary groups,
// no capabilities and no_new_privs. Only the trusted wrappers below choose workerArgs.
func newSystemManagedProbeProcessRunner(uid, gid int) (managedProbeProcessRunner, error) {
	if !validManagedProbeCredentials(uid, gid) {
		return nil, ErrManagedProbeUnavailable
	}

	ipPath, err := findSystemBinary("ip")
	if err != nil {
		return nil, err
	}

	setprivPath, err := findSystemBinary("setpriv")
	if err != nil {
		return nil, err
	}

	if err := verifyProbeBinary(managedProbeBinary); err != nil {
		return nil, err
	}

	return func(ctx context.Context, namespace string, workerArgs ...string) ([]byte, error) {
		if !labNamePattern.MatchString(namespace) {
			return nil, ErrProbeDestination
		}

		if err := ctx.Err(); err != nil {
			return nil, err
		}

		if err := verifyProbeBinary(managedProbeBinary); err != nil {
			return nil, err
		}

		args := []string{"netns", "exec", namespace, setprivPath}
		args = append(args, managedProbeWorkerArgs(uid, gid, workerArgs...)...)
		return runManagedProbeCommand(ctx, exec.CommandContext(ctx, ipPath, args...))
	}, nil
}

// newSystemManagedProbeRunner is the single-source runner, for the fixed trace URL only.
func newSystemManagedProbeRunner(uid, gid int) (egressProbeRunner, error) {
	run, err := newSystemManagedProbeProcessRunner(uid, gid)
	if err != nil {
		return nil, err
	}

	return func(ctx context.Context, namespace, url string) ([]byte, error) {
		if url != DefaultEgressProbeURL {
			return nil, ErrProbeDestination
		}

		return run(ctx, namespace)
	}, nil
}

func newSystemManagedMultiProbeRunner(uid, gid int) (managedMultiProbeRunner, error) {
	run, err := newSystemManagedProbeProcessRunner(uid, gid)
	if err != nil {
		return nil, err
	}

	return func(ctx context.Context, namespace string, source managedProbeHTTPSource) ([]byte, error) {
		if err := source.validate(); err != nil {
			return nil, err
		}

		return run(ctx, namespace, "--source", source.id, source.destination.String())
	}, nil
}

// NewManagedProbeTunnelBackend is the explicit opt-in; NewManagedTunnelBackend stays probe-disabled.
func NewManagedProbeTunnelBackend(
	sealed *SealedLabBackend,
	vault *WireGuardConfigVault,
	probeUID, probeGID int,
) (*ManagedTunnelBackend, error) {
	backend, err := NewManagedTunnelBackend(sealed, vault)
	if err != nil {
		return nil, err
	}

	runner, err := newSystemManagedProbeRunner(probeUID, probeGID)
	if err != nil {
		return nil, err
	}

	backend.vpn.probe = runner

	return backend, nil
}

// identPin comes from trusted local provisioning, never from the controller or an IPC request. The
// single-source runner stays disabled, so a failed multi-source attempt has nothing to fall back to.
func NewManagedMultiProbeTunnelBackend(
	sealed *SealedLabBackend,
	vault *WireGuardConfigVault,
	probeUID, probeGID int,
	identPin netip.Addr,
) (*ManagedTunnelBackend, error) {
	if _, err := managedProbeHTTPSources(identPin); err != nil {
		return nil, err
	}

	backend, err := NewManagedTunnelBackend(sealed, vault)
	if err != nil {
		return nil, err
	}

	runner, err := newSystemManagedMultiProbeRunner(probeUID, probeGID)
	if err != nil {
		return nil, err
	}

	backend.multiProbe = &managedMultiProbeConfig{identPin: identPin, run: runner}

	return backend, nil
}
