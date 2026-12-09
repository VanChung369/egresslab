//go:build linux

package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
)

// An entry worker inherits its hop namespace through nsenter and setpriv as its only extra descriptor,
// which egresslab-probe closes before anything else when the flag names it.
const (
	EntryProbeNamespaceFlag = "--namespace-fd"
	EntryProbeNamespaceFD   = 3
)

func entryProbeCommandArgs(setpriv string, uid, gid int, source managedProbeHTTPSource) []string {
	fd := strconv.Itoa(EntryProbeNamespaceFD)
	args := []string{"--net=/proc/self/fd/" + fd, "--", setpriv}

	return append(args, managedProbeWorkerArgs(uid, gid, EntryProbeNamespaceFlag, fd,
		"--source", source.id, source.destination.String())...)
}

// The caller holds the route's lab guard and manager read lock, or the exclusive topology lock.
func newSystemManagedEntryProbeRunner(manager *NetNSLabManager, uid, gid int) (managedMultiProbeRunner, error) {
	if manager == nil || !validManagedProbeCredentials(uid, gid) {
		return nil, ErrManagedProbeUnavailable
	}
	kernel, ok := manager.identity.(kernelNetNSIdentity)
	if !ok {
		return nil, ErrManagedProbeUnavailable
	}
	setpriv, err := findSystemBinary("setpriv")
	if err != nil {
		return nil, err
	}
	if err := verifyProbeBinary(managedProbeBinary); err != nil {
		return nil, err
	}

	return func(ctx context.Context, hop string, source managedProbeHTTPSource) ([]byte, error) {
		if !hopNamePattern.MatchString(hop) {
			return nil, ErrProbeDestination
		}
		if err := source.validate(); err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		want := manager.ids[hop]
		if _, owned := manager.owned[hop]; !owned || !want.valid() {
			return nil, ErrNetNSStateUncertain
		}
		if err := verifyProbeBinary(managedProbeBinary); err != nil {
			return nil, err
		}

		var body []byte
		var workerErr error
		err := withOwnedNamespace(ctx, hop, want, func(file *os.File) error {
			checkToken := func() error {
				token, err := kernel.loopbackAlias(ctx, file)
				if err != nil || token != want.Token {
					return errors.Join(ErrNetNSStateUncertain, err)
				}
				return nil
			}
			if err := checkToken(); err != nil {
				return err
			}
			cmd := exec.CommandContext(ctx, kernel.nsenter, entryProbeCommandArgs(setpriv, uid, gid, source)...)
			cmd.ExtraFiles = []*os.File{file}
			body, workerErr = runManagedProbeCommand(ctx, cmd)
			if err := ctx.Err(); err != nil {
				return err
			}
			return checkToken()
		})
		if err != nil {
			// Preserve a namespace check failure alongside a possible worker failure.
			return nil, errors.Join(err, workerErr)
		}
		return body, workerErr
	}, nil
}
