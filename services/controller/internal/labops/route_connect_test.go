//go:build windows || linux || darwin

package labops

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

type routeConnectTestTransport struct {
	*routeRebuildTestTransport
	missingExit bool
	wrongRole   bool
	hang        string                   // the call that waits for its context, as a killed helperctl does
	delay       map[string]time.Duration // how long a call takes unless its context ends first
	busy        map[string]int           // LAB_BUSY answers left per call
	faults      int                      // route probes left that fault the route, as one without an answer does
}

func (f *routeConnectTestTransport) DeleteLab(ctx context.Context, profileID, namespace string) (control.LabInfo, error) {
	if err := f.interfere(ctx, "delete"); err != nil {
		return control.LabInfo{}, err
	}
	f.call("delete")
	if profileID != f.lab.ProfileID || namespace != f.lab.Namespace || f.lab.State != control.LabFaulted {
		return control.LabInfo{}, errors.New("unexpected DeleteLab")
	}
	f.lab.State, f.lab.Topology = control.LabDeleted, ""
	return f.lab, nil
}

func (f *routeConnectTestTransport) interfere(ctx context.Context, call string) error {
	if f.hang == call || f.delay[call] > 0 {
		var done <-chan time.Time
		if f.hang != call {
			done = time.After(f.delay[call])
		}
		select {
		case <-ctx.Done():
			return labruntime.Errorf(labruntime.CodeRuntimeUnavailable, "helperctl killed: "+ctx.Err().Error())
		case <-done:
		}
	}
	if f.busy[call] > 0 {
		f.busy[call]--
		return labruntime.Errorf(labruntime.CodeLabBusy, "another profile's monitor check")
	}
	return nil
}

func (f *routeConnectTestTransport) CreateLab(ctx context.Context, profileID string, capability control.LabCapability) (control.LabInfo, error) {
	if err := f.interfere(ctx, "create"); err != nil {
		return control.LabInfo{}, err
	}
	return f.routeRebuildTestTransport.CreateLab(ctx, profileID, capability)
}

func (f *routeConnectTestTransport) ConnectRoute(ctx context.Context, profileID, namespace, entryID, exitID string,
	capability control.LabCapability,
) (control.LabInfo, error) {
	if err := f.interfere(ctx, "connect"); err != nil {
		return control.LabInfo{}, err
	}
	return f.routeRebuildTestTransport.ConnectRoute(ctx, profileID, namespace, entryID, exitID, capability)
}

func (f *routeConnectTestTransport) ProbeEgressRoute(ctx context.Context, profileID, namespace string,
	capability control.LabCapability,
) (control.LabRouteProbeInfo, error) {
	if err := f.interfere(ctx, "probe"); err != nil {
		return control.LabRouteProbeInfo{}, err
	}
	if f.faults > 0 {
		f.faults--
		f.call("probe")
		f.lab.State = control.LabFaulted
		return control.LabRouteProbeInfo{}, labruntime.Errorf(labruntime.CodeLabFaulted, "combined route probe failed: no answer")
	}
	return f.routeRebuildTestTransport.ProbeEgressRoute(ctx, profileID, namespace, capability)
}

func (f *routeConnectTestTransport) HelperInfo(ctx context.Context) (control.LabHelperInfo, error) {
	if err := f.interfere(ctx, "info"); err != nil {
		return control.LabHelperInfo{}, err
	}
	return f.routeRebuildTestTransport.HelperInfo(ctx)
}

func (f *routeConnectTestTransport) ListLabs(ctx context.Context) ([]control.LabInfo, error) {
	if err := f.interfere(ctx, "labs"); err != nil {
		return nil, err
	}
	return f.routeRebuildTestTransport.ListLabs(ctx)
}

func (f *routeConnectTestTransport) RouteProbeTarget(ctx context.Context, profileID, namespace string) (control.LabMultiProbeTarget, error) {
	if err := f.interfere(ctx, "target"); err != nil {
		return control.LabMultiProbeTarget{}, err
	}
	return f.routeRebuildTestTransport.RouteProbeTarget(ctx, profileID, namespace)
}

func (f *routeConnectTestTransport) ReserveRouteEgressCandidate(ctx context.Context, profileID, namespace string,
	capability control.LabCapability,
) (control.LabCandidateInfo, error) {
	if err := f.interfere(ctx, "candidate"); err != nil {
		return control.LabCandidateInfo{}, err
	}
	return f.routeRebuildTestTransport.ReserveRouteEgressCandidate(ctx, profileID, namespace, capability)
}

func (f *routeConnectTestTransport) PrepareEgressLease(ctx context.Context, profileID, namespace string,
	capability control.LabCapability,
) (control.LabPreparedLeaseInfo, error) {
	if err := f.interfere(ctx, "prepare"); err != nil {
		return control.LabPreparedLeaseInfo{}, err
	}
	return f.routeRebuildTestTransport.PrepareEgressLease(ctx, profileID, namespace, capability)
}

func (f *routeConnectTestTransport) RouteStageInfo(ctx context.Context, profileID, role string) (control.LabStageInfo, error) {
	if err := f.interfere(ctx, "stage "+role); err != nil {
		return control.LabStageInfo{}, err
	}
	if f.missingExit && role == control.RouteStageRoleExit {
		return control.LabStageInfo{}, labruntime.Errorf(labruntime.CodeStageNotFound, "missing exit stage")
	}
	stage, err := f.routeRebuildTestTransport.RouteStageInfo(ctx, profileID, role)
	if f.wrongRole && role == control.RouteStageRoleExit {
		stage.Role = control.RouteStageRoleEntry
	}
	return stage, err
}

type routeConnectTestProvider struct {
	routeRebuildTestProvider
	connectTransport *routeConnectTestTransport
}

func (p routeConnectTestProvider) Transport() labruntime.HelperTransport { return p.connectTransport }

var testConnectTimings = MonitoredConnectTimings{Read: time.Second, Step: time.Second, Probe: time.Second,
	BusyWait: 200 * time.Millisecond, BusyGap: 5 * time.Millisecond, Limit: 4 * time.Second, Attempts: 3,
	AttemptGap: 5 * time.Millisecond}

func TestConnectMonitoredRoute(t *testing.T) {
	for _, tt := range []struct {
		name     string
		setup    func(*routeConnectTestTransport)
		before   func(*routeConnectTestTransport, string)
		wantCode string
		calls    []string
		held     bool
	}{
		{name: "unbound", calls: []string{"create", "connect", "target", "probe", "candidate", "prepare"}, held: true},
		{name: "interface four", setup: func(f *routeConnectTestTransport) { f.info.Interface = control.LabRouteProbeInterface },
			wantCode: labruntime.CodeOperationDisabled},
		{name: "missing stage", setup: func(f *routeConnectTestTransport) { f.missingExit = true }, wantCode: labruntime.CodeStageNotFound},
		{name: "wrong stage role", setup: func(f *routeConnectTestTransport) { f.wrongRole = true }, wantCode: labruntime.CodeStageNotFound},
		{name: "stage changed", before: func(f *routeConnectTestTransport, step string) {
			if step == "connect_tunnel" {
				f.mode = "changed stage"
			}
		}, wantCode: labruntime.CodeStageNotFound, calls: []string{"create"}},
		{name: "helper changed before creation", before: func(f *routeConnectTestTransport, step string) {
			if step == "create_lab" {
				f.info.HelperID = "helper_ffffffffffffffffffffffffffffffff"
			}
		}, wantCode: labruntime.CodeRuntimeUntrusted},
		{name: "helper changed before preparation", before: func(f *routeConnectTestTransport, step string) {
			if step == "reserve_ip" {
				f.info.HelperID = "helper_ffffffffffffffffffffffffffffffff"
			}
		}, wantCode: labruntime.CodeRuntimeUntrusted, calls: []string{"create", "connect"}},
		{name: "lost preparation receipt", setup: func(f *routeConnectTestTransport) { f.mode = "prepare refused" },
			wantCode: CodeLeasePreparationUnconfirmed, calls: []string{"create", "connect", "target", "probe", "candidate", "prepare"}, held: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, existing, profile, binding := newConfiguredRouteSession(t)
			if _, err := control.UpdateRuntimeState(s.DataDir, func(state *control.RuntimeState) error {
				state.RemoveBinding(profile.ID)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			f := &routeConnectTestTransport{routeRebuildTestTransport: existing}
			s.Provider = routeConnectTestProvider{s.Provider.(routeRebuildTestProvider), f}
			f.info.Interface = control.LabRouteMonitorInterface
			f.lab.State = control.LabDeleted
			if tt.setup != nil {
				tt.setup(f)
			}

			var steps []string
			report, err := s.ConnectMonitoredRoute(profile.ID, binding.RuntimeID, testConnectTimings, func(step string, mutating bool) error {
				steps = append(steps, step)
				if step != "validate" {
					unlock, err := s.LockBinding(t.Context(), profile.ID, time.Millisecond)
					if unlock != nil {
						unlock()
					}
					if labruntime.ErrorCode(err) != labruntime.CodeLabBusy {
						t.Fatalf("binding lock not held at %s: %v", step, err)
					}
				}
				if mutating != (step != "validate" && step != "read_stage") {
					t.Fatalf("incorrect mutation marker at %s", step)
				}
				if tt.before != nil {
					tt.before(f, step)
				}
				return nil
			})
			if tt.wantCode == "" {
				if err != nil || report.Prepared.Topology != control.TopologyDoubleHop ||
					report.Reservation.Owner.Namespace != rebuildNewLab || report.ActivationAllowed || report.NetworkReady {
					t.Fatalf("connect: %+v, %v", report, err)
				}
				if !slices.Equal(steps, []string{"validate", "read_stage", "create_lab", "connect_tunnel", "reserve_ip"}) {
					t.Fatalf("connect steps: %v", steps)
				}
			} else if labruntime.ErrorCode(err) != tt.wantCode {
				t.Fatalf("connect: %v, want %s", err, tt.wantCode)
			}
			if !slices.Equal(f.mutations, tt.calls) {
				t.Fatalf("helper calls %v, want %v", f.mutations, tt.calls)
			}
			items, err := s.ListReservations()
			if err != nil || (len(items.Reservations) == 1) != tt.held || len(items.Reservations) > 1 {
				t.Fatalf("journal: %+v, %v", items, err)
			}
		})
	}
}

func TestConnectMonitoredRouteExistingHold(t *testing.T) {
	s, f, profile, binding := newConfiguredRouteSession(t)
	f.info.Interface = control.LabRouteMonitorInterface
	report, err := s.PrepareMonitoredRoute(profile.ID, binding.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	f.mutations = nil
	_, err = s.ConnectMonitoredRoute(profile.ID, binding.RuntimeID, testConnectTimings, func(string, bool) error { return nil })
	if labruntime.ErrorCode(err) != CodeReservationHeld || len(f.mutations) != 0 {
		t.Fatalf("existing hold: %v, calls %v", err, f.mutations)
	}
	list, err := s.ListReservations()
	if err != nil || len(list.Reservations) != 1 || list.Reservations[0].ID != report.Reservation.ID {
		t.Fatalf("existing hold changed: %+v, %v", list, err)
	}
}

func newMonitoredConnectSession(t *testing.T) (*Session, *routeConnectTestTransport, string, string) {
	t.Helper()
	s, existing, profile, binding := newConfiguredRouteSession(t)
	if _, err := control.UpdateRuntimeState(s.DataDir, func(state *control.RuntimeState) error {
		state.RemoveBinding(profile.ID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f := &routeConnectTestTransport{routeRebuildTestTransport: existing, busy: map[string]int{}}
	s.Provider = routeConnectTestProvider{s.Provider.(routeRebuildTestProvider), f}
	f.info.Interface = control.LabRouteMonitorInterface
	f.lab.State = control.LabDeleted
	return s, f, profile.ID, binding.RuntimeID
}

func connectWithin(t *testing.T, s *Session, profileID, runtimeID string, timings MonitoredConnectTimings,
	step func(string)) error {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.Ctx = ctx
	done := make(chan error, 1)
	go func() {
		_, err := s.ConnectMonitoredRoute(profileID, runtimeID, timings, func(name string, _ bool) error {
			if step != nil {
				step(name)
			}
			return nil
		})
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		cancel()
		<-done
		t.Fatal("the monitored connect outlived its bounds")
		return nil
	}
}

func TestConnectMonitoredRouteBoundsEachStep(t *testing.T) {
	for _, tt := range []struct {
		hang     string
		from     string // the step from which the call hangs; the first call when empty
		wantCode string
		calls    []string
	}{
		{hang: "stage " + control.RouteStageRoleEntry, wantCode: labruntime.CodeRuntimeUnavailable},
		{hang: "stage " + control.RouteStageRoleExit, wantCode: labruntime.CodeRuntimeUnavailable},
		{hang: "create", wantCode: labruntime.CodeStateUncertain},
		{hang: "connect", wantCode: labruntime.CodeStateUncertain, calls: []string{"create"}},
		{hang: "info", from: "reserve_ip", wantCode: labruntime.CodeRuntimeUnavailable, calls: []string{"create", "connect"}},
		{hang: "labs", wantCode: labruntime.CodeRuntimeUnavailable, calls: []string{"create", "connect"}},
		{hang: "target", calls: []string{"create", "connect"}},
		{hang: "probe", calls: []string{"create", "connect", "target"}},
		{hang: "candidate", calls: []string{"create", "connect", "target", "probe"}},
		{hang: "prepare", wantCode: CodeLeasePreparationUnconfirmed, calls: []string{"create", "connect", "target", "probe", "candidate"}},
	} {
		t.Run(tt.hang, func(t *testing.T) {
			s, f, profileID, runtimeID := newMonitoredConnectSession(t)
			if tt.from == "" {
				f.hang = tt.hang
			}
			timings := testConnectTimings
			timings.Read, timings.Step, timings.Probe = 100*time.Millisecond, 300*time.Millisecond, 300*time.Millisecond
			err := connectWithin(t, s, profileID, runtimeID, timings, func(step string) {
				if step == tt.from {
					f.hang = tt.hang
				}
			})
			if err == nil || (tt.wantCode != "" && labruntime.ErrorCode(err) != tt.wantCode) || !slices.Equal(f.mutations, tt.calls) {
				t.Fatalf("connect: %v, calls %v", err, f.mutations)
			}
			s.Ctx = t.Context()
			unlock, err := s.LockBinding(t.Context(), profileID, time.Millisecond)
			if err != nil {
				t.Fatalf("the binding lock outlived the connect: %v", err)
			}
			unlock()
		})
	}
}

func TestConnectMonitoredRouteRetriesLabBusy(t *testing.T) {
	for _, tt := range []struct {
		name     string
		busy     map[string]int
		wantCode string
		calls    []string
	}{
		{name: "create", busy: map[string]int{"create": 2}, calls: []string{"create", "connect", "target", "probe", "candidate", "prepare"}},
		{name: "connect", busy: map[string]int{"connect": 2}, calls: []string{"create", "connect", "target", "probe", "candidate", "prepare"}},
		{name: "slots full", busy: map[string]int{"create": 1 << 20}, wantCode: labruntime.CodeLabBusy},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, f, profileID, runtimeID := newMonitoredConnectSession(t)
			f.busy = tt.busy
			err := connectWithin(t, s, profileID, runtimeID, testConnectTimings, nil)
			if labruntime.ErrorCode(err) != tt.wantCode && (tt.wantCode != "" || err != nil) || !slices.Equal(f.mutations, tt.calls) {
				t.Fatalf("connect: %v, calls %v", err, f.mutations)
			}
		})
	}
}

// Each helper call has its own bound: calls that together outlast one bound all finish.
func TestConnectMonitoredRouteBoundsEachCallAlone(t *testing.T) {
	s, f, profileID, runtimeID := newMonitoredConnectSession(t)
	timings := testConnectTimings
	timings.Read, timings.Step = 800*time.Millisecond, time.Second
	f.delay = map[string]time.Duration{
		"stage " + control.RouteStageRoleEntry: 450 * time.Millisecond,
		"stage " + control.RouteStageRoleExit:  450 * time.Millisecond,
		"probe":                                600 * time.Millisecond,
		"candidate":                            600 * time.Millisecond,
		"prepare":                              600 * time.Millisecond,
	}
	err := connectWithin(t, s, profileID, runtimeID, timings, nil)
	if err != nil || !slices.Equal(f.mutations, []string{"create", "connect", "target", "probe", "candidate", "prepare"}) {
		t.Fatalf("connect: %v, calls %v", err, f.mutations)
	}
}

func TestConnectMonitoredRouteRetriesAFaultedProbe(t *testing.T) {
	attempt := []string{"create", "connect", "target", "probe"}
	for _, tt := range []struct {
		name     string
		faults   int
		wantCode string
		calls    [][]string
	}{
		{name: "once", faults: 1, calls: [][]string{attempt, {"delete"}, attempt, {"candidate", "prepare"}}},
		{name: "twice", faults: 2, calls: [][]string{attempt, {"delete"}, attempt, {"delete"}, attempt, {"candidate", "prepare"}}},
		{name: "every attempt", faults: 3, wantCode: labruntime.CodeLabFaulted,
			calls: [][]string{attempt, {"delete"}, attempt, {"delete"}, attempt}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, f, profileID, runtimeID := newMonitoredConnectSession(t)
			f.faults = tt.faults
			steps := []string{}
			err := connectWithin(t, s, profileID, runtimeID, testConnectTimings, func(step string) { steps = append(steps, step) })
			if labruntime.ErrorCode(err) != tt.wantCode && (tt.wantCode != "" || err != nil) || !slices.Equal(f.mutations, slices.Concat(tt.calls...)) {
				t.Fatalf("connect: %v, calls %v", err, f.mutations)
			}
			if deletes := slices.Index(steps, "delete_lab"); tt.faults > 0 && deletes < 0 {
				t.Fatalf("the cleanup between attempts was not recorded: %v", steps)
			}
		})
	}
}

func TestConnectMonitoredRouteRetriesNothingElse(t *testing.T) {
	s, f, profileID, runtimeID := newMonitoredConnectSession(t)
	f.mode = "connect failure"
	err := connectWithin(t, s, profileID, runtimeID, testConnectTimings, nil)
	if labruntime.ErrorCode(err) != labruntime.CodeLabFaulted || !slices.Equal(f.mutations, []string{"create", "connect"}) {
		t.Fatalf("connect: %v, calls %v", err, f.mutations)
	}
}

func TestConnectMonitoredRouteGivesTheProbeItsOwnBound(t *testing.T) {
	s, f, profileID, runtimeID := newMonitoredConnectSession(t)
	f.delay = map[string]time.Duration{"probe": 250 * time.Millisecond}
	timings := testConnectTimings
	timings.Step, timings.Probe = 150*time.Millisecond, 600*time.Millisecond
	if err := connectWithin(t, s, profileID, runtimeID, timings, nil); err != nil {
		t.Fatalf("a probe within its own bound was cut: %v, calls %v", err, f.mutations)
	}
}

func TestConnectMonitoredRouteEndsAtItsLimit(t *testing.T) {
	s, f, profileID, runtimeID := newMonitoredConnectSession(t)
	f.delay = map[string]time.Duration{"create": 200 * time.Millisecond, "connect": 200 * time.Millisecond,
		"probe": 200 * time.Millisecond}
	timings := testConnectTimings
	timings.Limit = 300 * time.Millisecond
	started := time.Now()
	if err := connectWithin(t, s, profileID, runtimeID, timings, nil); err == nil || time.Since(started) > 2*time.Second {
		t.Fatalf("connect after %v: %v, calls %v", time.Since(started), err, f.mutations)
	}
	s.Ctx = t.Context()
	unlock, err := s.LockBinding(t.Context(), profileID, time.Millisecond)
	if err != nil {
		t.Fatalf("the binding lock outlived the connect: %v", err)
	}
	unlock()
}
