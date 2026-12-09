package labops

import "time"

// egresslab-helperctl ends a call itself after callTimeout, a probe after probeCallTimeout.
const (
	helperctlCallLimit  = 135 * time.Second
	helperctlProbeLimit = 200 * time.Second

	// helperLaunchMargin covers the runtime's launcher around helperctl (limactl shell, wsl.exe).
	helperLaunchMargin = 15 * time.Second
)

// A controller bound on a helper call ends it only when helperctl's own limit did not: a hung launcher.
const (
	// OpBound bounds one Single-hop step or one recovery phase, each a few helper calls.
	OpBound = 300 * time.Second

	HelperReadBound  = 45 * time.Second
	HelperStepBound  = helperctlCallLimit + helperLaunchMargin
	HelperProbeBound = helperctlProbeLimit + helperLaunchMargin
)

// Double-hop operations that hold the operation gate end within these.
const (
	MonitoredConnectLimit    = 10 * time.Minute
	MonitoredConnectAttempts = 3
	MonitoredConnectGap      = 5 * time.Second
	RouteAttemptLimit        = 10 * time.Minute
)

func DefaultMonitoredConnectTimings() MonitoredConnectTimings {
	return MonitoredConnectTimings{
		Read: HelperReadBound, Step: HelperStepBound, Probe: HelperProbeBound,
		BusyWait: DefaultLeaseBusyWait, BusyGap: time.Second,
		Limit: MonitoredConnectLimit, Attempts: MonitoredConnectAttempts, AttemptGap: MonitoredConnectGap,
	}
}
