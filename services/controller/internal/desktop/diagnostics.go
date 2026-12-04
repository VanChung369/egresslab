package desktop

import (
	"os"
	"runtime"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/desktop/telemetry"
)

// DiagnosticsView is what troubleshooting needs from this controller, read from memory: no helper
// call, and never a key, password, config, capability or path.
type DiagnosticsView struct {
	Controller ControllerDiagnostics `json:"controller"`
	Runtimes   RuntimeSnapshot       `json:"runtimes"`
	Routes     RouteDiagnostics      `json:"routes"`
	Operations OperationDiagnostics  `json:"operations"`
	Endpoints  RegistryDiagnostics   `json:"endpoints"`
	Collector  CollectorDiagnostics  `json:"collector"`
	Events     EventLogStatus        `json:"events"`
	IPHistory  int                   `json:"ip_history"`
}

type ControllerDiagnostics struct {
	Version         string    `json:"version"`
	GoVersion       string    `json:"go_version"`
	OS              string    `json:"os"`
	Arch            string    `json:"arch"`
	PID             int       `json:"pid"`
	StartedAt       time.Time `json:"started_at"`
	HelperInterface int       `json:"helper_interface"` // the oldest helper interface this controller uses
}

type RouteState struct {
	ProfileID string `json:"profile_id"`
	State     string `json:"state"`
	ErrorCode string `json:"error_code,omitempty"`
}

type RouteDiagnostics struct {
	ObservedAt       *time.Time   `json:"observed_at,omitempty"`
	ErrorCode        string       `json:"error_code,omitempty"`
	JournalErrorCode string       `json:"journal_error_code,omitempty"`
	Holds            int          `json:"holds"`
	Routes           []RouteState `json:"routes"`
}

type OperationDiagnostics struct {
	Available bool `json:"available"` // its record could be read
	Active    bool `json:"active"`
}

type RegistryDiagnostics struct {
	Starting    int `json:"starting"`
	Serving     int `json:"serving"`
	Stopping    int `json:"stopping"`
	Faulted     int `json:"faulted"`
	Profiles    int `json:"profiles"`
	Recovering  int `json:"recovering"`
	Supervisors int `json:"supervisors"`
}

type CollectorDiagnostics struct {
	telemetry.Status

	IntervalMS int64 `json:"interval_ms"`
}

func (r *endpointRegistry) diagnostics() RegistryDiagnostics {
	r.mu.Lock()
	defer r.mu.Unlock()

	out := RegistryDiagnostics{Faulted: len(r.faults), Profiles: len(r.profiles), Supervisors: len(r.supervisors)}

	for _, s := range r.served {
		switch {
		case !s.serving:
			out.Starting++
		case s.stopping:
			out.Stopping++
		default:
			out.Serving++
		}
	}

	for _, p := range r.profiles {
		if p.recovering {
			out.Recovering++
		}
	}

	return out
}

func (m *Manager) diagnostics() OperationDiagnostics {
	m.mu.Lock()
	defer m.mu.Unlock()

	return OperationDiagnostics{Available: m.store != nil, Active: m.active}
}

func controllerDiagnostics(startedAt time.Time) ControllerDiagnostics {
	return ControllerDiagnostics{Version: control.Version, GoVersion: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH,
		PID: os.Getpid(), StartedAt: startedAt, HelperInterface: control.LabHelperInterface}
}

func routeDiagnostics(snapshot Snapshot) RouteDiagnostics {
	out := RouteDiagnostics{ObservedAt: snapshot.ObservedAt, ErrorCode: snapshot.ErrorCode, JournalErrorCode: snapshot.JournalErrorCode,
		Holds: len(snapshot.Reservations), Routes: []RouteState{}}

	for _, r := range snapshot.Routes {
		out.Routes = append(out.Routes, RouteState{ProfileID: r.ProfileID, State: r.State, ErrorCode: r.ErrorCode})
	}

	return out
}
