package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	registryNSA   = vpnTestNS
	registryNSB   = "egresslab-lab-00000000000000bb"
	registryLinkA = vpnTestLink    // fwmark 0xabcd
	registryLinkB = "egwg0000beef" // fwmark 0xbeef
)

// registryFixture is one backend over two owned, sealed labs, each with its own kernel model.
// Link names come from names, in order, and "link add" goes to the lab being connected.
type registryFixture struct {
	b       *ManagedTunnelBackend
	kernels map[string]*managedTestKernel

	kernelMu sync.Mutex // the root link inventory reads every kernel model
	tablesMu sync.Mutex // nft commits and lists the root tables atomically
	onIP     func(args []string)

	names      []string
	connecting string
	deriveMTU  bool // connect with a config that names no MTU

	tables      map[string]string // underlay table in the root namespace -> its nft script
	ambiguous   map[string]bool   // tables whose creation commits but reports failure
	stuck       map[string]bool   // tables whose deletion fails
	lateDelete  map[string]bool   // tables whose deletion commits but reports failure
	listings    map[string][]byte // tables changed behind the backend's back -> what nft lists
	extraTables []string          // tables no tunnel of the fixture created
	present     map[string]bool   // lab namespaces still named in /run/netns
}

var registryEndpoint = netip.MustParseAddrPort("198.51.100.7:51820")

func scriptMark(script string) (uint32, error) {
	_, rest, _ := strings.Cut(script, "meta mark ")

	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return 0, errors.New("no mark in the underlay script")
	}

	mark, err := strconv.ParseUint(fields[0], 0, 32)

	return uint32(mark), err
}

func newRegistryFixture(t *testing.T) *registryFixture {
	t.Helper()

	vpn, _ := testVPNLab(true)
	ipv6 := &fakeNamespaceIPv6{}

	f := &registryFixture{
		kernels:    make(map[string]*managedTestKernel),
		tables:     make(map[string]string),
		ambiguous:  make(map[string]bool),
		stuck:      make(map[string]bool),
		lateDelete: make(map[string]bool),
		listings:   make(map[string][]byte),
		present:    make(map[string]bool),
	}

	firewallData := encodeRuleset(t, sealedRulesetFixture(t))

	baseline, err := labRulesetFingerprint(firewallData)
	if err != nil {
		t.Fatal(err)
	}

	vpn.firewall.list = func(context.Context, string) ([]byte, error) { return firewallData, nil }

	for i, ns := range []string{registryNSA, registryNSB} {
		f.kernels[ns] = &managedTestKernel{
			lab:              ns,
			index:            20 + i,
			wgOverrides:      make(map[string]string),
			networkOverrides: make(map[string]string),
			ipv6:             ipv6,
		}

		ipv6.set(ns, ipv6DefaultKey, "1")
		ipv6.set(ns, ipv6LoopbackKey, "1")

		ownForTest(t, vpn.manager, ns)
		vpn.firewall.sealed[ns] = true
		vpn.firewall.baseline[ns] = baseline
		f.present[ns] = true
	}

	vpn.linkName = func() (string, error) {
		if len(f.names) == 0 {
			return "", errors.New("no link name left")
		}

		name := f.names[0]
		f.names = f.names[1:]

		return name, nil
	}

	vpn.rootNFT.run = func(_ context.Context, script string, checkOnly bool) error {
		fields := strings.Fields(script)
		if len(fields) < 4 {
			return errors.New("unexpected nft script")
		}

		table := fields[3]

		f.tablesMu.Lock()
		defer f.tablesMu.Unlock()

		k := f.tableKernel(table)
		if k == nil {
			return errors.New("table of no fixture lab")
		}

		switch {
		case fields[0] == "create":
			if k.failUnderlay {
				return errors.New("nft failed")
			}

			// Only the exact policy for the pinned endpoint, written out here rather than taken from
			// underlayRules: the listing below is derived from it.
			mark, err := scriptMark(script)
			if err != nil {
				return err
			}

			want := "create table inet " + table + "\n" +
				"add chain inet " + table + " output { type filter hook output priority 0; policy accept; }\n" +
				fmt.Sprintf("add rule inet %s output meta mark 0x%08x ip daddr 198.51.100.7 udp dport 51820 accept\n", table, mark) +
				fmt.Sprintf("add rule inet %s output meta mark 0x%08x drop\n", table, mark)

			if script != want {
				t.Fatalf("unexpected underlay script for %s:\n%s", table, script)
			}

			if !checkOnly {
				k.tableCreates++
				f.tables[table] = script

				if f.ambiguous[table] {
					return errors.New("nft timed out after the commit")
				}
			}

		case fields[0] == "delete" && !checkOnly:
			if k.name != "" {
				t.Fatal("underlay removed before the tunnel link")
			}

			if f.stuck[table] {
				return errors.New("nft delete failed")
			}

			if _, exists := f.tables[table]; !exists {
				return errors.New("no such table")
			}

			k.tableRemovals++
			delete(f.tables, table)

			if f.lateDelete[table] {
				return errors.New("nft timed out after the commit")
			}
		}

		return nil
	}

	vpn.rootNFT.list = func(_ context.Context, table string) ([]byte, error) {
		f.tablesMu.Lock()
		script, exists := f.tables[table]
		f.tablesMu.Unlock()

		if !exists {
			return nil, errors.New("no such table")
		}

		if listing, changed := f.listings[table]; changed {
			return listing, nil
		}

		mark, err := scriptMark(script)
		if err != nil {
			return nil, err
		}

		return underlayListingFor(t, table, registryEndpoint.String(), mark, "accept"), nil
	}

	vpn.runWG = func(ctx context.Context, namespace string, stdin []byte, args ...string) (string, error) {
		if namespace == "" {
			return f.kernels[registryNSA].runWG(ctx, namespace, stdin, args...)
		}

		k := f.kernels[namespace]
		if k == nil {
			return "", errors.New("no such namespace")
		}

		return k.runWG(ctx, namespace, stdin, args...)
	}

	vpn.manager.run = ipv6.wrap(f.runIP)
	vpn.manager.markers = testMarkers(t, 4242, "s1")

	sealed := &SealedLabBackend{
		manager:     vpn.manager,
		firewall:    vpn.firewall,
		sysctlPath:  testSysctlPath,
		kernelCheck: func() error { return nil },
	}

	sealed.recovery = &LabRecovery{manager: vpn.manager, env: recoveryEnv{
		listNamespaces: func() ([]string, error) {
			var names []string
			for name, present := range f.present {
				if present {
					names = append(names, name)
				}
			}

			sort.Strings(names)

			return names, nil
		},
		alive: func(pid int, start string) bool { return pid == 4242 && start == "s1" },
		listTables: func(context.Context) ([]string, error) {
			f.tablesMu.Lock()
			defer f.tablesMu.Unlock()

			tables := slices.Clone(f.extraTables)
			for table := range f.tables {
				tables = append(tables, table)
			}

			sort.Strings(tables)

			return tables, nil
		},
	}}

	f.b = &ManagedTunnelBackend{sealed: sealed, vpn: vpn}
	sealed.labHeld = f.b.labHeld

	return f
}

func (f *registryFixture) tableKernel(table string) *managedTestKernel {
	for ns, k := range f.kernels {
		if name, _ := underlayTableName(ns); name == table {
			return k
		}
	}

	return nil
}

func (f *registryFixture) runIP(ctx context.Context, args ...string) ([]byte, error) {
	f.kernelMu.Lock()
	defer f.kernelMu.Unlock()

	if f.onIP != nil {
		f.onIP(args)
	}

	if len(args) >= 2 && args[0] == "-n" {
		k := f.kernels[args[1]]
		if k == nil {
			return nil, errors.New("no such namespace")
		}

		return k.runIP(ctx, args...)
	}

	switch {
	case strings.Join(args, " ") == "-details -json link show":
		links := []managedLink{{Name: "lo", Index: 1, Type: "loopback"}}

		for _, ns := range []string{registryNSA, registryNSB} {
			if link, ok := f.kernels[ns].link(""); ok {
				links = append(links, link)
			}
		}

		return json.Marshal(links)

	case len(args) == 5 && args[0] == "link" && args[1] == "add", underlayReadbackCommand(args):
		return f.kernels[f.connecting].runIP(ctx, args...)
	}

	// Every other root command names a link in the root namespace.
	for _, k := range f.kernels {
		if k.name != "" && k.namespace == "" && slices.Contains(args, k.name) {
			return k.runIP(ctx, args...)
		}
	}

	return nil, errors.New("root command for no known link")
}

func (f *registryFixture) connect(t *testing.T, namespace string, names ...string) error {
	t.Helper()

	f.names = append(f.names, names...)
	f.connecting = namespace

	cfg := vpnTestConfig(t)
	if f.deriveMTU {
		cfg = vpnTestConfig(t, withoutMTU)
	}

	return f.b.connectConfig(context.Background(), namespace, cfg)
}

func (f *registryFixture) connectBoth(t *testing.T) {
	t.Helper()

	if err := f.connect(t, registryNSA, registryLinkA); err != nil {
		t.Fatal(err)
	}

	if err := f.connect(t, registryNSB, registryLinkB); err != nil {
		t.Fatal(err)
	}
}

func (f *registryFixture) requireHealthy(t *testing.T, namespace string) {
	t.Helper()

	k, tunnel := f.kernels[namespace], f.b.tunnels[namespace]

	if tunnel == nil || tunnel.faulted || k.name != labWGInterface || k.namespace != namespace {
		t.Fatalf("tunnel of %s not tracked and in place", namespace)
	}

	if _, exists := f.tables[tunnel.table]; !exists {
		t.Fatalf("underlay of %s removed", namespace)
	}

	if err := f.b.VerifyConfigured(context.Background(), namespace); err != nil {
		t.Fatalf("tunnel of %s: %v", namespace, err)
	}
}

func TestManagedTunnelRegistryHoldsTwoTunnels(t *testing.T) {
	f := newRegistryFixture(t)
	f.connectBoth(t)

	a, b := f.b.tunnels[registryNSA], f.b.tunnels[registryNSB]

	if len(f.b.tunnels) != 2 || a.mark != 0xabcd || b.mark != 0xbeef || a.table == b.table ||
		a.rootName == b.rootName || a.generation == b.generation ||
		f.kernels[registryNSA].fwmark != "0x0000abcd" || f.kernels[registryNSB].fwmark != "0x0000beef" {
		t.Fatalf("the two tunnels share resources: %+v %+v", a, b)
	}

	if f.b.vpn.underlay[registryNSA].mark != a.mark || f.b.vpn.underlay[registryNSB].mark != b.mark {
		t.Fatal("underlay policies not recorded per namespace")
	}

	f.requireHealthy(t, registryNSA)
	f.requireHealthy(t, registryNSB)

	// One tunnel per namespace still: a second connect in either is refused before any change.
	for _, ns := range []string{registryNSA, registryNSB} {
		mutations := f.kernels[ns].mutations

		if err := f.connect(t, ns, registryLinkB); !errors.Is(err, ErrManagedTunnelBusy) || f.kernels[ns].mutations != mutations {
			t.Fatalf("second tunnel in %s: %v", ns, err)
		}
	}
}

func TestManagedTunnelRegistryVerifiesEachAlone(t *testing.T) {
	f := newRegistryFixture(t)
	f.connectBoth(t)

	other := *f.kernels[registryNSB]

	if err := f.b.VerifyConfigured(context.Background(), registryNSA); err != nil {
		t.Fatal(err)
	}

	// A failed verification faults A alone.
	f.kernels[registryNSA].wgReadError = "peers"

	if err := f.b.VerifyConfigured(context.Background(), registryNSA); err == nil || !f.b.tunnels[registryNSA].faulted {
		t.Fatalf("broken tunnel A verified: %v", err)
	}

	k := f.kernels[registryNSB]
	if k.mutations != other.mutations || k.peerCalls != other.peerCalls || k.tableCreates != other.tableCreates ||
		k.tableRemovals != 0 {
		t.Fatal("verifying A changed B")
	}

	f.requireHealthy(t, registryNSB)
}

func TestManagedTunnelRegistryDisconnectsOne(t *testing.T) {
	ctx := context.Background()

	for name, remove := range map[string]func(*ManagedTunnelBackend) error{
		"disconnect": func(b *ManagedTunnelBackend) error { return b.Disconnect(ctx, registryNSA) },
		"cleanup":    func(b *ManagedTunnelBackend) error { return b.CleanupStage(ctx, registryNSA) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newRegistryFixture(t)
			f.connectBoth(t)

			if err := remove(f.b); err != nil {
				t.Fatal(err)
			}

			ka := f.kernels[registryNSA]
			if ka.name != "" || ka.tableRemovals != 1 || f.b.tunnels[registryNSA] != nil || len(f.b.tunnels) != 1 {
				t.Fatal("tunnel A not removed")
			}

			if _, tracked := f.b.vpn.underlay[registryNSA]; tracked {
				t.Fatal("underlay of A still recorded")
			}

			if f.kernels[registryNSB].tableRemovals != 0 {
				t.Fatal("removing A removed B's table")
			}

			f.requireHealthy(t, registryNSB)

			if err := f.b.VerifyConfigured(ctx, registryNSA); !errors.Is(err, ErrNoManagedTunnel) {
				t.Fatalf("removed tunnel A: %v", err)
			}

			// A's namespace takes a new tunnel, with A's mark free again.
			if err := f.connect(t, registryNSA, registryLinkA); err != nil {
				t.Fatal(err)
			}

			f.requireHealthy(t, registryNSB)
		})
	}
}

func TestManagedTunnelRegistryFailedConnectKeepsTheOther(t *testing.T) {
	t.Run("clean rollback", func(t *testing.T) {
		f := newRegistryFixture(t)

		if err := f.connect(t, registryNSA, registryLinkA); err != nil {
			t.Fatal(err)
		}

		kb := f.kernels[registryNSB]
		kb.failRename = true

		if err := f.connect(t, registryNSB, registryLinkB); err == nil {
			t.Fatal("rename failure accepted")
		}

		if f.b.tunnels[registryNSB] != nil || kb.name != "" || kb.tableCreates != 1 || kb.tableRemovals != 1 {
			t.Fatal("tunnel B not rolled back")
		}

		if f.kernels[registryNSA].tableRemovals != 0 {
			t.Fatal("B's rollback removed A's table")
		}

		f.requireHealthy(t, registryNSA)
	})

	t.Run("uncertain failure", func(t *testing.T) {
		f := newRegistryFixture(t)

		if err := f.connect(t, registryNSA, registryLinkA); err != nil {
			t.Fatal(err)
		}

		// "link add" fails ambiguously: B's link stays in the root namespace, without an alias.
		kb := f.kernels[registryNSB]
		kb.failAdd = true

		if err := f.connect(t, registryNSB, registryLinkB); !errors.Is(err, ErrManagedTunnelUncertain) {
			t.Fatalf("unexpected error: %v", err)
		}

		if tunnel := f.b.tunnels[registryNSB]; tunnel == nil || !tunnel.faulted || kb.name == "" || kb.tableRemovals != 0 {
			t.Fatal("uncertain tunnel B forgotten")
		}

		if f.kernels[registryNSA].tableRemovals != 0 {
			t.Fatal("B's failure removed A's table")
		}

		f.requireHealthy(t, registryNSA)

		// A can still be removed; no new tunnel starts while B's link sits in the root namespace.
		if err := f.b.Disconnect(context.Background(), registryNSA); err != nil {
			t.Fatal(err)
		}

		if err := f.connect(t, registryNSA, registryLinkA); !errors.Is(err, ErrRecoveryRequired) {
			t.Fatalf("new tunnel beside a stuck root link: %v", err)
		}
	})
}

func TestManagedTunnelRegistryUniqueMarks(t *testing.T) {
	t.Run("redrawn", func(t *testing.T) {
		f := newRegistryFixture(t)

		if err := f.connect(t, registryNSA, registryLinkA); err != nil {
			t.Fatal(err)
		}

		if err := f.connect(t, registryNSB, registryLinkA, registryLinkB); err != nil {
			t.Fatal(err)
		}

		if f.b.tunnels[registryNSB].mark != 0xbeef || f.kernels[registryNSB].fwmark != "0x0000beef" {
			t.Fatal("tunnel B took A's mark")
		}

		f.requireHealthy(t, registryNSA)
		f.requireHealthy(t, registryNSB)
	})

	t.Run("exhausted", func(t *testing.T) {
		f := newRegistryFixture(t)

		if err := f.connect(t, registryNSA, registryLinkA); err != nil {
			t.Fatal(err)
		}

		names := slices.Repeat([]string{registryLinkA}, managedTunnelNameAttempts)

		if err := f.connect(t, registryNSB, names...); !errors.Is(err, ErrTunnelMarkUnavailable) {
			t.Fatalf("unexpected error: %v", err)
		}

		if kb := f.kernels[registryNSB]; kb.mutations != 0 || kb.tableCreates != 0 || f.b.tunnels[registryNSB] != nil {
			t.Fatal("kernel changed for a tunnel without a free mark")
		}

		f.requireHealthy(t, registryNSA)
	})

	t.Run("held after a failed table removal", func(t *testing.T) {
		f := newRegistryFixture(t)
		ctx := context.Background()

		if err := f.connect(t, registryNSA, registryLinkA); err != nil {
			t.Fatal(err)
		}

		tableA := f.b.tunnels[registryNSA].table
		f.stuck[tableA] = true

		if err := f.b.Disconnect(ctx, registryNSA); err == nil {
			t.Fatal("failed table removal accepted")
		}

		a := f.b.tunnels[registryNSA]
		if a == nil || !a.linkRemoved || !a.faulted || f.kernels[registryNSA].name != "" {
			t.Fatal("tunnel A forgotten after its link went but its table stayed")
		}

		// An unfinished cleanup admits nothing new through the preflight; below, the low-level
		// connect shows the mark stays taken.
		if err := f.b.Preflight(ctx); !errors.Is(err, ErrRecoveryRequired) {
			t.Fatalf("an unfinished cleanup passed the preflight: %v", err)
		}

		if err := f.connect(t, registryNSB, registryLinkA, registryLinkB); err != nil {
			t.Fatal(err)
		}

		if f.b.tunnels[registryNSB].mark != 0xbeef {
			t.Fatal("tunnel B took the mark of A's remaining table")
		}

		delete(f.stuck, tableA)

		if err := f.b.Disconnect(ctx, registryNSA); err != nil || f.b.tunnels[registryNSA] != nil {
			t.Fatalf("retried removal: %v", err)
		}

		if err := f.connect(t, registryNSA, registryLinkA); err != nil {
			t.Fatal(err)
		}

		f.requireHealthy(t, registryNSA)
		f.requireHealthy(t, registryNSB)
	})
}

// The table inventory, not the delete command's report, decides whether an underlay table is gone, as on
// the route path: a delete that commits and then fails, or a table already gone at a retry, is removed.
func TestManagedTunnelUnderlayRemovalReadsTheInventory(t *testing.T) {
	ctx := context.Background()

	t.Run("committed, then failed", func(t *testing.T) {
		f := newRegistryFixture(t)

		if err := f.connect(t, registryNSA, registryLinkA); err != nil {
			t.Fatal(err)
		}

		f.lateDelete[f.b.tunnels[registryNSA].table] = true

		if err := f.b.Disconnect(ctx, registryNSA); err != nil || f.b.tunnels[registryNSA] != nil {
			t.Fatalf("a removed table left the tunnel tracked: %v", err)
		}

		if err := f.b.Preflight(ctx); err != nil {
			t.Fatalf("preflight after the removal: %v", err)
		}

		if err := f.connect(t, registryNSA, registryLinkA); err != nil {
			t.Fatal(err)
		}

		f.requireHealthy(t, registryNSA)
	})

	t.Run("gone before the retry", func(t *testing.T) {
		f := newRegistryFixture(t)

		if err := f.connect(t, registryNSA, registryLinkA); err != nil {
			t.Fatal(err)
		}

		tableA := f.b.tunnels[registryNSA].table
		f.stuck[tableA] = true

		if err := f.b.Disconnect(ctx, registryNSA); err == nil {
			t.Fatal("failed table removal accepted")
		}

		delete(f.stuck, tableA)
		delete(f.tables, tableA)

		if err := f.b.Disconnect(ctx, registryNSA); err != nil || f.b.tunnels[registryNSA] != nil ||
			f.kernels[registryNSA].tableRemovals != 0 {
			t.Fatalf("retry over a table already gone: %v", err)
		}

		if err := f.b.Preflight(ctx); err != nil {
			t.Fatalf("preflight after the retry: %v", err)
		}
	})
}

// A lab whose tunnel is still tracked, here with its link gone and its underlay table left, is not
// deleted: the table would lose its owner.
func TestSealedDeleteRefusesATrackedTunnel(t *testing.T) {
	ctx := context.Background()
	f := newRegistryFixture(t)

	if err := f.connect(t, registryNSA, registryLinkA); err != nil {
		t.Fatal(err)
	}

	f.stuck[f.b.tunnels[registryNSA].table] = true

	if err := f.b.Disconnect(ctx, registryNSA); err == nil || !f.b.tunnels[registryNSA].linkRemoved {
		t.Fatalf("fixture did not leave the tunnel tracked without its link: %v", err)
	}

	var commands []string
	f.onIP = func(args []string) { commands = append(commands, strings.Join(args, " ")) }

	if err := f.b.sealed.Delete(ctx, registryNSA); err == nil || !strings.Contains(err.Error(), "still has a tunnel") ||
		len(commands) != 0 {
		t.Fatalf("lab deleted under its tracked tunnel: %v, commands %q", err, commands)
	}

	if f.b.tunnels[registryNSA] == nil {
		t.Fatal("tracked tunnel forgotten")
	}
}

func TestManagedTunnelRegistryRechecksOtherTables(t *testing.T) {
	t.Run("an unconfirmed install", func(t *testing.T) {
		f := newRegistryFixture(t)
		f.kernels[registryNSA].failUnderlay = true

		if err := f.connect(t, registryNSA, registryLinkA); !errors.Is(err, ErrManagedTunnelUncertain) {
			t.Fatalf("unexpected error: %v", err)
		}

		if _, confirmed := f.b.vpn.underlay[registryNSA]; confirmed || f.b.tunnels[registryNSA] == nil {
			t.Fatal("unconfirmed install not tracked as such")
		}

		if err := f.connect(t, registryNSB, registryLinkB); !errors.Is(err, ErrRecoveryRequired) {
			t.Fatalf("new tunnel beside an unconfirmed install: %v", err)
		}

		if kb := f.kernels[registryNSB]; kb.mutations != 0 || kb.tableCreates != 0 || f.b.tunnels[registryNSB] != nil {
			t.Fatal("kernel changed beside an unconfirmed install")
		}
	})

	t.Run("a changed table", func(t *testing.T) {
		f := newRegistryFixture(t)

		if err := f.connect(t, registryNSA, registryLinkA); err != nil {
			t.Fatal(err)
		}

		// Replaced under the same name, now also dropping the mark B would draw.
		tableA := f.b.tunnels[registryNSA].table
		changed := underlayListingFor(t, tableA, registryEndpoint.String(), 0xabcd, "accept",
			`{"rule": {"family": "inet", "table": "`+tableA+`", "chain": "output", "handle": 4, "expr": [
			  {"match": {"op": "==", "left": {"meta": {"key": "mark"}}, "right": 48879}}, {"drop": null}]}}`)

		f.listings[tableA] = changed

		// The preflight reads A's table back, not only its name.
		if err := f.b.Preflight(context.Background()); !errors.Is(err, ErrRecoveryRequired) {
			t.Fatalf("a changed table passed the preflight: %v", err)
		}

		// Changed only once B's connect is past the endpoint lookup: at the peer key derivation.
		delete(f.listings, tableA)

		derive := f.b.vpn.runWG
		f.b.vpn.runWG = func(ctx context.Context, namespace string, stdin []byte, args ...string) (string, error) {
			if f.connecting == registryNSB && len(args) == 1 && args[0] == "pubkey" {
				f.listings[tableA] = changed
			}

			return derive(ctx, namespace, stdin, args...)
		}

		if err := f.connect(t, registryNSB, registryLinkB); !errors.Is(err, ErrRecoveryRequired) {
			t.Fatalf("new tunnel beside a changed table: %v", err)
		}

		if _, changedDuring := f.listings[tableA]; !changedDuring {
			t.Fatal("the table was not changed during the connect")
		}

		if kb := f.kernels[registryNSB]; kb.mutations != 0 || kb.tableCreates != 0 || f.b.tunnels[registryNSB] != nil {
			t.Fatal("kernel changed beside a changed table")
		}

		if f.b.tunnels[registryNSA].faulted {
			t.Fatal("B's connect faulted A; A's own verification does that")
		}

		if err := f.b.VerifyConfigured(context.Background(), registryNSA); err == nil {
			t.Fatal("A verified with a changed table")
		}
	})
}

func TestManagedTunnelRegistryTrafficWindowBindsItsLab(t *testing.T) {
	f := newRegistryFixture(t)

	if err := f.connect(t, registryNSA, registryLinkA); err != nil {
		t.Fatal(err)
	}

	a := f.b.tunnels[registryNSA]
	a.expectedIPv4 = netip.MustParseAddr("203.0.113.9")

	mutations := f.kernels[registryNSA].mutations + f.kernels[registryNSB].mutations

	err := f.b.WithTrafficWindow(context.Background(), registryNSB, a.generation, a.expectedIPv4, 1000,
		time.Now().Add(time.Minute), func(context.Context) error {
			t.Fatal("a window opened for the wrong lab")
			return nil
		})

	if !errors.Is(err, ErrManagedTunnelUncertain) ||
		f.kernels[registryNSA].mutations+f.kernels[registryNSB].mutations != mutations {
		t.Fatalf("window for B's lab with A's tunnel: %v", err)
	}

	f.requireHealthy(t, registryNSA)
}

func TestUnderlayRefusesSharedMarkOrTable(t *testing.T) {
	ctx := context.Background()

	tableA, _ := underlayTableName(registryNSA)
	tableB, _ := underlayTableName(registryNSB)
	endpoint := netip.MustParseAddrPort("198.51.100.7:51820")

	for name, tunnel := range map[string]underlayTunnel{
		"shared mark":  {table: tableB, mark: 0xabcd, endpoint: endpoint},
		"shared table": {table: tableA, mark: 0xbeef, endpoint: endpoint},
	} {
		t.Run(name, func(t *testing.T) {
			lab, rec := testVPNLab(true)
			lab.underlay[registryNSA] = underlayTunnel{table: tableA, mark: 0xabcd, endpoint: endpoint}

			if err := lab.installUnderlayLocked(ctx, registryNSB, tunnel); err == nil || len(rec.root) != 0 {
				t.Fatalf("second policy installed: %v", err)
			}

			if _, tracked := lab.underlay[registryNSB]; tracked {
				t.Fatal("refused policy tracked")
			}
		})
	}
}

func TestManagedTunnelPreflightKnowsItsTables(t *testing.T) {
	ctx := context.Background()

	requireBlocked := func(t *testing.T, f *registryFixture, want string) {
		t.Helper()

		if err := f.b.Preflight(ctx); !errors.Is(err, ErrRecoveryRequired) || !strings.Contains(err.Error(), want) {
			t.Fatalf("got %v, want recovery required naming %q", err, want)
		}
	}

	tableA, _ := underlayTableName(registryNSA)
	tableB, _ := underlayTableName(registryNSB)

	t.Run("tracked tunnels pass", func(t *testing.T) {
		f := newRegistryFixture(t)

		if err := f.b.Preflight(ctx); err != nil {
			t.Fatal(err)
		}

		f.connectBoth(t)

		if err := f.b.Preflight(ctx); err != nil {
			t.Fatalf("own underlay tables blocked: %v", err)
		}

		// The sealed backend's own gate still counts them.
		if err := f.b.sealed.Preflight(ctx); !errors.Is(err, ErrRecoveryRequired) {
			t.Fatalf("sealed gate: %v", err)
		}
	})

	t.Run("table without a tracked owner", func(t *testing.T) {
		f := newRegistryFixture(t)

		if err := f.connect(t, registryNSA, registryLinkA); err != nil {
			t.Fatal(err)
		}

		f.extraTables = []string{"egresslab_ul_00000000000000cc"}
		requireBlocked(t, f, "egresslab_ul_00000000000000cc")
	})

	t.Run("table of an untracked namespace", func(t *testing.T) {
		f := newRegistryFixture(t)
		f.extraTables = []string{tableB}
		requireBlocked(t, f, tableB)
	})

	t.Run("tracked but unconfirmed table", func(t *testing.T) {
		f := newRegistryFixture(t)

		if err := f.connect(t, registryNSA, registryLinkA); err != nil {
			t.Fatal(err)
		}

		f.ambiguous[tableB] = true

		if err := f.connect(t, registryNSB, registryLinkB); !errors.Is(err, ErrManagedTunnelUncertain) {
			t.Fatalf("unexpected error: %v", err)
		}

		if _, exists := f.tables[tableB]; !exists || f.b.tunnels[registryNSB] == nil {
			t.Fatal("fixture did not leave B's table behind")
		}

		requireBlocked(t, f, tableB)
	})

	t.Run("namespace gone", func(t *testing.T) {
		f := newRegistryFixture(t)

		if err := f.connect(t, registryNSA, registryLinkA); err != nil {
			t.Fatal(err)
		}

		f.present[registryNSA] = false
		requireBlocked(t, f, tableA+" ("+LabStateOrphanTable+")")
	})

	t.Run("connect stage beside a tracked tunnel", func(t *testing.T) {
		// The keys and addresses the kernel model reads back.
		path := filepath.Join(t.TempDir(), "vpn.conf")
		config := strings.Replace(demoConfig(), "vpn.example.com:51820", "198.51.100.7:51820", 1)

		if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}

		vault := NewWireGuardConfigVault()
		defer vault.Close()

		stage, err := vault.StageFile(vaultProfileB, path)
		if err != nil {
			t.Fatal(err)
		}

		f := newRegistryFixture(t)
		f.b.vault = vault

		if err := f.connect(t, registryNSA, registryLinkA); err != nil {
			t.Fatal(err)
		}

		f.names = []string{registryLinkB}
		f.connecting = registryNSB

		if err := f.b.ConnectStage(ctx, vaultProfileB, registryNSB, stage.StageID); err != nil {
			t.Fatal(err)
		}

		f.requireHealthy(t, registryNSA)
		f.requireHealthy(t, registryNSB)
	})
}
