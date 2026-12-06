package agent

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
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

// routeWG is wg0's state in one namespace.
type routeWG struct {
	fwmark, private, peer, endpoint, keepalive, mtu string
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
	t        *testing.T
	present  map[string]bool
	links    []*routeLink
	next     int
	wg       map[string]*routeWG
	rulesets map[string]map[string]any
	tables   map[string]string // VM-namespace table -> its creation script
	ipv6     *fakeNamespaceIPv6
	named    int // link names handed out

	commands []string // every kernel change attempted, in order
	trace    []string // the changes and the readbacks of guards and links, in order
	calls    int      // every command, readbacks included

	failures []*routeFailure
	lostOn   string // a change reported done that never takes effect
	hopRoute string // the hop namespace's answer for the exit server, instead of via wg0

	armOn      string // after this change, the next armReads link inventories fail
	armReads   int
	armedReads int

	cancelOn    string // a change that, once applied, cancels the request
	cancel      context.CancelFunc
	onInventory func(ns string)
}

func newRouteFixture(t *testing.T) (*ManagedTunnelBackend, *routeKernel) {
	t.Helper()

	k := &routeKernel{
		t: t, present: map[string]bool{routeLab: true, routeOther: true}, next: 30,
		wg: map[string]*routeWG{}, rulesets: map[string]map[string]any{}, tables: map[string]string{},
		ipv6: &fakeNamespaceIPv6{},
	}

	manager := newNetNSLabManager(k.ipv6.wrap(k.runIP), nil, func(name string) (bool, error) {
		return k.present[name], nil
	})
	manager.markers = testMarkers(t, 4242, "s1")

	firewall := newVerifyingLabFirewall(manager, k.nftRun, k.nftList)
	vpn := newVPNEgressLab(manager, firewall, k.runWG, nil, k.linkName, underlayNFT{run: k.rootRun, list: k.rootList})

	sealed := &SealedLabBackend{manager: manager, firewall: firewall, sysctlPath: testSysctlPath,
		kernelCheck: func() error { return nil }}
	sealed.recovery = &LabRecovery{manager: manager, env: recoveryEnv{
		listNamespaces: k.namespaces,
		alive:          func(pid int, start string) bool { return pid == 4242 && start == "s1" },
		listTables:     k.listTables,
	}}

	b := &ManagedTunnelBackend{sealed: sealed, vpn: vpn}
	sealed.routeHeld = b.routeHeld

	for _, lab := range []string{routeLab, routeOther} {
		manager.owned[lab] = struct{}{}

		if err := manager.markers.write(lab); err != nil {
			t.Fatal(err)
		}

		if err := sealed.Seal(context.Background(), lab); err != nil {
			t.Fatal(err)
		}
	}

	k.clearLog()

	return b, k
}

func (k *routeKernel) clearLog() {
	k.commands, k.trace = nil, nil
}

func routeExitConfig(t *testing.T, edits ...[2]string) *ImportedWireGuardConfig {
	t.Helper()

	src := strings.NewReplacer(demoKey(1), demoKey(4), demoKey(2), demoKey(5), "vpn.example.com:51820", routeExit,
		"MTU = 1280\n", "").Replace(demoConfig())
	for _, edit := range edits {
		src = strings.Replace(src, edit[0], edit[1], 1)
	}

	return mustParse(t, src)
}

func (k *routeKernel) connect(b *ManagedTunnelBackend, entry, exit *ImportedWireGuardConfig) error {
	return k.connectWith(context.Background(), b, entry, exit)
}

func (k *routeKernel) connectWith(ctx context.Context, b *ManagedTunnelBackend, entry, exit *ImportedWireGuardConfig) error {
	b.sealed.manager.mu.Lock()
	defer b.sealed.manager.mu.Unlock()

	return b.connectRouteLocked(ctx, routeLab, entry, exit)
}

func (k *routeKernel) ran(fragment string) bool {
	return slices.ContainsFunc(k.commands, func(c string) bool { return strings.Contains(c, fragment) })
}

func (k *routeKernel) failOn(match string, after bool, times int) {
	k.failures = append(k.failures, &routeFailure{match: match, after: after, times: times})
}

// inject records a kernel change and returns the failure planned for it: before it takes effect (skip)
// or after.
func (k *routeKernel) inject(command string) (skip bool, err error) {
	k.commands = append(k.commands, command)
	k.trace = append(k.trace, command)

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
	k.named++

	return fmt.Sprintf("egwg0000e%03d", k.named), nil
}

func (k *routeKernel) listTables(context.Context) ([]string, error) {
	var tables []string
	for table := range k.tables {
		tables = append(tables, table)
	}

	slices.Sort(tables)

	return tables, nil
}

func (k *routeKernel) runWG(_ context.Context, ns string, stdin []byte, args ...string) (string, error) {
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
	}

	return "", errors.New("unexpected WireGuard readback property")
}

func (k *routeKernel) nftRun(_ context.Context, ns, script string, check bool) error {
	if check {
		return nil
	}

	skip, err := k.inject(ns + " nft " + strings.SplitN(script, "\n", 2)[0])
	if skip {
		return err
	}

	switch {
	case strings.Contains(script, "create table"):
		k.rulesets[ns] = sealedRulesetFixture(k.t)

	case strings.Contains(script, "counter accept"):
		p := scriptPermits(k.t, script)
		for _, object := range permitListing(p, 0) {
			k.rulesets[ns] = withObject(k.t, k.rulesets[ns], object)
		}

	default:
		k.t.Fatalf("unexpected nft script in %s: %s", ns, script)
	}

	return err
}

func (k *routeKernel) nftList(_ context.Context, ns string) ([]byte, error) {
	k.calls++
	k.trace = append(k.trace, "read ruleset "+ns)

	ruleset, exists := k.rulesets[ns]
	if !exists || !k.present[ns] {
		return nil, errors.New("no ruleset")
	}

	return encodeRuleset(k.t, ruleset), nil
}

func (k *routeKernel) rootRun(_ context.Context, script string, check bool) error {
	fields := strings.Fields(script)
	if len(fields) < 4 {
		return nil
	}

	// "create table" refuses an existing table, at nft's check already.
	if _, exists := k.tables[fields[3]]; exists && fields[0] == "create" {
		return errors.New("Could not process rule: File exists")
	}

	if check {
		return nil
	}

	skip, err := k.inject(strings.Join(fields[:4], " "))
	if skip {
		return err
	}

	switch fields[0] {
	case "create":
		k.tables[fields[3]] = script
	case "delete":
		delete(k.tables, fields[3])
	}

	return err
}

func (k *routeKernel) rootList(_ context.Context, table string) ([]byte, error) {
	k.calls++
	k.trace = append(k.trace, "read table "+table)

	script, exists := k.tables[table]
	if !exists {
		return nil, errors.New("no such table")
	}

	mark, err := scriptMark(script)
	if err != nil {
		return nil, err
	}

	if strings.HasPrefix(table, exitDropTablePrefix) {
		return []byte(exitDropListing(table, int(mark), "")), nil
	}

	_, rest, _ := strings.Cut(script, "ip daddr ")
	fields := strings.Fields(rest)

	return underlayListingFor(k.t, table, fields[0]+":"+fields[3], mark, "accept"), nil
}

// scriptPermits reads the two permit rules back from their script.
func scriptPermits(t *testing.T, script string) hopPermits {
	lines := strings.Split(script, "\n")

	var mark uint32
	var exit, entry string
	var port uint16

	if _, err := fmt.Sscanf(lines[0], `add rule inet egresslab_lab output oifname "wg0" meta mark 0x%x ip daddr %s udp dport %d counter accept`,
		&mark, &exit, &port); err != nil {
		t.Fatalf("output permit %q: %v", lines[0], err)
	}

	if _, err := fmt.Sscanf(lines[1], `add rule inet egresslab_lab input iifname "wg0" ip saddr %s udp sport %d ip daddr %s accept`,
		&exit, &port, &entry); err != nil {
		t.Fatalf("input permit %q: %v", lines[1], err)
	}

	return hopPermits{mark: mark, exit: netip.MustParseAddrPort(fmt.Sprintf("%s:%d", exit, port)),
		entry: netip.MustParseAddr(entry)}
}
