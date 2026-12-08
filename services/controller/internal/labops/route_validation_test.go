//go:build windows || linux || darwin

package labops

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func TestRouteValidationPreparationGuards(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*routeRebuildTestTransport)
		code string
	}{
		{"old helper", func(f *routeRebuildTestTransport) { f.info.Interface = control.LabRouteProbeInterface }, labruntime.CodeOperationDisabled},
		{"duplicate labs", func(f *routeRebuildTestTransport) { f.duplicate = true }, labruntime.CodeStateUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, profile, binding := newConfiguredRouteSession(t)
			f.info.Interface = control.LabRouteMonitorInterface
			tc.edit(f)
			_, err := s.PrepareMonitoredRoute(profile.ID, binding.Namespace)
			if err == nil || labruntime.ErrorCode(err) != tc.code || len(f.mutations) != 0 {
				t.Fatalf("prepare: %v, helper calls %v", err, f.mutations)
			}
		})
	}
}

func TestRouteMonitorStatus(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*routeRebuildTestTransport)
		code string
	}{
		{"healthy", func(*routeRebuildTestTransport) {}, ""},
		{"faulted without releasing", func(f *routeRebuildTestTransport) {
			f.lease.Healthy, f.lease.Prepared = false, false
			f.lease.AuthorityID, f.lease.ReservationID = "", ""
		}, ""},
		{"different reservation", func(f *routeRebuildTestTransport) {
			f.lease.ReservationID = "reservation_ffffffffffffffffffffffffffffffff"
		}, labruntime.CodeOwnershipMismatch},
		{"restart during read", func(f *routeRebuildTestTransport) {
			f.onLease = func() { f.info.HelperID = "helper_ffffffffffffffffffffffffffffffff" }
		}, labruntime.CodeRuntimeUntrusted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, profile, binding := newConfiguredRouteSession(t)
			f.info.Interface = control.LabRouteMonitorInterface
			report, err := s.PrepareMonitoredRoute(profile.ID, binding.Namespace)
			if err != nil {
				t.Fatal(err)
			}
			f.mutations = nil
			f.lease = control.LabLeaseInfo{ProfileID: profile.ID, Namespace: binding.Namespace, Topology: control.TopologyDoubleHop,
				AuthorityID: report.AuthorityID, ReservationID: report.Reservation.ID, Prepared: true, Healthy: true}
			tc.edit(f)
			status, err := s.ReadRouteMonitorStatus(report.Reservation.ID)
			if tc.code == "" {
				if err != nil || status.Lease != f.lease || status.Reservation.ID != report.Reservation.ID ||
					status.ReadAt.IsZero() || status.ActivationAllowed || status.NetworkReady {
					t.Fatalf("status: %+v, %v", status, err)
				}
			} else if err == nil || labruntime.ErrorCode(err) != tc.code {
				t.Fatalf("status: %+v, %v, expected %s", status, err, tc.code)
			}
			listed, err := s.ListReservations()
			if err != nil || len(listed.Reservations) != 1 || !slices.Equal(f.mutations, []string{"lease"}) {
				t.Fatalf("status changed reservations or contacted a probe: %+v, %v, %v", listed.Reservations, err, f.mutations)
			}
		})
	}
}

func TestRouteRebuildOnce(t *testing.T) {
	for _, mode := range []string{"success", "changed exit", "lost receipt"} {
		t.Run(mode, func(t *testing.T) {
			s, f, plan, authority := newRouteRebuildSession(t)
			f.mode = mode
			if _, err := s.RebuildRouteOnce(plan.reservationID, stageID, stageID); !errors.Is(err, control.ErrValidation) || len(f.mutations) != 0 {
				t.Fatalf("duplicate stages: %v, %v", err, f.mutations)
			}
			result, err := s.RebuildRouteOnce(plan.reservationID, stageID, rebuildExitStage)
			items, listErr := authority.List()
			if listErr != nil {
				t.Fatal(listErr)
			}
			steps := []string{"revoke", "delete", "create", "connect", "target", "probe", "candidate"}
			switch mode {
			case "success":
				if err != nil || result.State != "reserved" || result.PreparedLease.ReservationID != "" || result.ActivationAllowed ||
					result.NetworkReady || len(items) != 1 || items[0].Owner.TunnelGeneration != rebuildNewGen {
					t.Fatalf("rebuild: %+v, %+v, %v", result, items, err)
				}
			case "changed exit":
				steps = steps[:6]
				if !errors.Is(err, ErrAddressChanged) || len(items) != 0 || !strings.Contains(err.Error(), rebuildNewLab) {
					t.Fatalf("same-IP refusal: %+v, %v", items, err)
				}
			case "lost receipt":
				steps = steps[:1]
				if err == nil || len(items) != 1 || items[0].ID != plan.reservationID {
					t.Fatalf("unconfirmed retirement lost the hold: %+v, %v", items, err)
				}
			}
			if !slices.Equal(steps, f.mutations) {
				t.Fatalf("rebuild performed unexpected operations: %v", f.mutations)
			}
		})
	}
}
