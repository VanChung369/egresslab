package labops

import (
	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

// ValidateRouteTrafficProfile checks the local profile and binding for the held generation.
func ValidateRouteTrafficProfile(dataDir string, owner control.LeaseOwner) error {
	profile, err := LoadProfile(dataDir, owner.ProfileID)
	if err != nil {
		return err
	}
	if err := RequireMonitoredConnectProfile(profile); err != nil {
		return err
	}
	state, err := control.LoadRuntimeState(dataDir)
	if err != nil {
		return err
	}
	binding, exists := state.Binding(owner.ProfileID)
	if !exists || binding.RuntimeID != owner.RuntimeID || binding.Namespace != owner.Namespace ||
		binding.HelperEpoch != owner.HelperEpoch {
		return labruntime.Errorf(labruntime.CodeOwnershipMismatch, "route traffic binding changed")
	}
	return nil
}

// RequireRouteTraffic verifies the monitored lease and startup provisioning before binding the listener.
func (s *Session) RequireRouteTraffic(reservationID string) (RouteMonitorStatus, error) {
	var empty RouteMonitorStatus
	status, err := s.ReadRouteMonitorStatus(reservationID)
	if err != nil {
		return empty, err
	}
	if !status.Lease.Prepared || !status.Lease.Healthy || status.Lease.Topology != control.TopologyDoubleHop {
		return empty, labruntime.Errorf(CodeLeasePreparationUnconfirmed, "route has no healthy prepared lease")
	}
	hold := status.Reservation
	if err := ValidateRouteTrafficProfile(s.DataDir, hold.Owner); err != nil {
		return empty, err
	}
	state, err := control.LoadRuntimeState(s.DataDir)
	if err != nil {
		return empty, err
	}
	rt, info, err := s.CurrentRuntime(state)
	if err != nil {
		return empty, err
	}
	if err := RequireSigningRuntime(rt, info); err != nil {
		return empty, err
	}
	if rt.ID != hold.Owner.RuntimeID || info.HelperID != hold.Owner.HelperEpoch || info.PublicKeySHA256 != hold.PublicKeySHA256 {
		return empty, labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "the reservation's original helper is required")
	}
	if info.Interface < control.LabRouteTrafficInterface {
		return empty, labruntime.Errorf(labruntime.CodeOperationDisabled, "controlled route traffic is not provisioned")
	}
	return status, nil
}
