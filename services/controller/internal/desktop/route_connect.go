package desktop

import (
	"context"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

type monitoredRouteConnector interface {
	ConnectMonitoredRoute(context.Context, string, string, Step) error
}

type monitoredRouteOps interface {
	ConnectMonitoredRoute(profileID, runtimeID string, timings labops.MonitoredConnectTimings,
		step func(string, bool) error) (control.RouteValidationReport, error)
}

func (e *labEngine) ConnectMonitoredRoute(ctx context.Context, profileID, runtimeID string, step Step) error {
	release, err := e.holdRecovery(profileID)
	if err != nil {
		return err
	}
	defer release()

	state, err := control.LoadRuntimeState(e.dataDir)
	if err != nil {
		return err
	}
	rt, ok := trustedRuntime(state, runtimeID)
	if !ok {
		return labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "runtime is not trusted")
	}
	provider, err := e.runtimeFor(rt)
	if err != nil {
		return err
	}
	route, ok := e.open(ctx, provider).(monitoredRouteOps)
	if !ok {
		return labruntime.Errorf(labruntime.CodeOperationDisabled, "monitored route connect is unavailable")
	}
	report, err := route.ConnectMonitoredRoute(profileID, runtimeID, e.monitoredTimings, step)
	if err != nil {
		return err
	}
	owner, lease := report.Reservation.Owner, report.Prepared
	if report.ActivationAllowed || report.NetworkReady || lease.Topology != control.TopologyDoubleHop ||
		owner.ProfileID != profileID || owner.RuntimeID != runtimeID || lease.ProfileID != owner.ProfileID ||
		lease.Namespace != owner.Namespace || lease.HelperID != owner.HelperEpoch || lease.RuntimeID != owner.RuntimeID ||
		lease.ReservationID != report.Reservation.ID || !control.ValidLabTunnelGeneration(lease.TunnelGeneration) ||
		lease.TunnelGeneration != owner.TunnelGeneration {
		return labruntime.Errorf(labruntime.CodeStateUncertain, "invalid monitored route report")
	}
	return step("route_monitored", false)
}
