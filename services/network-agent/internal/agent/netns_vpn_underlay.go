package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"strconv"
	"strings"
)

// The encrypted WireGuard UDP socket stays in the namespace where the interface was created (the VM's
// root namespace) after wg0 moves into the lab, out of the lab firewall's sight. So each tunnel gets a
// root table: packets carrying its fwmark may only go to the configured IPv4 endpoint and port. Its
// base chain's policy is accept, so the VM's own unmarked traffic is unaffected.
const underlayTablePrefix = "egresslab_ul_"

type nftRootRunner func(ctx context.Context, script string, checkOnly bool) error

type nftRootLister func(ctx context.Context, table string) ([]byte, error)

type underlayNFT struct {
	run  nftRootRunner
	list nftRootLister
}

func newSystemUnderlayNFT() (underlayNFT, error) {
	nftPath, err := findSystemBinary("nft")
	if err != nil {
		return underlayNFT{}, err
	}

	run := func(ctx context.Context, script string, checkOnly bool) error {
		args := []string{"-f", "-"}
		if checkOnly {
			args = append([]string{"--check"}, args...)
		}

		cmd := exec.CommandContext(ctx, nftPath, args...)
		isolateFromTerminalSignals(cmd)
		cmd.Stdin = strings.NewReader(script)

		output, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("nft in the VM namespace: %w: %s", err, strings.TrimSpace(string(output)))
		}

		return nil
	}

	list := func(ctx context.Context, table string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, nftPath, "-j", "list", "table", "inet", table)
		isolateFromTerminalSignals(cmd)

		var stderr bytes.Buffer
		cmd.Stderr = &stderr

		output, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("nft list %s: %w: %s", table, err, strings.TrimSpace(stderr.String()))
		}

		return output, nil
	}

	return underlayNFT{run: run, list: list}, nil
}

func underlayTableName(namespace string) (string, error) {
	if !labNamePattern.MatchString(namespace) {
		return "", errors.New("invalid lab namespace name")
	}

	return underlayTablePrefix + strings.TrimPrefix(namespace, labNamespacePrefix), nil
}

// tunnelTableName names the underlay table of the tunnel in namespace: a single-hop tunnel's in its lab,
// or a route's entry in its hop namespace, which shares its lab's hex.
func tunnelTableName(namespace string) (string, error) {
	if lab, isHop := labOfHop(namespace); isHop {
		return underlayTableName(lab)
	}

	return underlayTableName(namespace)
}

// tunnelMark derives the fwmark from the random tunnel link name (egwg + 8 hex digits).
func tunnelMark(link string) (uint32, error) {
	if !tunnelLinkPattern.MatchString(link) {
		return 0, errors.New("invalid tunnel link name")
	}

	mark, err := strconv.ParseUint(strings.TrimPrefix(link, "egwg"), 16, 32)
	if err != nil || mark == 0 {
		return 0, errors.New("tunnel link name does not yield a usable fwmark")
	}

	return uint32(mark), nil
}

func underlayRules(table string, mark uint32, endpoint netip.AddrPort) (string, error) {
	if !strings.HasPrefix(table, underlayTablePrefix) || mark == 0 || !endpoint.Addr().Is4() || endpoint.Port() == 0 {
		return "", errors.New("invalid underlay policy parameters")
	}

	return fmt.Sprintf(`create table inet %[1]s
add chain inet %[1]s output { type filter hook output priority 0; policy accept; }
add rule inet %[1]s output meta mark 0x%08[2]x ip daddr %[3]s udp dport %[4]d accept
add rule inet %[1]s output meta mark 0x%08[2]x drop
`, table, mark, endpoint.Addr(), endpoint.Port()), nil
}

func (u underlayNFT) apply(ctx context.Context, script string) error {
	for _, checkOnly := range []bool{true, false} {
		commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
		err := u.run(commandCtx, script, checkOnly)
		cancel()

		if err != nil {
			return fmt.Errorf("apply underlay policy (check=%t): %w", checkOnly, err)
		}
	}

	return nil
}

type underlayTunnel struct {
	table         string
	mark          uint32
	endpoint      netip.AddrPort
	link          string
	linkAlias     string
	linkUncertain bool
}

// verifyUnderlayRuleset checks `nft -j list table inet <table>` output against the policy.
func verifyUnderlayRuleset(data []byte, want underlayTunnel) error {
	rules, err := rootTableRules(data, want.table)
	if err != nil {
		return err
	}

	if len(rules) != 2 {
		return fmt.Errorf("underlay table %s must hold one chain with two rules", want.table)
	}

	mark := strconv.FormatUint(uint64(want.mark), 10)

	allow, verdict := ruleMatches(rules[0])

	// Implicit dependencies nft may list for inet tables; they may only restate udp over IPv4.
	if value, exists := allow["meta:l4proto"]; exists && value != `"udp"` && value != "17" {
		return errors.New("unexpected underlay transport protocol")
	}

	if value, exists := allow["meta:nfproto"]; exists && value != `"ipv4"` && value != "2" {
		return errors.New("unexpected underlay address family")
	}

	delete(allow, "meta:l4proto")
	delete(allow, "meta:nfproto")

	if verdict != "accept" || len(allow) != 3 || allow["meta:mark"] != mark ||
		allow["payload:ip.daddr"] != jsonText(want.endpoint.Addr().String()) ||
		allow["payload:udp.dport"] != strconv.Itoa(int(want.endpoint.Port())) {
		return errors.New("underlay allow rule does not match the tunnel endpoint")
	}

	deny, verdict := ruleMatches(rules[1])
	if verdict != "drop" || len(deny) != 1 || deny["meta:mark"] != mark {
		return errors.New("underlay drop rule does not match the tunnel mark")
	}

	return nil
}

// Two tunnels sharing a mark would each be dropped by the other's table.
// The caller must hold manager.mu.
func (l *VPNEgressLab) markOwnerLocked(mark uint32) (string, bool) {
	for name, tunnel := range l.underlay {
		if tunnel.mark == mark {
			return name, true
		}
	}

	return "", false
}

// installUnderlayLocked creates the per-tunnel root-namespace policy before any tunnel exists.
func (l *VPNEgressLab) installUnderlayLocked(ctx context.Context, name string, tunnel underlayTunnel) error {
	if _, exists := l.underlay[name]; exists {
		return fmt.Errorf("namespace %s already has an underlay policy", name)
	}

	if owner, taken := l.markOwnerLocked(tunnel.mark); taken {
		return fmt.Errorf("fwmark 0x%x already confines the tunnel of namespace %s", tunnel.mark, owner)
	}

	for owner, existing := range l.underlay {
		if existing.table == tunnel.table {
			return fmt.Errorf("underlay table %s already belongs to namespace %s", tunnel.table, owner)
		}
	}

	script, err := underlayRules(tunnel.table, tunnel.mark, tunnel.endpoint)
	if err != nil {
		return err
	}

	if err := l.rootNFT.apply(ctx, script); err != nil {
		return err
	}

	l.underlay[name] = tunnel

	return nil
}

func (l *VPNEgressLab) VerifyUnderlay(ctx context.Context, name string) error {
	if !labNamePattern.MatchString(name) {
		return errors.New("invalid lab namespace name")
	}

	l.manager.mu.Lock()
	defer l.manager.mu.Unlock()

	return l.verifyUnderlayLocked(ctx, name)
}

// The caller must hold manager.mu.
func (l *VPNEgressLab) verifyUnderlayLocked(ctx context.Context, name string) error {
	if err := l.verifyUnderlayTableLocked(ctx, name); err != nil {
		return err
	}

	tunnel, exists := l.trackedUnderlay(name)
	if !exists {
		return ErrManagedTunnelUncertain
	}

	return l.requireTunnelMarkLocked(ctx, name, tunnel.mark)
}

// requireTunnelMarkLocked reads back the fwmark of wg0 in namespace. The caller must hold manager.mu.
func (l *VPNEgressLab) requireTunnelMarkLocked(ctx context.Context, namespace string, expected uint32) error {
	output, err := l.runWG(ctx, namespace, nil, "show", labWGInterface, "fwmark")
	if err != nil {
		return fmt.Errorf("read back tunnel fwmark: %w", err)
	}

	mark, err := strconv.ParseUint(strings.TrimSpace(output), 0, 32)
	if err != nil || uint32(mark) != expected {
		return fmt.Errorf("tunnel fwmark is %q, expected 0x%x", strings.TrimSpace(output), expected)
	}

	return nil
}

// verifyUnderlayTableLocked does not read the tunnel's own fwmark.
// The caller must hold manager.mu.
func (l *VPNEgressLab) verifyUnderlayTableLocked(ctx context.Context, name string) error {
	tunnel, ok := l.trackedUnderlay(name)
	if !ok {
		return fmt.Errorf("namespace %s has no underlay policy", name)
	}

	return l.verifyUnderlayRulesLocked(ctx, tunnel)
}

// The caller must hold manager.mu.
func (l *VPNEgressLab) verifyUnderlayRulesLocked(ctx context.Context, tunnel underlayTunnel) error {
	// Not during another namespace's deletion of its root table.
	l.manager.rootPolicyMu.Lock()
	defer l.manager.rootPolicyMu.Unlock()

	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	data, err := l.rootNFT.list(commandCtx, tunnel.table)
	if err != nil {
		return fmt.Errorf("read back underlay policy: %w", err)
	}

	return verifyUnderlayRuleset(data, tunnel)
}

// Disconnect removes the tunnel link first (no more encrypted packets), then its underlay table.
// If the link cannot be removed, the table is kept so marked traffic stays restricted.
func (l *VPNEgressLab) Disconnect(ctx context.Context, name string) error {
	if !labNamePattern.MatchString(name) {
		return errors.New("invalid lab namespace name")
	}

	l.manager.mu.Lock()
	defer l.manager.mu.Unlock()
	return l.disconnectLocked(ctx, name)
}

// The caller holds manager.mu through link removal and any emergency fallback.
func (l *VPNEgressLab) disconnectLocked(ctx context.Context, name string) error {
	tunnel, ok := l.underlay[name]
	if !ok {
		return nil
	}

	// A namespace that may live on, or whose name may hold another, could still need the table.
	if l.manager.unsettled(name) {
		return fmt.Errorf("%w: %s is not settled; underlay policy kept", ErrNetNSStateUncertain, name)
	}
	if tunnel.linkUncertain {
		return fmt.Errorf("%w: the diagnostic tunnel link location is uncertain; underlay policy kept", ErrNetNSStateUncertain)
	}

	if _, owned := l.manager.owned[name]; owned {
		if err := l.manager.requireSameLocked(ctx, name, true); err != nil {
			return err
		}

		link, err := l.diagnosticLinkNameLocked(ctx, name, tunnel)
		if err != nil {
			return err
		}
		if link != "" {
			if err := l.ip(ctx, "-n", name, "link", "del", link); err != nil && !linkMissing(err) {
				return fmt.Errorf("remove tunnel link before its underlay policy: %w", err)
			}
		}
		if tunnel.link != "" && tunnel.link != labWGInterface {
			// Verify that no WireGuard link survived the incomplete connect.
			links, err := l.runWG(ctx, name, nil, "show", "interfaces")
			if err != nil || strings.TrimSpace(links) != "" {
				return errors.Join(ErrNetNSStateUncertain, err)
			}
		}
	} else if tunnel.link != "" {
		return fmt.Errorf("%w: the namespace is no longer owned; underlay policy kept", ErrNetNSStateUncertain)
	}

	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	if err := l.rootNFT.run(commandCtx, fmt.Sprintf("delete table inet %s\n", tunnel.table), false); err != nil {
		return fmt.Errorf("remove underlay policy %s: %w", tunnel.table, err)
	}

	delete(l.underlay, name)

	return nil
}

// A rename can succeed in the kernel even when ip reports failure. The alias survives it. The
// caller holds manager.mu and has verified namespace ownership.
func (l *VPNEgressLab) diagnosticLinkNameLocked(ctx context.Context, namespace string, tunnel underlayTunnel) (string, error) {
	if tunnel.link == "" || tunnel.link == labWGInterface || tunnel.linkAlias == "" {
		return tunnel.link, nil
	}
	links, err := l.manager.listKernelLinksLocked(ctx, namespace)
	if err != nil {
		return "", errors.Join(ErrNetNSStateUncertain, err)
	}
	name := ""
	for _, link := range links {
		if link.Alias != tunnel.linkAlias {
			continue
		}
		if name != "" || link.LinkInfo.Kind != "wireguard" || (link.Name != labWGInterface && link.Name != tunnel.link) {
			return "", ErrNetNSStateUncertain
		}
		name = link.Name
	}
	return name, nil
}

func linkMissing(err error) bool {
	message := err.Error()
	return strings.Contains(message, "Cannot find device") || strings.Contains(message, "does not exist")
}
