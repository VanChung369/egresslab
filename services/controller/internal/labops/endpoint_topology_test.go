//go:build windows || linux || darwin

package labops

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func TestDesktopDoubleHopEndpointPlan(t *testing.T) {
	s, f, profile, binding := newConfiguredRouteSession(t)
	f.info.Interface = control.LabRouteTrafficInterface
	report, err := s.PrepareMonitoredRoute(profile.ID, binding.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	store, err := control.NewStore(filepath.Join(s.DataDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	authority, _, err := s.OpenReservationAuthority()
	if err != nil {
		t.Fatal(err)
	}
	f.lease = control.LabLeaseInfo{ProfileID: profile.ID, Namespace: binding.Namespace, Topology: control.TopologyDoubleHop,
		AuthorityID: authority.Info().ID, ReservationID: report.Reservation.ID, Prepared: true, Healthy: true}
	for i, protocol := range []string{control.ProxyProtocolSOCKS5, control.ProxyProtocolHTTPConnect} {
		endpoint, err := store.CreateEndpoint("Route "+protocol, protocol, profile.ID, 18080+i)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := ReadDesktopEndpointPlan(s.DataDir, endpoint.ID, authority)
		if err != nil || !plan.DoubleHop || plan.Protocol != protocol || plan.Owner != report.Reservation.Owner ||
			plan.ReservationID != report.Reservation.ID {
			t.Fatalf("endpoint plan: %+v %v", plan, err)
		}
		live, err := s.EndpointLive(endpoint.ID, plan, authority)
		if err != nil || live.Route.MinimumHelperInterface != control.LabRouteTrafficInterface {
			t.Fatalf("endpoint live lost the interface 6 requirement: %v", err)
		}
		if _, err := ReadEndpointPlan(s.DataDir, endpoint.ID, authority); labruntime.ErrorCode(err) != CodeRouteUnsupported {
			t.Fatalf("legacy reader admitted Double-hop: %v", err)
		}
		changed := plan
		changed.Owner.TunnelGeneration = rebuildNewGen
		if _, err := s.EndpointLive(endpoint.ID, changed, authority); labruntime.ErrorCode(err) != labruntime.CodeOwnershipMismatch {
			t.Fatalf("live accepted a mismatched hold: %v", err)
		}
		s.LeaseBusyGap = time.Millisecond
		calls := 0
		f.leaseErr = labruntime.Errorf(labruntime.CodeLabBusy, "occupied by a traffic window")
		f.onLease = func() {
			calls++
			if calls == 2 {
				f.leaseErr = nil
			}
		}
		if err := s.RequireEndpointTraffic(t.Context(), plan, authority, false); err != nil || calls != 2 {
			t.Fatalf("contention preflight: %v, %d reads", err, calls)
		}
		f.leaseErr = labruntime.Errorf(labruntime.CodeOwnershipMismatch, "lease belongs to another hold")
		if err := s.RequireEndpointTraffic(t.Context(), plan, authority, false); labruntime.ErrorCode(err) != labruntime.CodeOwnershipMismatch || calls != 3 {
			t.Fatalf("ownership mismatch preflight: %v, %d reads", err, calls)
		}
	}
}

func TestRequireEndpointTrafficBusyWait(t *testing.T) {
	for _, tt := range []struct {
		name     string
		busy     bool
		slow     time.Duration
		wantCode string
	}{
		{name: "busy past its wait", busy: true, wantCode: labruntime.CodeLabBusy},
		{name: "a passing read ends after the wait", slow: 150 * time.Millisecond},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, f, profile, binding := newConfiguredRouteSession(t)
			f.info.Interface = control.LabRouteTrafficInterface
			report, err := s.PrepareMonitoredRoute(profile.ID, binding.Namespace)
			if err != nil {
				t.Fatal(err)
			}
			store, err := control.NewStore(filepath.Join(s.DataDir, "state.json"))
			if err != nil {
				t.Fatal(err)
			}
			authority, _, err := s.OpenReservationAuthority()
			if err != nil {
				t.Fatal(err)
			}
			endpoint, err := store.CreateEndpoint("Route", control.ProxyProtocolSOCKS5, profile.ID, 18080)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := ReadDesktopEndpointPlan(s.DataDir, endpoint.ID, authority)
			if err != nil {
				t.Fatal(err)
			}
			f.lease = control.LabLeaseInfo{ProfileID: profile.ID, Namespace: binding.Namespace, Topology: control.TopologyDoubleHop,
				AuthorityID: authority.Info().ID, ReservationID: report.Reservation.ID, Prepared: true, Healthy: true}
			s.LeaseBusyWait, s.LeaseBusyGap = 100*time.Millisecond, 5*time.Millisecond
			if tt.busy {
				f.leaseErr = labruntime.Errorf(labruntime.CodeLabBusy, "occupied by a traffic window")
			}
			f.onLease = func() { time.Sleep(tt.slow) }
			err = s.RequireEndpointTraffic(t.Context(), plan, authority, false)
			if tt.wantCode == "" && err != nil || tt.wantCode != "" && labruntime.ErrorCode(err) != tt.wantCode {
				t.Fatalf("traffic check: %v, want %q", err, tt.wantCode)
			}
		})
	}
}

func TestRequireEndpointTrafficRetriesWithinItsBusyWait(t *testing.T) {
	s, f, profile, binding := newConfiguredRouteSession(t)
	f.info.Interface = control.LabRouteTrafficInterface
	if _, err := s.PrepareMonitoredRoute(profile.ID, binding.Namespace); err != nil {
		t.Fatal(err)
	}
	store, err := control.NewStore(filepath.Join(s.DataDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	authority, _, err := s.OpenReservationAuthority()
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := store.CreateEndpoint("Route", control.ProxyProtocolSOCKS5, profile.ID, 18080)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := ReadDesktopEndpointPlan(s.DataDir, endpoint.ID, authority)
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	f.leaseWait = func(ctx context.Context) error {
		if reads++; reads == 1 {
			return labruntime.Errorf(labruntime.CodeLabBusy, "occupied by a traffic window")
		}
		<-ctx.Done()
		return labruntime.Errorf(labruntime.CodeRuntimeUnavailable, "helperctl killed: "+ctx.Err().Error())
	}
	s.LeaseBusyWait, s.LeaseBusyGap = 200*time.Millisecond, 5*time.Millisecond
	started := time.Now()
	err = s.RequireEndpointTraffic(t.Context(), plan, authority, false)
	if labruntime.ErrorCode(err) != labruntime.CodeLabBusy || time.Since(started) > 2*time.Second {
		t.Fatalf("a retry outlived the busy wait: %v after %v", err, time.Since(started))
	}
}

func TestDoubleHopEndpointRejectsSingleHopRecoveryBeforeRelease(t *testing.T) {
	// An incomplete recovery has no Session. Its guard must run before it can read or release anything.
	var recovery Recovery
	plan := EndpointPlan{EndpointRoute: EndpointRoute{DoubleHop: true}}
	var stop *RecoveryStop
	if err := recovery.Run(t.Context(), &EndpointLive{Plan: plan}); !errors.As(err, &stop) {
		t.Fatalf("recovery did not stop at topology guard: %v", err)
	}
	single := plan.EndpointRoute
	single.DoubleHop = false
	if SameServedEndpoint(single, plan.EndpointRoute) {
		t.Fatal("recovery accepted topology change")
	}
}
