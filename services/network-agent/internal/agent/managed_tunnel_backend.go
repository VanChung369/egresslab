package agent

import (
	"context"
	"errors"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/transport"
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

// ManagedTunnelBackend keeps at most one tunnel per lab namespace, or one route: an entry tunnel in the
// lab's hop namespace and an exit tunnel in the lab (docs/ROUTE-TOPOLOGY.md). The lab firewall stays
// sealed, except during an authorized probe window. Operations on one lab hold its namespace's guard
// with manager.mu's read lock, so different labs' operations overlap; a connect and other topology
// changes take the write lock. No egress observation activates a lease or a proxy.
type ManagedTunnelBackend struct {
	sealed *SealedLabBackend
	vault  *WireGuardConfigVault
	vpn    *VPNEgressLab

	multiProbe *managedMultiProbeConfig

	lookupEndpoint endpointLookup

	// By namespace: a lab's single tunnel or its route's exit, and a route's entry under its hop
	// namespace. A tunnel is tracked from before its first kernel change until a confirmed removal,
	// faulted or not.
	tunnels map[string]*managedTunnel

	// By lab, from before a route's first kernel change until every object of it is proven gone.
	routes map[string]*managedRoute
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
	backend := &ManagedTunnelBackend{sealed: sealed, vault: vault, vpn: vpn, lookupEndpoint: newEndpointLookup()}
	sealed.labHeld = backend.labHeld

	return backend, nil
}

var managedTransportRegistry = transport.NewRegistry()

// ConnectStage configures the profile's current vault stage in namespace. It does not check any
// capability: the caller must already have authorized the profile, namespace and stage together.
func (b *ManagedTunnelBackend) ConnectStage(ctx context.Context, profileID, namespace, stageID string) error {
	return b.connectStageWithPlan(ctx, profileID, namespace, stageID, transport.DirectSingleHopPlan())
}

func (b *ManagedTunnelBackend) connectStageWithPlan(ctx context.Context, profileID, namespace, stageID string, plan transport.RoutePlan) error {
	if err := plan.RequireDirect(managedTransportRegistry, transport.TopologySingleHop); err != nil {
		return err
	}
	if !labNamePattern.MatchString(namespace) {
		return errors.New("invalid lab namespace")
	}

	// One hold of manager.mu from the recovery scan to the connect: no cleanup comes between. The wait
	// for it ends with ctx, before any change.
	return b.vault.useVPNStage(profileID, stageID, func(cfg *ImportedWireGuardConfig) error {
		unlock, err := b.lockTopology(ctx)
		if err != nil {
			return err
		}
		defer unlock()

		if err := b.preflightLocked(ctx); err != nil {
			return err
		}

		if err := ctx.Err(); err != nil {
			return err
		}

		return b.connectConfigLocked(ctx, namespace, cfg)
	})
}

// allocateLinkLocked skips the fwmark of every tracked tunnel, faulted ones included: a tunnel keeps
// its mark until its link and table are confirmed gone.
// The caller must hold manager.mu.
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

// VerifyConfigured proves neither a handshake nor the egress address. A failed check faults the tunnel
// until Disconnect; waiting for the namespace's guard until ctx ends faults nothing.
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

	if t.unusable() {
		return ErrManagedTunnelUncertain
	}

	if err := b.verifyConfiguredLocked(ctx, t); err != nil {
		t.faulted = true
		return err
	}

	return nil
}
