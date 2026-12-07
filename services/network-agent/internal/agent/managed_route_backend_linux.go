//go:build linux

package agent

import (
	"fmt"
	"net/netip"
)

// NewManagedRouteValidationTunnelBackend provisions both probe workers before publication.
func NewManagedRouteValidationTunnelBackend(sealed *SealedLabBackend, vault *WireGuardConfigVault,
	probeUID, probeGID int, identPin netip.Addr,
) (*ManagedTunnelBackend, error) {
	if sealed == nil || sealed.manager == nil {
		return nil, ErrManagedProbeUnavailable
	}
	if _, err := managedProbeHTTPSources(identPin); err != nil {
		return nil, err
	}

	entryRunner, err := newSystemManagedEntryProbeRunner(sealed.manager, probeUID, probeGID)
	if err != nil {
		return nil, fmt.Errorf("initialize entry probe worker: %w", err)
	}
	backend, err := NewManagedMultiProbeTunnelBackend(sealed, vault, probeUID, probeGID, identPin)
	if err != nil {
		return nil, err
	}

	backend.multiProbe.entryRun = entryRunner
	return backend, nil
}
