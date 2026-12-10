//go:build linux

// Command egresslab-probe makes one HTTPS request and prints the body: the legacy Cloudflare trace
// with no arguments, or with "--source SOURCE_ID IPV4" one built-in source pinned to the address its
// parent chose. The helper runs it in a lab namespace through setpriv with no groups, no capabilities
// and no_new_privs, which it checks itself first. An entry probe, run in a hop namespace through nsenter,
// starts with "--namespace-fd 3": the worker closes that inherited descriptor before anything else. It
// takes no URL, host, port, proxy or TLS setting.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/agent"
	"github.com/VanChung369/egresslab/services/network-agent/internal/procstatus"
)

func requireProbePrivileges(status string) error {
	if os.Getuid() == 0 || os.Geteuid() == 0 || os.Getgid() == 0 || os.Getegid() == 0 {
		return errors.New("probe must not run as root")
	}

	groups, err := os.Getgroups()
	if err != nil || len(groups) != 0 {
		return errors.New("probe must have no supplementary groups")
	}

	if procstatus.CheckDroppedWorker(status) != nil {
		return errors.New("unexpected probe privileges")
	}

	return nil
}

// inheritedNamespace splits off the hop namespace descriptor an entry probe names, which can only be
// agent.EntryProbeNamespaceFD and is followed by a source request; -1 when none is named.
func inheritedNamespace(args []string) (int, []string, error) {
	if len(args) == 0 || args[0] != agent.EntryProbeNamespaceFlag {
		return -1, args, nil
	}

	if len(args) < 3 || args[1] != strconv.Itoa(agent.EntryProbeNamespaceFD) {
		return -1, nil, errors.New("invalid probe arguments")
	}

	return agent.EntryProbeNamespaceFD, args[2:], nil
}

// closeInheritedNamespace closes fd only once it is a network namespace.
func closeInheritedNamespace(fd int) error {
	if agent.CheckNetNamespaceFD(fd) != nil || syscall.Close(fd) != nil {
		return errors.New("inherited namespace not closed")
	}

	return nil
}

type workerProbeRequest struct {
	legacy      bool
	sourceID    string
	destination netip.Addr
}

// parseWorkerProbeRequest only checks the shape of the arguments; FetchManagedProbeSource applies
// the full source policy.
func parseWorkerProbeRequest(args []string) (workerProbeRequest, error) {
	if len(args) == 0 {
		return workerProbeRequest{legacy: true}, nil
	}

	if len(args) != 3 || args[0] != "--source" {
		return workerProbeRequest{}, errors.New("invalid probe arguments")
	}

	if args[1] != "cloudflare_trace" && args[1] != "ident_me" {
		return workerProbeRequest{}, errors.New("unknown probe source")
	}

	destination, err := netip.ParseAddr(args[2])
	if err != nil || !destination.Is4() || destination.String() != args[2] {
		return workerProbeRequest{}, errors.New("invalid probe destination")
	}

	return workerProbeRequest{sourceID: args[1], destination: destination}, nil
}

// probeFailure reports a source failure as its fixed line; the helper maps these lines to its codes.
func probeFailure(err error) error {
	return errors.New(agent.ManagedProbeFailureLine(err))
}

func run() error {
	fd, args, err := inheritedNamespace(os.Args[1:])
	if err != nil {
		return err
	}

	if fd >= 0 {
		if err := closeInheritedNamespace(fd); err != nil {
			return err
		}
	}

	request, err := parseWorkerProbeRequest(args)
	if err != nil {
		return err
	}

	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return errors.New("cannot inspect probe privileges")
	}

	if err := requireProbePrivileges(string(status)); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var body []byte

	if request.legacy {
		body, err = agent.FetchEgressTrace(ctx, agent.DefaultEgressProbeURL)
	} else {
		body, err = agent.FetchManagedProbeSource(ctx, request.sourceID, request.destination)
	}

	if err != nil {
		return probeFailure(err)
	}

	_, err = os.Stdout.Write(body)

	return err
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
