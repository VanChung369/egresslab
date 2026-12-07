//go:build linux

package agent

import (
	"context"
	"fmt"
	"os"
	"strings"
)

func readRouteSocketBootID() (string, error) {
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", fmt.Errorf("read socket observation boot ID: %w", err)
	}
	id := strings.TrimSpace(string(raw))
	if !routeSocketBootIDPattern.MatchString(id) {
		return "", errRouteSocketRecord
	}
	return id, nil
}

// persistRouteSocketObservationLocked writes diagnostics for a live route. The caller holds
// manager.mu exclusively. Lease authorization and retirement use their existing checks.
func (b *ManagedTunnelBackend) persistRouteSocketObservationLocked(ctx context.Context, r *managedRoute) error {
	m := b.sealed.manager
	if m.markers == nil || r == nil {
		return errRouteSocketRecord
	}
	unlock, err := m.lockNameChanges(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	evidence, err := b.captureRouteSocketEvidenceLocked(ctx, r)
	if err != nil {
		return err
	}
	bootID, err := readRouteSocketBootID()
	if err != nil {
		return err
	}

	return m.markers.persistSocketObservation(ctx, routeSocketRecord{
		Generation: evidence.generation,
		BootID:     bootID,
		Lab:        r.lab,
		Hop:        r.hop,
		RootIdentity: socketNamespaceInode{
			Dev: evidence.rootIdentity[0],
			Ino: evidence.rootIdentity[1],
		},
		LabIdentity: evidence.labIdentity,
		HopIdentity: evidence.hopIdentity,
		EntryPort:   evidence.entryPort,
		ExitPort:    evidence.exitPort,
	})
}
