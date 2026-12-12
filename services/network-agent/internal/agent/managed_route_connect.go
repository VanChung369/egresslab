package agent

import (
	"context"
	"errors"
	"fmt"

	"github.com/VanChung369/egresslab/services/network-agent/internal/transport"
)

// routeDraft is what a route connect decides from the vault configs before its first kernel change.
type routeDraft struct {
	entryCfg, exitCfg   *ImportedWireGuardConfig
	entryPlan, exitPlan vpnTunnelPlan
}

// ConnectRouteStage configures the authorized profile's exact pair of staged hop configs.
func (b *ManagedTunnelBackend) ConnectRouteStage(ctx context.Context, profileID, namespace, entryStageID, exitStageID string) error {
	return b.connectRouteStageWithPlan(ctx, profileID, namespace, entryStageID, exitStageID, transport.DirectDoubleHopPlan())
}

func (b *ManagedTunnelBackend) connectRouteStageWithPlan(ctx context.Context, profileID, namespace, entryStageID, exitStageID string, plan transport.RoutePlan) error {
	if err := plan.RequireDirect(managedTransportRegistry, transport.TopologyDoubleHop); err != nil {
		return err
	}
	if !labNamePattern.MatchString(namespace) {
		return errors.New("invalid lab namespace")
	}

	return b.vault.useRouteStages(profileID, entryStageID, exitStageID, func(entry, exit *ImportedWireGuardConfig) error {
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
		return b.connectRouteLocked(ctx, profileID, namespace, entry, exit, plan)
	})
}

// connectRouteLocked builds lab's two-hop route in the order of docs/ROUTE-TOPOLOGY.md, or nothing: a
// failure removes every object it created, else leaves the route tracked and faulted for CleanupStage.
// Only a failure before the route is tracked can mean ErrManagedUnderlayUnavailable.
// profileID is the profile the vault checked both configs under. The caller holds manager.mu exclusively
// and has run the preflight.
func (b *ManagedTunnelBackend) connectRouteLocked(ctx context.Context, profileID, lab string, entryCfg, exitCfg *ImportedWireGuardConfig, plan transport.RoutePlan) error {
	r, d, err := b.draftRouteLocked(ctx, lab, entryCfg, exitCfg)
	if err != nil {
		return err
	}
	r.profileID, r.plan = profileID, plan

	if b.routes == nil {
		b.routes = make(map[string]*managedRoute)
	}

	b.routes[lab] = r
	b.trackLocked(r.entry)

	err = b.buildRouteLocked(ctx, r, d)
	if err == nil {
		r.complete = true
		return nil
	}

	cleanupCtx, cancel := context.WithTimeout(context.Background(), managedTunnelCleanupTimeout)
	defer cancel()

	if cleanupErr := b.rollBackRouteLocked(cleanupCtx, r); cleanupErr != nil {
		return errors.Join(ErrManagedTunnelUncertain, err, cleanupErr)
	}

	// The cause is not wrapped: a rolled-back route is neither uncertain nor an untouched underlay.
	return fmt.Errorf("%w: %v", errRouteRolledBack, err)
}

// rollBackRouteLocked reads again the ifindex of a link whose inventory failed right after "link add":
// the write lock has been held since the scan before the add, so it is as sound as that first read.
// The caller holds manager.mu exclusively, since before the connect's first kernel change.
func (b *ManagedTunnelBackend) rollBackRouteLocked(ctx context.Context, r *managedRoute) error {
	for _, t := range []*managedTunnel{r.entry, r.exit} {
		if t == nil || !t.indexUnread {
			continue
		}

		if err := b.captureLinkIndexLocked(ctx, t, false); err != nil {
			return err
		}
	}

	return b.removeRouteLocked(ctx, r)
}

// draftRouteLocked checks both configs, the lab and the VM namespace, and writes the entry tunnel and
// the route, all before any kernel change. The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) draftRouteLocked(
	ctx context.Context,
	lab string,
	entryCfg, exitCfg *ImportedWireGuardConfig,
) (*managedRoute, *routeDraft, error) {
	d, err := planRoute(entryCfg, exitCfg)
	if err != nil {
		return nil, nil, err
	}

	r := &managedRoute{lab: lab}

	if r.hop, err = hopNamespaceFor(lab); err != nil {
		return nil, nil, err
	}

	if r.dropTable, err = exitDropTableName(lab); err != nil {
		return nil, nil, err
	}

	if err := b.requireRouteFreeLocked(ctx, r); err != nil {
		return nil, nil, err
	}

	if d.entryPlan.endpoint, err = resolveManagedEndpoint(ctx, entryCfg.endpointHost, entryCfg.endpointPort,
		b.lookupEndpoint); err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrManagedUnderlayUnavailable, err)
	}

	if d.entryPlan.endpoint.Addr() == d.exitPlan.endpoint.Addr() {
		return nil, nil, fmt.Errorf("%w: the entry and exit are one server", ErrUnsupportedTunnelConfig)
	}

	if r.entry, err = b.draftEntryLocked(ctx, r, d); err != nil {
		return nil, nil, err
	}

	return r, d, b.verifyRootTablesLocked(ctx)
}

func planRoute(entryCfg, exitCfg *ImportedWireGuardConfig) (*routeDraft, error) {
	d := &routeDraft{entryCfg: entryCfg, exitCfg: exitCfg}

	var err error

	if d.entryPlan, err = planManagedVPNTunnel(entryCfg); err != nil {
		return nil, err
	}

	if d.exitPlan, err = planManagedVPNTunnel(exitCfg); err != nil {
		return nil, err
	}

	if d.exitPlan.endpoint, err = exitEndpoint(exitCfg); err != nil {
		return nil, err
	}

	return d, nil
}

// requireRouteFreeLocked: nothing tracked for the lab or its hop namespace, and a connectable lab.
// The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) requireRouteFreeLocked(ctx context.Context, r *managedRoute) error {
	if err := b.requireFreeLocked(r.lab); err != nil {
		return err
	}

	if b.tunnels[r.hop] != nil {
		return ErrManagedTunnelUncertain
	}

	return b.requireConnectableLocked(ctx, r.lab)
}

// draftEntryLocked writes the entry tunnel with the route's new generation; its MTU is always derived
// from the VM namespace's route, so an explicit one cannot exceed it. The caller holds manager.mu.
func (b *ManagedTunnelBackend) draftEntryLocked(ctx context.Context, r *managedRoute, d *routeDraft) (*managedTunnel, error) {
	entry, err := b.newTunnelLocked(ctx, r.hop, d.entryCfg, d.entryPlan)
	if err != nil {
		return nil, err
	}

	route, err := b.lookupUnderlayLocked(ctx, "", d.entryPlan.endpoint, entry.mark)
	if err != nil {
		return nil, fmt.Errorf("%w: %w: %w", ErrManagedUnderlayUnavailable, ErrManagedUnderlayMTU, err)
	}

	if entry.network.mtu, err = hopTunnelMTU(route.mtu, d.entryCfg.mtu); err != nil {
		return nil, err
	}

	if entry.table, err = tunnelTableName(r.hop); err != nil {
		return nil, err
	}

	if r.generation, err = newManagedTunnelGeneration(); err != nil {
		return nil, err
	}

	entry.generation, entry.route = r.generation, r

	return entry, nil
}

// buildRouteLocked makes the kernel changes, each object read back before the next: the hop namespace,
// the entry, then the exit's drop table and permits before the exit link, and the whole route last.
// The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) buildRouteLocked(ctx context.Context, r *managedRoute, d *routeDraft) error {
	if _, err := b.sealed.createHopLocked(ctx, r.lab); err != nil {
		return err
	}

	if err := b.connectKernelLocked(ctx, r.entry, d.entryCfg, d.entryPlan); err != nil {
		return err
	}

	exit, permits, err := b.prepareExitLocked(ctx, r, d)
	if err != nil {
		return err
	}

	r.exit = exit
	b.trackLocked(exit)

	if err := b.installExitGuardsLocked(ctx, r, permits); err != nil {
		return err
	}

	// The lab's inventory just before "link add": a link of the exit's name in it afterwards is the exit's.
	if err := b.sealed.requireOnlyLoopbackLocked(ctx, r.lab); err != nil {
		return err
	}

	if err := b.connectKernelLocked(ctx, exit, d.exitCfg, d.exitPlan); err != nil {
		return err
	}

	return b.verifyRouteLocked(ctx, r)
}

// installExitGuardsLocked: the VM namespace drops every packet with the exit's mark, read back, and the
// hop namespace admits only the exit's traffic to its server through the entry. The caller holds
// manager.mu exclusively.
func (b *ManagedTunnelBackend) installExitGuardsLocked(ctx context.Context, r *managedRoute, permits hopPermits) error {
	r.dropIssued = true

	if err := b.vpn.installExitDropLocked(ctx, r.dropTable, r.exit.mark); err != nil {
		return fmt.Errorf("install exit drop table: %w", err)
	}

	if err := b.vpn.verifyExitDropLocked(ctx, r.dropTable, r.exit.mark); err != nil {
		return err
	}

	r.permits = permits

	return b.sealed.firewall.installHopPermitsLocked(ctx, r.hop, permits)
}
