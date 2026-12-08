//go:build windows || linux || darwin

package labops

import (
	"context"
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
}

func (f *routeConnectTestTransport) RouteStageInfo(ctx context.Context, profileID, role string) (control.LabStageInfo, error) {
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
			report, err := s.ConnectMonitoredRoute(profile.ID, binding.RuntimeID, func(step string, mutating bool) error {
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
	_, err = s.ConnectMonitoredRoute(profile.ID, binding.RuntimeID, func(string, bool) error { return nil })
	if labruntime.ErrorCode(err) != CodeReservationHeld || len(f.mutations) != 0 {
		t.Fatalf("existing hold: %v, calls %v", err, f.mutations)
	}
	list, err := s.ListReservations()
	if err != nil || len(list.Reservations) != 1 || list.Reservations[0].ID != report.Reservation.ID {
		t.Fatalf("existing hold changed: %+v, %v", list, err)
	}
}
