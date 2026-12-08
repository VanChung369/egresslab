//go:build windows || linux || darwin

package labops

import (
	"testing"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func TestRequireRouteTraffic(t *testing.T) {
	for _, tt := range []struct {
		name string
		edit func(*routeRebuildTestTransport)
		code string
	}{
		{"healthy provisioned route", func(*routeRebuildTestTransport) {}, ""},
		{"monitor only", func(f *routeRebuildTestTransport) { f.info.Interface = control.LabRouteMonitorInterface },
			labruntime.CodeOperationDisabled},
		{"unhealthy", func(f *routeRebuildTestTransport) { f.lease.Healthy = false },
			CodeLeasePreparationUnconfirmed},
		{"wrong hold", func(f *routeRebuildTestTransport) {
			f.lease.ReservationID = "reservation_ffffffffffffffffffffffffffffffff"
		},
			labruntime.CodeOwnershipMismatch},
		{"helper restarted", func(f *routeRebuildTestTransport) {
			f.onLease = func() { f.info.HelperID = "helper_ffffffffffffffffffffffffffffffff" }
		}, labruntime.CodeRuntimeUntrusted},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, f, profile, binding := newConfiguredRouteSession(t)
			f.info.Interface = control.LabRouteTrafficInterface
			report, err := s.PrepareMonitoredRoute(profile.ID, binding.Namespace)
			if err != nil {
				t.Fatal(err)
			}
			f.lease = control.LabLeaseInfo{ProfileID: profile.ID, Namespace: binding.Namespace, Topology: control.TopologyDoubleHop,
				AuthorityID: report.AuthorityID, ReservationID: report.Reservation.ID, Prepared: true, Healthy: true}
			f.mutations = nil
			tt.edit(f)
			status, err := s.RequireRouteTraffic(report.Reservation.ID)
			if tt.code == "" {
				if err != nil || status.Reservation.ID != report.Reservation.ID ||
					status.Reservation.Owner != report.Reservation.Owner ||
					status.Reservation.IPv4 != report.Reservation.IPv4 || status.Lease != f.lease {
					t.Fatalf("route preflight did not return the prepared reservation: %v", err)
				}
			} else if err == nil || labruntime.ErrorCode(err) != tt.code {
				t.Fatalf("route preflight: %v, want %s", err, tt.code)
			}
			if len(f.mutations) != 1 || f.mutations[0] != "lease" {
				t.Fatalf("preflight changed the route or ran a probe: %v", f.mutations)
			}
		})
	}
}

func TestValidateRouteTrafficProfileRejectsBindingChange(t *testing.T) {
	s, f, profile, binding := newConfiguredRouteSession(t)
	f.info.Interface = control.LabRouteTrafficInterface
	report, err := s.PrepareMonitoredRoute(profile.ID, binding.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateRouteTrafficProfile(s.DataDir, report.Reservation.Owner); err != nil {
		t.Fatal(err)
	}
	binding.Namespace = rebuildNewLab
	bindForStage(t, s.DataDir, binding)
	if err := ValidateRouteTrafficProfile(s.DataDir, report.Reservation.Owner); labruntime.ErrorCode(err) != labruntime.CodeOwnershipMismatch {
		t.Fatalf("changed binding: %v", err)
	}
}
