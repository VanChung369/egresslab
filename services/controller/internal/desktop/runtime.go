package desktop

import (
	"context"
	"sync"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

type RuntimeObservation struct {
	ID          string `json:"id"`
	Provider    string `json:"provider"`
	Target      string `json:"target"`
	Status      string `json:"status"`
	HelperEpoch string `json:"helper_epoch,omitempty"`
	// ConfigImport: the trusted helper stages WireGuard configs, so the app may offer the import.
	ConfigImport      bool `json:"config_import,omitempty"`
	RouteConfigImport bool `json:"route_config_import,omitempty"`
}

const (
	RuntimeOnline       = "online"
	RuntimeIncompatible = "incompatible"
	RuntimeUntrusted    = "untrusted"
	RuntimeUnreachable  = "unreachable"
	RuntimeUnknown      = "unknown"
)

// InspectRuntime checks the helper's identity and reachability only, not that a tunnel is safe:
// every mutation still checks the controller key and its own authorization.
func InspectRuntime(
	ctx context.Context,
	rt control.TrustedRuntime,
) RuntimeObservation {
	out := RuntimeObservation{
		ID:       rt.ID,
		Provider: rt.Provider,
		Target:   rt.Target,
		Status:   RuntimeUnknown,
	}

	provider, err := labruntime.New(
		rt.Provider,
		labruntime.Options{
			WSLDistro:    rt.Target,
			LimaInstance: rt.Target,
		},
	)
	if err != nil {
		return out
	}

	if provider.Kind() != rt.Provider ||
		provider.Target() != rt.Target {
		out.Status = RuntimeUntrusted
		return out
	}

	if err := provider.Detect(ctx); err != nil {
		out.Status = RuntimeUnreachable
		return out
	}

	info, err := provider.Transport().HelperInfo(ctx)
	if err != nil {
		out.Status = RuntimeUnreachable
		return out
	}

	return out.withHelper(rt, info)
}

func (out RuntimeObservation) withHelper(rt control.TrustedRuntime, info control.LabHelperInfo) RuntimeObservation {
	if out.Status = helperStatus(rt, info); out.Status != RuntimeUntrusted {
		out.HelperEpoch = info.HelperID
		out.ConfigImport = info.Interface >= control.LabStageConfigInterface
		out.RouteConfigImport = info.Interface >= control.LabRouteInterface
	}
	return out
}

// helperStatus is RuntimeIncompatible for a trusted helper older than the app needs: a connect through it
// would stop after the reserve.
func helperStatus(rt control.TrustedRuntime, info control.LabHelperInfo) string {
	switch {
	case !info.Valid() || !info.AuthorizationConfigured || info.RuntimeID != rt.ID ||
		info.PublicKeySHA256 != rt.PublicKeySHA256:
		return RuntimeUntrusted
	case info.Interface < control.LabHelperInterface:
		return RuntimeIncompatible
	default:
		return RuntimeOnline
	}
}

type RuntimeSnapshot struct {
	ObservedAt *time.Time           `json:"observed_at,omitempty"`
	Runtimes   []RuntimeObservation `json:"runtimes"`
	ErrorCode  string               `json:"error_code,omitempty"`
}

func (s RuntimeSnapshot) allOnline() bool {
	if s.ErrorCode != "" {
		return false
	}

	for _, rt := range s.Runtimes {
		if rt.Status != RuntimeOnline {
			return false
		}
	}

	return true
}

// On WSL each observer round starts wsl.exe, which keeps the distribution running.
type runtimeObserver struct {
	dataDir  string
	inspect  func(context.Context, control.TrustedRuntime) RuntimeObservation
	gate     *sync.Mutex
	interval time.Duration
	timeout  time.Duration // per runtime
	now      func() time.Time
	kick     chan struct{}
	after    func(context.Context, RuntimeSnapshot) // more reads under the same gate, such as lease health
	events   *eventLog                              // nil: nothing is recorded

	mu   sync.RWMutex
	last RuntimeSnapshot
	read RuntimeSnapshot // the last that read the trusted runtimes: events compare with it
}

func newRuntimeObserver(dataDir string, gate *sync.Mutex, now func() time.Time) *runtimeObserver {
	return &runtimeObserver{
		dataDir:  dataDir,
		inspect:  InspectRuntime,
		gate:     gate,
		interval: 30 * time.Second,
		timeout:  20 * time.Second,
		now:      now,
		kick:     make(chan struct{}, 1),
		last:     RuntimeSnapshot{Runtimes: []RuntimeObservation{}},
	}
}

func (o *runtimeObserver) Snapshot() RuntimeSnapshot {
	o.mu.RLock()
	defer o.mu.RUnlock()

	return o.last
}

// Refresh never waits for the round.
func (o *runtimeObserver) Refresh() {
	select {
	case o.kick <- struct{}{}:
	default:
	}
}

func (o *runtimeObserver) run(ctx context.Context) {
	for {
		o.observe(ctx)

		timer := time.NewTimer(o.interval)

		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-o.kick:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// observe skips a round while an operation runs: its steps do not retry a busy helper, and the
// operation refreshes the observer when it ends.
func (o *runtimeObserver) observe(ctx context.Context) {
	if !o.gate.TryLock() {
		return
	}
	defer o.gate.Unlock()

	state, err := control.LoadRuntimeState(o.dataDir)
	if err != nil {
		o.store(RuntimeSnapshot{Runtimes: []RuntimeObservation{}, ErrorCode: control.CodeRuntimeStateUnavailable})
		return
	}

	out := make([]RuntimeObservation, 0, len(state.Runtimes))

	for _, rt := range state.Runtimes {
		inspectCtx, cancel := context.WithTimeout(ctx, o.timeout)
		out = append(out, o.inspect(inspectCtx, rt))
		cancel()
	}

	snapshot := RuntimeSnapshot{Runtimes: out}
	o.store(snapshot)

	if o.after != nil {
		o.after(ctx, snapshot)
	}
}

func (o *runtimeObserver) store(snapshot RuntimeSnapshot) {
	observed := o.now().UTC()
	snapshot.ObservedAt = &observed

	o.mu.Lock()
	previous := o.read
	o.last = snapshot

	if snapshot.ErrorCode == "" {
		o.read = snapshot
	}
	o.mu.Unlock()

	o.events.runtimes(previous, snapshot)
}
