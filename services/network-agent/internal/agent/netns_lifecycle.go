package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	netNSCommandTimeout = 5 * time.Second
	netNSCreateTimeout  = 2 * netNSCommandTimeout
	netNSRunDir         = "/run/netns"
)

var labNamePattern = regexp.MustCompile(`^egresslab-lab-[0-9a-f]{16}$`)

var (
	ErrNetNSStateUncertain   = errors.New("lab namespace state is uncertain")
	ErrNetNSBusy             = errors.New("lab namespace is busy")
	ErrNetNSCreateRolledBack = errors.New("lab namespace creation failed and was rolled back")
)

type netNSCommand func(context.Context, ...string) ([]byte, error)

type labNameGenerator func() (string, error)

type netNSExists func(name string) (bool, error)

type NetNSLabManager struct {
	// Write: topology changes. Read: traffic windows, probes and a tunnel's own cleanup, each with its
	// namespace's guard in windows.
	mu sync.RWMutex

	windowMu sync.Mutex
	windows  map[string]struct{} // namespaces with a traffic window open
	cleanups int                 // cleanups waiting for the write lock: no new guard is given meanwhile

	guardTaken func(namespace string) // tests only: lockProbeNamespace found the guard taken

	// Under the read lock: membership of managed tunnels and underlay records, which a cleanup
	// holding only its namespace's guard may retire. Root nftables readbacks and deletions, never
	// held across a probe or a traffic callback. Neither nests with the other.
	managedRecordsMu sync.RWMutex
	rootPolicyMu     sync.Mutex

	run      netNSCommand
	makeName labNameGenerator
	exists   netNSExists
	owned    map[string]struct{}
	markers  *labMarkers // nil only in tests that do not model ownership markers

	identity        netnsIdentifier
	ids             map[string]netnsIdentity // owned namespaces' identities, recorded at creation
	retiring        map[string]netnsIdentity // unlinked or replaced, kept until their death is proven
	retireWait      time.Duration            // how long a deletion polls for that proof
	lockNames       func(context.Context, string) (func(), error)
	createNamed     func(context.Context, string, func(netnsIdentity) error) (netnsIdentity, error)
	listLinks       func(context.Context, string, netnsIdentity) ([]byte, error)
	listMembers     func(context.Context, string, netnsIdentity) (bool, error)
	abortClosingTCP func(context.Context, string, netnsIdentity) error
}

func ipRunner(ipPath string) func(context.Context, ...string) ([]byte, error) {
	return func(ctx context.Context, args ...string) ([]byte, error) {
		cmd := systemCommand(ctx, ipPath, args...)
		isolateFromTerminalSignals(cmd)

		var stderr bytes.Buffer
		cmd.Stderr = &stderr

		started := time.Now()
		output, err := cmd.Output()
		traceStep(ctx, commandStep("ip", args), started, err)
		if err != nil {
			return nil, fmt.Errorf("ip command failed: %w: %s", err, strings.TrimSpace(stderr.String()))
		}

		if stderr.Len() != 0 && ipReadsState(args) {
			return nil, fmt.Errorf("ip reported a diagnostic: %s", strings.TrimSpace(stderr.String()))
		}

		return output, nil
	}
}

// ipReadsState says whether the caller acts on what ip prints: a diagnostic, such as an interrupted dump,
// makes that output untrustworthy.
func ipReadsState(args []string) bool {
	return slices.Contains(args, "-j") || slices.Contains(args, "-json") ||
		(len(args) >= 2 && args[0] == "netns" && args[1] == "pids")
}

func NewNetNSLabManager() (*NetNSLabManager, error) {
	if runtime.GOOS != "linux" {
		return nil, ErrLinuxRequired
	}

	ipPath, err := findSystemBinary("ip")
	if err != nil {
		return nil, err
	}

	run := ipRunner(ipPath)

	markers, err := newLabMarkers(defaultLabMarkerDir)
	if err != nil {
		return nil, err
	}

	identity, err := newKernelNetNSIdentity(ipPath)
	if err != nil {
		return nil, err
	}

	m := newNetNSLabManager(run, generateLabName, namespaceExists, identity)
	m.markers = markers
	m.lockNames = lockNamespaceDirectory
	m.createNamed = identity.create
	m.listLinks = identity.listLinks
	m.listMembers = identity.hasProcesses
	m.abortClosingTCP = identity.abortClosingTCP

	return m, nil
}

func generateLabName() (string, error) {
	var data [8]byte
	if _, err := rand.Read(data[:]); err != nil {
		return "", fmt.Errorf("generate namespace name: %w", err)
	}

	return "egresslab-lab-" + hex.EncodeToString(data[:]), nil
}

func namespaceExists(name string) (bool, error) {
	_, err := os.Lstat(filepath.Join(netNSRunDir, name))
	if err == nil {
		return true, nil
	}

	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}

	return false, err
}

func newNetNSLabManager(run netNSCommand, makeName labNameGenerator, exists netNSExists, identity netnsIdentifier) *NetNSLabManager {
	return &NetNSLabManager{
		run:        run,
		makeName:   makeName,
		exists:     exists,
		owned:      make(map[string]struct{}),
		identity:   identity,
		ids:        make(map[string]netnsIdentity),
		retiring:   make(map[string]netnsIdentity),
		retireWait: 2 * time.Second,
	}
}

func (m *NetNSLabManager) Create(ctx context.Context) (string, error) {
	name, err := m.makeName()
	if err != nil {
		return "", err
	}

	if !labNamePattern.MatchString(name) {
		return "", errors.New("invalid lab namespace name")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.createLocked(ctx, name); err != nil {
		return "", err
	}

	return name, nil
}

// createLocked creates and owns a lab or hop namespace that does not exist yet.
// The caller must hold mu exclusively.
func (m *NetNSLabManager) createLocked(ctx context.Context, name string) error {
	unlock, err := m.lockNameChanges(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	if _, owned := m.owned[name]; owned {
		return errors.New("lab namespace name already registered")
	}

	if _, retiring := m.retiring[name]; retiring {
		return fmt.Errorf("%w: %s is still retiring", ErrNetNSStateUncertain, name)
	}

	exists, err := m.exists(name)
	if err != nil {
		return fmt.Errorf("inspect namespace %s: %w", name, err)
	}

	if exists {
		return fmt.Errorf("lab namespace %s already exists", name)
	}

	// Reserve the marker name before creation. The kernel creator fills in its identity before
	// publishing the network namespace.
	if m.markers != nil {
		if err := m.markers.writeNew(name); err != nil {
			return err
		}
	}

	commandCtx, cancel := context.WithTimeout(ctx, netNSCreateTimeout)
	defer cancel()

	recorded := false
	_, err = m.createNamed(commandCtx, name, func(id netnsIdentity) error {
		if m.markers != nil {
			if err := m.markers.write(name, &id); err != nil {
				return err
			}
		}
		m.ids[name] = id
		m.owned[name] = struct{}{}
		recorded = true
		return nil
	})
	if err == nil {
		return nil
	}

	createErr := fmt.Errorf("create lab namespace %s: %w", name, err)
	if recorded {
		// The publisher has reaped its holder. Resolve a possibly published name against the
		// recorded identity before unlinking, with a fresh deadline even if creation timed out.
		cleanupCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), netNSCommandTimeout)
		defer stop()
		if cleanupErr := m.deleteLocked(cleanupCtx, name); cleanupErr != nil {
			return errors.Join(createErr, fmt.Errorf("%w: roll back %s: %w", ErrNetNSStateUncertain, name, cleanupErr))
		}
		return fmt.Errorf("%w: %w", ErrNetNSCreateRolledBack, createErr)
	}
	if _, owned := m.owned[name]; owned {
		return err
	}

	exists, err = m.exists(name)
	if err != nil {
		return errors.Join(createErr, fmt.Errorf("%w: cannot check whether %s exists: %w", ErrNetNSStateUncertain, name, err))
	}

	if exists {
		return errors.Join(createErr,
			fmt.Errorf("%w: %s exists but is not owned; inspect it before removing it manually", ErrNetNSStateUncertain, name))
	}

	return errors.Join(createErr, m.removeMarker(name))
}

func (m *NetNSLabManager) removeMarker(name string) error {
	if m.markers == nil {
		return nil
	}

	if err := m.markers.remove(name); err != nil {
		return fmt.Errorf("remove ownership marker for %s: %w", name, err)
	}

	return nil
}

// The caller holds manager.mu exclusively. Only production managers need the cross-process lock.
func (m *NetNSLabManager) lockNameChanges(ctx context.Context) (func(), error) {
	if m.lockNames == nil {
		return func() {}, nil
	}
	if m.markers == nil {
		return nil, fmt.Errorf("%w: namespace lock has no marker directory", ErrNetNSStateUncertain)
	}

	return m.lockNames(ctx, m.markers.dir)
}

// Delete settles a namespace already retiring before refusing one this manager does not own.
func (m *NetNSLabManager) Delete(ctx context.Context, name string) error {
	if !labNamePattern.MatchString(name) {
		return errors.New("invalid lab namespace name")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	unlock, err := m.lockNameChanges(commandCtx)
	if err != nil {
		return err
	}
	defer unlock()

	if _, retiring := m.retiring[name]; retiring {
		return m.settleLocked(commandCtx, name)
	}

	if _, owned := m.owned[name]; !owned {
		return errors.New("refusing to delete namespace not created by this manager")
	}

	return m.deleteLocked(commandCtx, name)
}

// The caller must hold manager.mu.
func (m *NetNSLabManager) hasProcessesLocked(ctx context.Context, name string) (bool, error) {
	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	if m.listMembers != nil {
		started := time.Now()
		busy, err := m.listMembers(commandCtx, name, m.ids[name])
		traceStep(commandCtx, "process inventory", started, err)
		return busy, err
	}

	pids, err := m.run(commandCtx, "netns", "pids", name)

	return len(bytes.TrimSpace(pids)) != 0, err
}

// deleteLocked unlinks an owned namespace and waits a little for proof that it died; until then it
// stays retiring. The caller must hold manager.mu exclusively.
func (m *NetNSLabManager) deleteLocked(ctx context.Context, name string) error {
	busy, err := m.hasProcessesLocked(ctx, name)
	if err != nil {
		return m.retireIfGoneLocked(ctx, name, fmt.Errorf("inspect namespace processes: %w", err))
	}

	// A process outside the helper can still join after the inventory.
	if busy {
		return fmt.Errorf("namespace %s has processes; refusing deletion: %w", name, ErrNetNSBusy)
	}

	var socketErr error
	if m.abortClosingTCP != nil {
		if err := m.abortClosingTCP(ctx, name, m.ids[name]); err != nil {
			socketErr = fmt.Errorf("abort closing TCP sockets in %s: %w", name, err)
		}
	}

	// The last check before the name goes: a namespace that replaced ours is never unlinked.
	if err := m.requireSameLocked(ctx, name, true); err != nil {
		return m.retireIfGoneLocked(ctx, name, errors.Join(err, socketErr))
	}

	if _, err := m.run(ctx, "netns", "delete", name); err != nil {
		return m.retireIfGoneLocked(ctx, name, errors.Join(fmt.Errorf("delete lab namespace %s: %w", name, err), socketErr))
	}

	m.retireLocked(name)

	if err := m.awaitSettledLocked(ctx, name); err != nil {
		return errors.Join(err, socketErr)
	}
	return nil
}
