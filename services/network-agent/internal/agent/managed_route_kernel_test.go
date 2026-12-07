package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	routeLab   = vpnTestNS
	routeHop   = "egresslab-hop-00000000000000aa"
	routeDrop  = "egresslab_xd_00000000000000aa"
	routeUL    = "egresslab_ul_00000000000000aa"
	routeOther = "egresslab-lab-00000000000000bb"
	routeExit  = "1.0.0.9:51820"
)

type routeLink struct {
	ns, name, alias string
	index           int
}

// routeWG is wg0's state in one namespace; handshake, when set, is read back instead of a fresh one.
type routeWG struct {
	fwmark, private, peer, endpoint, keepalive, mtu, handshake string
}

// routeFailure makes the next commands containing match fail, after taking effect when after is set.
type routeFailure struct {
	match string
	after bool
	times int
}

// routeKernel models the VM namespace, labs and a hop namespace: namespaces, WireGuard links moving
// between them, each namespace's lab firewall and wg0, the VM namespace's tables, and the ip readbacks.
type routeKernel struct {
	mu sync.Mutex // every entry point holds it, so concurrent tests race only in the backend

	t        *testing.T
	present  map[string]bool
	links    []*routeLink
	next     int
	wg       map[string]*routeWG
	rulesets map[string]map[string]any
	windows  map[string][]byte // a namespace's listing while a probe or traffic window is open
	opened   map[string]int    // windows opened in each namespace
	tables   map[string]string // VM-namespace table -> its creation script
	ipv6     *fakeNamespaceIPv6
	named    int // link names handed out

	commands []string // every kernel change attempted, in order
	trace    []string // the changes and the readbacks of guards and links, in order
	calls    int      // every command, readbacks included

	failures      []*routeFailure
	lostOn        string // a change reported done that never takes effect
	pids          map[string]string
	pidsFail      string    // the namespace whose process inventory fails
	hopRoute      string    // the hop namespace's answer for the exit server, instead of via wg0
	crossed       int       // the hop permit's packet count: the exit's packets through the entry
	handshakeBase time.Time // the synthetic probe clock's reference, when configured by the test

	armOn      string // after this change, the next armReads link inventories fail
	armReads   int
	armedReads int

	cancelOn    string // a change that, once applied, cancels the request
	cancel      context.CancelFunc
	onInventory func(ns string)
	onChange    func(command string) // runs once a change is recorded
	gate        func(args []string)  // runs before an ip command takes mu; set before any goroutine starts
	workers     sync.WaitGroup       // goroutines started by goErr
	ctx         context.Context      // for workers; cancelled once the test ends
	stop        context.CancelFunc
}

// inject records a kernel change and returns the failure planned for it: before it takes effect (skip)
// or after.
func (k *routeKernel) inject(command string) (skip bool, err error) {
	k.commands = append(k.commands, command)
	k.trace = append(k.trace, command)

	if k.onChange != nil {
		k.onChange(command)
	}

	if k.armOn != "" && strings.Contains(command, k.armOn) {
		k.armedReads = k.armReads
	}

	if k.lostOn != "" && strings.Contains(command, k.lostOn) {
		return true, nil
	}

	if k.cancelOn != "" && strings.Contains(command, k.cancelOn) {
		defer k.cancel()
	}

	for _, f := range k.failures {
		if f.times != 0 && strings.Contains(command, f.match) {
			f.times--
			return !f.after, fmt.Errorf("injected failure: %s", f.match)
		}
	}

	return false, nil
}

func (k *routeKernel) linkName() (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	k.named++

	return fmt.Sprintf("egwg0000e%03d", k.named), nil
}

func (k *routeKernel) listTables(context.Context) ([]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	var tables []string
	for table := range k.tables {
		tables = append(tables, table)
	}

	slices.Sort(tables)

	return tables, nil
}

func (k *routeKernel) runWG(_ context.Context, ns string, stdin []byte, args ...string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	k.calls++

	if len(args) == 1 && args[0] == "pubkey" {
		public := map[string]string{demoKey(1): demoKey(3), demoKey(4): demoKey(6)}[string(stdin)]
		if ns != "" || public == "" {
			return "", errors.New("invalid public key derivation")
		}

		return public, nil
	}

	w := k.wg[ns]
	if w == nil || k.find(ns, labWGInterface) == nil {
		return "", errors.New("no wg0")
	}

	if args[0] == "show" {
		return w.show(args[2])
	}

	skip, err := k.inject(ns + " wg " + strings.Join(args[:3], " "))
	if skip {
		return "", err
	}

	switch {
	case args[2] == "fwmark":
		w.fwmark, w.private = args[3], string(stdin)
	case args[2] == "peer" && len(args) > 5 && args[4] == "endpoint":
		w.peer, w.endpoint, w.keepalive = args[3], args[5], "off"
		if i := slices.Index(args, "persistent-keepalive"); i > 0 {
			w.keepalive = args[i+1]
		}
	}

	return "", err
}

func (w *routeWG) show(property string) (string, error) {
	public := map[string]string{demoKey(1): demoKey(3), demoKey(4): demoKey(6)}[w.private]

	switch property {
	case "fwmark":
		return w.fwmark, nil
	case "public-key":
		return public, nil
	case "peers":
		return w.peer, nil
	case "endpoints":
		return w.peer + "\t" + w.endpoint, nil
	case "allowed-ips":
		return w.peer + "\t0.0.0.0/0", nil
	case "persistent-keepalive":
		return w.peer + "\t" + w.keepalive, nil
	case "latest-handshakes":
		if w.handshake != "" {
			return w.handshake, nil
		}

		return fmt.Sprintf("%s\t%d", w.peer, time.Now().Unix()), nil
	}

	return "", errors.New("unexpected WireGuard readback property")
}
