package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrManagedTunnelBusy      = errors.New("a managed tunnel already exists in this namespace")
	ErrManagedTunnelUncertain = errors.New("managed tunnel state uncertain; recovery required")
	ErrNoManagedTunnel        = errors.New("no managed tunnel for this namespace")
	ErrTunnelMarkUnavailable  = errors.New("no tunnel fwmark free of the tracked tunnels")

	errManagedRootCleanup = errors.New("managed tunnel link in the root namespace needs exclusive cleanup")
)

const (
	managedTunnelAliasPrefix    = "egresslab-managed:"
	managedTunnelCleanupTimeout = 40 * time.Second

	// Draws of a random link name (and with it the fwmark) before a connect gives up.
	managedTunnelNameAttempts = 8
)

// ManagedTunnelBackend configures and verifies WireGuard tunnels from the managed vault in owned
// sealed labs, at most one per lab namespace. It shares the sealed lab's namespace manager and
// firewall. The lab firewall stays sealed, except during an explicitly authorized diagnostic probe
// window when a managed probe runner is configured. Operations on one tunnel (verification,
// generation read, probe, traffic window, cleanup) hold its namespace's guard with manager.mu's read
// lock, so different tunnels' operations overlap; a connect and other topology changes take the
// write lock. No egress observation activates a lease or a proxy.
type ManagedTunnelBackend struct {
	sealed *SealedLabBackend
	vault  *WireGuardConfigVault
	vpn    *VPNEgressLab

	multiProbe *managedMultiProbeConfig

	lookupEndpoint endpointLookup

	// By lab namespace. A tunnel is tracked from before its first kernel change until a confirmed
	// removal, faulted or not.
	tunnels map[string]*managedTunnel
}

func NewManagedTunnelBackend(sealed *SealedLabBackend, vault *WireGuardConfigVault) (*ManagedTunnelBackend, error) {
	if sealed == nil || sealed.manager == nil || sealed.firewall == nil || sealed.firewall.manager != sealed.manager ||
		vault == nil {
		return nil, errors.New("invalid managed tunnel dependencies")
	}

	runWG, err := newSystemWGRunner()
	if err != nil {
		return nil, err
	}

	rootNFT, err := newSystemUnderlayNFT()
	if err != nil {
		return nil, err
	}

	vpn := newVPNEgressLab(sealed.manager, sealed.firewall, runWG, nil, randomTunnelLinkName, rootNFT)

	return &ManagedTunnelBackend{sealed: sealed, vault: vault, vpn: vpn, lookupEndpoint: newEndpointLookup()}, nil
}

// ConnectStage configures the profile's current vault stage in namespace. It does not check any
// capability: the caller must already have authorized the profile, namespace and stage together.
func (b *ManagedTunnelBackend) ConnectStage(ctx context.Context, profileID, namespace, stageID string) error {
	if !labNamePattern.MatchString(namespace) {
		return errors.New("invalid lab namespace")
	}

	return b.vault.useVPNStage(profileID, stageID, func(cfg *ImportedWireGuardConfig) error {
		if err := b.Preflight(ctx); err != nil {
			return err
		}

		return b.connectConfig(ctx, namespace, cfg)
	})
}

// Preflight is the sealed lab backend's recovery gate, except that the underlay table of a tunnel
// this backend tracks is not a leftover: its install was confirmed, it is the one recorded for
// that tunnel's namespace and mark, and the namespace is still owned and present. Any other table
// blocks, including one whose tracked tunnel never confirmed its install. The caller must not hold
// manager.mu.
func (b *ManagedTunnelBackend) Preflight(ctx context.Context) error {
	return b.sealed.preflight(ctx, b.ownsUnderlayLocked)
}

// The caller must hold manager.mu.
func (b *ManagedTunnelBackend) ownsUnderlayLocked(item LabRecoveryItem) bool {
	if item.Kind != "underlay_table" || item.State != LabStateKeptTable {
		return false
	}

	for namespace, t := range b.tunnels {
		installed, confirmed := b.vpn.underlay[namespace]
		_, owned := b.sealed.manager.owned[namespace]

		if owned && confirmed && t.table == item.Name && installed.table == t.table && installed.mark == t.mark {
			return true
		}
	}

	return false
}

// allocateLinkLocked draws a random link name whose fwmark no tracked tunnel uses, faulted ones
// included: a tunnel keeps its mark until its link and table are confirmed gone. The underlay
// install refuses a recorded mark again. The caller must hold manager.mu.
func (b *ManagedTunnelBackend) allocateLinkLocked() (string, uint32, error) {
	for range managedTunnelNameAttempts {
		link, err := b.vpn.linkName()
		if err != nil {
			return "", 0, err
		}

		mark, err := tunnelMark(link)
		if err != nil {
			return "", 0, err
		}

		if !b.markTrackedLocked(mark) {
			return link, mark, nil
		}
	}

	return "", 0, ErrTunnelMarkUnavailable
}

// The caller must hold manager.mu.
func (b *ManagedTunnelBackend) markTrackedLocked(mark uint32) bool {
	for _, t := range b.tunnels {
		if t.mark == mark {
			return true
		}
	}

	return false
}

func (b *ManagedTunnelBackend) connectConfig(ctx context.Context, namespace string, cfg *ImportedWireGuardConfig) error {
	plan, err := planManagedVPNTunnel(cfg)
	if err != nil {
		return err
	}

	// Before anything is created: the expected addresses and MTU, from the vault config alone.
	network, err := newManagedNetworkPolicy(cfg, plan)
	if err != nil {
		return err
	}

	b.sealed.manager.mu.Lock()
	defer b.sealed.manager.mu.Unlock()

	if existing := b.tunnels[namespace]; existing != nil {
		if existing.faulted {
			return ErrManagedTunnelUncertain
		}

		return ErrManagedTunnelBusy
	}

	if err := b.sealed.requireOnlyLoopbackLocked(ctx, namespace); err != nil {
		return err
	}

	if err := b.sealed.firewall.requireSealedPolicyLocked(ctx, namespace); err != nil {
		return err
	}

	if err := b.sealed.verifyIPv6Locked(ctx, namespace, false); err != nil {
		return err
	}

	// Recovery does not inventory root WireGuard links yet, so refuse while any could be ours. That
	// includes a tracked tunnel's link stuck there: after a failed "link add" it has the name but no
	// alias, so nothing proves whose it is.
	outside, err := b.listLinksLocked(ctx, "")
	if err != nil {
		return err
	}

	for _, link := range outside {
		if tunnelLinkPattern.MatchString(link.Name) || strings.HasPrefix(link.Alias, managedTunnelAliasPrefix) {
			return fmt.Errorf("%w: tunnel link %s in the VM namespace", ErrRecoveryRequired, link.Name)
		}
	}

	// Resolved once, after the ownership, firewall and slot checks and before any kernel change.
	// The pinned address serves the underlay, the peer and the expected peer state; VerifyLab never
	// resolves again.
	if plan.endpoint, err = resolveManagedEndpoint(ctx, cfg.endpointHost, cfg.endpointPort, b.lookupEndpoint); err != nil {
		return err
	}

	link, mark, err := b.allocateLinkLocked()
	if err != nil {
		return err
	}

	table, err := underlayTableName(namespace)
	if err != nil {
		return err
	}

	// Before anything is created: the expected peer state, from the vault config alone.
	peer, err := b.newPeerPolicyLocked(ctx, cfg, plan)
	if err != nil {
		return err
	}

	generation, err := newManagedTunnelGeneration()
	if err != nil {
		return err
	}

	// Last before the first kernel change. The preflight scanned before this lock and accepted the
	// other tunnels' tables by name: an install that was never confirmed (it has no recorded
	// policy, so its readback fails) may have left a table the scan missed, and a table changed
	// under a known name could drop this tunnel's packets.
	for other, t := range b.tunnels {
		if err := b.vpn.verifyUnderlayTableLocked(ctx, other); err != nil {
			return fmt.Errorf("%w: underlay table %s: %w", ErrRecoveryRequired, t.table, err)
		}
	}

	tunnel := &managedTunnel{
		namespace:  namespace,
		rootName:   link,
		alias:      managedTunnelAliasPrefix + namespace + ":" + link,
		mark:       mark,
		table:      table,
		generation: generation,
		peer:       peer,
		network:    network,
	}

	// Tracked before the first kernel change, so a failure can never forget what was created, and
	// its mark stays reserved even if the underlay install is never confirmed.
	if b.tunnels == nil {
		b.tunnels = make(map[string]*managedTunnel)
	}

	b.tunnels[namespace] = tunnel

	err = b.connectKernelLocked(ctx, tunnel, cfg, plan)
	if err == nil {
		return nil
	}

	tunnel.faulted = true

	cleanupCtx, cancel := context.WithTimeout(context.Background(), managedTunnelCleanupTimeout)
	defer cancel()

	if cleanupErr := b.disconnectLocked(cleanupCtx, tunnel); cleanupErr != nil {
		return errors.Join(ErrManagedTunnelUncertain, err, cleanupErr)
	}

	return fmt.Errorf("managed tunnel failed and was rolled back: %w", err)
}

// The caller must hold manager.mu.
func (b *ManagedTunnelBackend) connectKernelLocked(
	ctx context.Context,
	t *managedTunnel,
	cfg *ImportedWireGuardConfig,
	plan vpnTunnelPlan,
) error {
	l := b.vpn
	ns := t.namespace

	if err := l.installUnderlayLocked(ctx, ns, underlayTunnel{table: t.table, mark: t.mark, endpoint: plan.endpoint}); err != nil {
		return fmt.Errorf("install underlay policy: %w", err)
	}

	for _, step := range [][]string{
		{"link", "add", t.rootName, "type", "wireguard"},
		{"link", "set", "dev", t.rootName, "alias", t.alias},
		{"link", "set", t.rootName, "netns", ns},
		{"-n", ns, "link", "set", t.rootName, "name", labWGInterface},
	} {
		if err := l.ip(ctx, step...); err != nil {
			return fmt.Errorf("create tunnel link: %w", err)
		}
	}

	if err := b.requireInPlaceLocked(ctx, t); err != nil {
		return err
	}

	// Only now is the link wg0 inside the lab: it is still down and has no peer.
	if err := b.sealed.disableIPv6Locked(ctx, ns, true); err != nil {
		return err
	}

	if err := b.applyDefaultMTULocked(ctx, t, cfg); err != nil {
		return fmt.Errorf("configure default MTU: %w", err)
	}

	// The peer, and with it the first handshake, comes only after the lab firewall, the root
	// underlay policy (table and fwmark), the interface key and an empty peer list are read back.
	beforePeer := func(ctx context.Context) error {
		if err := b.sealed.firewall.requireSealedPolicyLocked(ctx, ns); err != nil {
			return err
		}

		if err := b.sealed.verifyIPv6Locked(ctx, ns, true); err != nil {
			return err
		}

		if err := l.verifyUnderlayLocked(ctx, ns); err != nil {
			return err
		}

		return b.verifyBeforePeerLocked(ctx, t)
	}

	if err := l.configureVPNLinkLocked(ctx, ns, cfg, plan, t.mark, beforePeer); err != nil {
		return err
	}

	return b.verifyConfiguredLocked(ctx, t)
}

// requireInPlaceLocked requires the tagged link to be wg0 inside the lab namespace.
// The caller must hold manager.mu.
func (b *ManagedTunnelBackend) requireInPlaceLocked(ctx context.Context, t *managedTunnel) error {
	location, err := b.locateLocked(ctx, t)
	if err != nil {
		return err
	}

	if location == nil || location.namespace != t.namespace || location.name != labWGInterface {
		return fmt.Errorf("%w: tunnel link is not wg0 in %s", ErrManagedTunnelUncertain, t.namespace)
	}

	return nil
}

// The caller must hold manager.mu.
func (b *ManagedTunnelBackend) verifyConfiguredLocked(ctx context.Context, t *managedTunnel) error {
	if err := b.requireInPlaceLocked(ctx, t); err != nil {
		return err
	}

	if err := b.sealed.firewall.requireSealedPolicyLocked(ctx, t.namespace); err != nil {
		return err
	}

	if err := b.sealed.verifyIPv6Locked(ctx, t.namespace, true); err != nil {
		return err
	}

	if err := b.vpn.verifyUnderlayLocked(ctx, t.namespace); err != nil {
		return err
	}

	if err := b.verifyPeerLocked(ctx, t); err != nil {
		return err
	}

	return b.verifyNetworkLocked(ctx, t)
}

// VerifyConfigured re-checks the link, the lab firewall, the underlay policy, the WireGuard peer
// state and the IPv4 addresses, MTU, rules, routes and route lookup against what was staged. It
// proves neither a handshake nor the egress address. A failed check faults the tunnel until
// Disconnect; waiting for the namespace's guard until ctx ends checks nothing and faults nothing.
func (b *ManagedTunnelBackend) VerifyConfigured(ctx context.Context, namespace string) error {
	release, err := b.sealed.manager.lockProbeNamespace(ctx, namespace)
	if err != nil {
		return err
	}
	defer release()

	t := b.trackedTunnel(namespace)
	if t == nil {
		return ErrNoManagedTunnel
	}

	if t.faulted || t.linkRemoved {
		return ErrManagedTunnelUncertain
	}

	if err := b.verifyConfiguredLocked(ctx, t); err != nil {
		t.faulted = true
		return err
	}

	return nil
}

// Disconnect removes the tunnel link, confirms it is gone, then removes its underlay table. On
// failure the tunnel stays tracked and faulted, and Disconnect can be retried.
func (b *ManagedTunnelBackend) Disconnect(ctx context.Context, namespace string) error {
	return b.removeManagedTunnel(ctx, namespace, false)
}

// disconnectLocked is for a connect's rollback and a tunnel link left in the root namespace. The
// caller must hold manager.mu.
func (b *ManagedTunnelBackend) disconnectLocked(ctx context.Context, t *managedTunnel) error {
	return b.disconnectManagedLocked(ctx, t, true)
}

// disconnectManagedLocked releases the underlay table only after this call (or an earlier one)
// deleted the link and a fresh inventory no longer finds it. A link that vanished on its own is not
// proof of a clean removal, so the table is kept for the operator. A failure keeps both records and
// the mark. The caller holds manager.mu, or its read lock with t's namespace guard; a link in the
// root namespace needs the write lock (allowRoot).
func (b *ManagedTunnelBackend) disconnectManagedLocked(ctx context.Context, t *managedTunnel, allowRoot bool) error {
	l := b.vpn

	if t == nil || b.trackedTunnel(t.namespace) != t || !t.faulted {
		return ErrManagedTunnelUncertain
	}

	if _, owned := b.sealed.manager.owned[t.namespace]; !owned {
		return fmt.Errorf("%w: namespace no longer owned", ErrManagedTunnelUncertain)
	}

	// Missing after a failed install: the nft command may still have created the table.
	underlay, exists := l.trackedUnderlay(t.namespace)
	if !exists || underlay.table != t.table || underlay.mark != t.mark {
		return fmt.Errorf("%w: underlay policy not confirmed", ErrManagedTunnelUncertain)
	}

	location, err := b.locateLocked(ctx, t)
	if err != nil {
		return err
	}

	if !t.linkRemoved {
		if location == nil {
			return fmt.Errorf("%w: tunnel link not found", ErrManagedTunnelUncertain)
		}

		if location.namespace == "" && !allowRoot {
			return errManagedRootCleanup
		}

		args := []string{"link", "del", "dev", location.name}
		if location.namespace != "" {
			args = append([]string{"-n", location.namespace}, args...)
		}

		if err := l.ip(ctx, args...); err != nil {
			return fmt.Errorf("remove tunnel link: %w", err)
		}

		if location, err = b.locateLocked(ctx, t); err != nil {
			return err
		}

		if location != nil {
			return fmt.Errorf("%w: tunnel link still present", ErrManagedTunnelUncertain)
		}

		t.linkRemoved = true
	}

	if location != nil {
		return fmt.Errorf("%w: removed tunnel link reappeared", ErrManagedTunnelUncertain)
	}

	if err := b.removeUnderlayTable(ctx, underlay.table); err != nil {
		return err
	}

	return b.retireManagedRecords(t, underlay)
}

func (b *ManagedTunnelBackend) removeUnderlayTable(ctx context.Context, table string) error {
	l := b.vpn

	l.manager.rootPolicyMu.Lock()
	defer l.manager.rootPolicyMu.Unlock()

	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	if err := l.rootNFT.run(commandCtx, fmt.Sprintf("delete table inet %s\n", table), false); err != nil {
		return fmt.Errorf("remove underlay policy %s: %w", table, err)
	}

	return nil
}

// CleanupStage removes whatever tunnel this backend tracks for namespace, after a failed connect,
// before the namespace is deleted, or at shutdown. With nothing tracked there it returns nil,
// whatever other namespaces hold; it does not prove the namespace clean, which stays the sealed
// lab backend's job. A failure keeps the tunnel tracked.
func (b *ManagedTunnelBackend) CleanupStage(ctx context.Context, namespace string) error {
	return b.removeManagedTunnel(ctx, namespace, true)
}
