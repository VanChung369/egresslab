//go:build linux

package helperipc

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

type routeMonitorTestBackend func(context.Context, string, string, netip.Addr, *MonitorTrafficOverlay) (MultiProbeObservation, error)

func (b routeMonitorTestBackend) ProbeMonitoredRouteExit(ctx context.Context, namespace, generation string,
	expectedIP netip.Addr, overlay *MonitorTrafficOverlay,
) (MultiProbeObservation, error) {
	return b(ctx, namespace, generation, expectedIP, overlay)
}

func TestRouteMonitorExplicitProvisioning(t *testing.T) {
	f, generation := newGenerationProbeFixture(t)
	backend := struct {
		*fakeGenerationProbeBackend
		routeProbeTestBackend
		routeMonitorTestBackend
	}{fakeGenerationProbeBackend: generation}
	routeProbeOnly, err := NewRouteProbeLifecycleWithSlots(f.backend, backend, backend, 2)
	if err != nil || routeProbeOnly.routeMonitorEnabled() {
		t.Fatalf("the route probe constructor enabled monitoring: %v", err)
	}
	enabled, err := NewRouteMonitorLifecycleWithSlots(f.backend, backend, backend, backend, 2)
	if err != nil || !enabled.routeMonitorEnabled() {
		t.Fatalf("explicit monitor provisioning failed: %v", err)
	}
	if _, err := NewRouteMonitorLifecycleWithSlots(f.backend, backend, backend, nil, 2); err == nil {
		t.Fatal("accepted a nil monitor dependency")
	}
}

func TestRouteMonitorInterfaceAdvertisement(t *testing.T) {
	for _, tt := range []struct {
		name  string
		level int
	}{
		{"default", HelperInterface},
		{"combined evidence", RouteProbeInterface},
		{"monitored lease", RouteMonitorInterface},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, generation := newGenerationProbeFixture(t)
			backend := struct {
				*fakeGenerationProbeBackend
				routeProbeTestBackend
				routeMonitorTestBackend
			}{fakeGenerationProbeBackend: generation}

			var err error
			switch tt.level {
			case HelperInterface:
				f.labs, err = NewGenerationProbeLifecycleWithSlots(f.backend, backend, 2)
			case RouteProbeInterface:
				f.labs, err = NewRouteProbeLifecycleWithSlots(f.backend, backend, backend, 2)
			case RouteMonitorInterface:
				f.labs, err = NewRouteMonitorLifecycleWithSlots(f.backend, backend, backend, backend, 2)
			}
			if err != nil {
				t.Fatal(err)
			}
			socket := serveCandidateTest(t, f)
			response := rawRequest(t, socket, Request{Version: Version, Operation: OpHelperInfo})
			if !response.OK || response.Info == nil || response.Info.Interface != tt.level {
				t.Fatalf("expected interface %d: %+v", tt.level, response.Info)
			}
		})
	}
}

func newRouteMonitorCandidateFixture(t *testing.T, monitor RouteMonitorTunnelBackend) (*tunnelFixture, *routeIPCBackend, Request) {
	t.Helper()
	f, backend, lab := configureRouteIPCFixture(t)
	template, _, _ := routeProbeEvidenceFixture(t)
	f.labs.routeProbes = routeProbeTestBackend(func(_ context.Context, _, generation string) (MultiProbeObservation, MultiProbeObservation, error) {
		entry, exit := routeProbeAttemptObservations(template, generation, time.Now().UTC())
		return entry, exit, nil
	})
	f.labs.routeMonitor = monitor
	probe := routeProbeRequest(t, f, lab, backend.generation)
	info, err := f.labs.executeRouteProbe(context.Background(), probe, f.verifier)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := helperauth.NewReserveRouteEgressCandidateIntent(lab.ProfileID, lab.Namespace, backend.pin.String(),
		info.TunnelGeneration, info.AttemptNonce)
	if err != nil {
		t.Fatal(err)
	}
	candidate, err := runCandidateRequest(f, f.mint(intent))
	if err != nil {
		t.Fatal(err)
	}
	intent, err = prepareLeaseIntent(candidate, testLeaseAuthority, testLeaseReservation)
	if err != nil {
		t.Fatal(err)
	}
	return f, backend, f.mint(intent)
}

func newPreparedRouteMonitorFixture(t *testing.T, monitor RouteMonitorTunnelBackend) (*tunnelFixture, *routeIPCBackend, Request) {
	t.Helper()
	f, backend, req := newRouteMonitorCandidateFixture(t, monitor)
	state := f.labs.tunnelStates.current()
	evidence := state.localCandidate.evidence
	if _, err := runPrepareLease(f, req); err != nil {
		t.Fatal(err)
	}
	lease := state.preparedLease
	if lease.evidence != evidence || lease.monitor.observedAt != evidence.observedAt ||
		lease.monitor.checkedAt != evidence.recordedAt || lease.monitor.expiresAt != evidence.expiresAt {
		t.Fatal("preparation changed the initial evidence or health lifetime")
	}
	return f, backend, req
}

func TestRouteMonitorPreparationIPC(t *testing.T) {
	monitor := routeMonitorTestBackend(func(context.Context, string, string, netip.Addr, *MonitorTrafficOverlay) (MultiProbeObservation, error) {
		t.Error("a preparation or lease read unexpectedly ran the monitor")
		return MultiProbeObservation{}, errLabInvalid
	})
	f, _, prepare := newRouteMonitorCandidateFixture(t, monitor)
	socket := serveCandidateTest(t, f)
	profile, namespace := prepare.Intent.ProfileID, prepare.Intent.Namespace
	ctx := t.Context()

	response, err := PrepareEgressLease(ctx, socket, profile, namespace, *prepare.Capability)
	if err != nil || response.NetworkReady || response.PreparedLease == nil ||
		response.PreparedLease.Topology != LabDoubleHop || response.PreparedLease.Policy != helperauth.OpPermitRouteProbe {
		t.Fatalf("invalid monitored lease receipt: %+v %v", response, err)
	}
	status, err := ReadLeaseInfo(ctx, socket, profile, namespace)
	if err != nil || status.NetworkReady || status.Lease == nil || !status.Lease.Prepared || !status.Lease.Healthy ||
		status.Lease.Topology != LabDoubleHop || status.Lease.ReservationID != response.PreparedLease.ReservationID {
		t.Fatalf("invalid monitored lease status: %+v %v", status, err)
	}

	revoke := revokeRequest(t, f, prepare)
	retired, err := RevokeEgressLease(ctx, socket, profile, namespace, *revoke.Capability)
	if err != nil || retired.RevokedLease == nil || !retired.RevokedLease.GenerationRetired ||
		retired.RevokedLease.Intent.TunnelGeneration != prepare.Intent.TunnelGeneration {
		t.Fatalf("invalid route retirement receipt: %+v %v", retired, err)
	}
}

func TestRouteMonitorRenewsHealthOnly(t *testing.T) {
	template, _, _ := routeProbeEvidenceFixture(t)
	calls := 0
	var expectedNamespace string
	monitor := routeMonitorTestBackend(func(ctx context.Context, namespace, generation string, expectedIP netip.Addr,
		overlay *MonitorTrafficOverlay,
	) (MultiProbeObservation, error) {
		calls++
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > egressMonitorBudget || namespace != expectedNamespace || overlay != nil ||
			expectedIP != template.Exit.IPv4 {
			t.Fatalf("route monitor received an incorrect admission: %s, %v, %v", namespace, expectedIP, overlay)
		}
		_, exit := routeProbeAttemptObservations(template, generation, time.Now().UTC())
		return exit, nil
	})
	f, backend, _ := newPreparedRouteMonitorFixture(t, monitor)
	state := f.labs.tunnelStates.current()
	expectedNamespace = state.namespace
	p := state.preparedLease
	info, evidence := p.info, p.evidence
	p.monitor.checkedAt = p.monitor.checkedAt.Add(-egressMonitorInterval)
	p.monitor.expiresAt = p.monitor.expiresAt.Add(-egressMonitorInterval)
	health, legacyCalls := p.monitor, backend.calls

	renewed, err := f.labs.monitorProfilePreparedOnce(context.Background(), state)
	if err != nil || renewed == nil || calls != 1 || backend.calls != legacyCalls ||
		p.info != info || p.evidence != evidence || !p.monitor.fresh(time.Now()) || !p.monitor.expiresAt.After(health.expiresAt) {
		t.Fatalf("monitor failed to renew only health: %v", err)
	}
}

func TestRouteMonitorFailure(t *testing.T) {
	for _, mode := range []string{
		"changed exit", "wrong generation", "backend generation contradiction", "missing source", "backend failure",
		"cleanup uncertain", "unavailable monitor", "source unanswered", "clock at publication", "expired at publication",
	} {
		t.Run(mode, func(t *testing.T) {
			template, _, _ := routeProbeEvidenceFixture(t)
			calls := 0
			monitor := routeMonitorTestBackend(func(_ context.Context, _, generation string, _ netip.Addr,
				_ *MonitorTrafficOverlay,
			) (MultiProbeObservation, error) {
				calls++
				_, exit := routeProbeAttemptObservations(template, generation, time.Now().UTC())
				switch mode {
				case "changed exit":
					exit.IPv4 = netip.MustParseAddr("8.8.8.8")
					for i := range exit.Sources {
						exit.Sources[i].IPv4 = exit.IPv4
					}
				case "wrong generation":
					exit.TunnelGeneration = ipcGenerationB
				case "backend generation contradiction":
					return MultiProbeObservation{}, errors.Join(ErrRouteMonitorGenerationMismatch, ErrProbeSourceUnavailable)
				case "missing source":
					exit.Sources = exit.Sources[:1]
				case "backend failure", "cleanup uncertain":
					return MultiProbeObservation{}, errors.New("injected monitor failure")
				case "source unanswered":
					return MultiProbeObservation{}, ErrProbeSourceUnavailable
				}
				return exit, nil
			})
			f, backend, preparation := newPreparedRouteMonitorFixture(t, monitor)
			state := f.labs.tunnelStates.current()
			p := state.preparedLease
			p.monitor.checkedAt = p.monitor.checkedAt.Add(-egressMonitorInterval)
			checks := 0
			switch mode {
			case "cleanup uncertain":
				backend.cleanupErr = errors.New("injected cleanup uncertainty")
			case "unavailable monitor":
				f.labs.routeMonitor = nil
			case "clock at publication":
				f.labs.clockStable = func(time.Time, time.Time) bool {
					checks++
					return checks != 4
				}
			case "expired at publication":
				p.monitor.expiresAt = time.Now().Add(150 * time.Millisecond)
				f.labs.clockStable = func(time.Time, time.Time) bool {
					checks++
					if checks == 3 {
						time.Sleep(time.Until(p.monitor.expiresAt) + time.Millisecond)
					}
					return true
				}
			}
			health, legacyCalls := p.monitor, backend.calls
			renewed, err := f.labs.monitorProfilePreparedOnce(context.Background(), state)
			if renewed != nil || backend.calls != legacyCalls {
				t.Fatalf("failure renewed health or used the legacy probe: %v", err)
			}
			switch mode {
			case "source unanswered":
				recheck := p.monitor.recheckAt
				if err != nil || !recheck.After(time.Now()) || time.Until(recheck) > egressMonitorRecheck ||
					state.preparedLease != p || calls != 1 {
					t.Fatalf("unanswered check did not preserve and reschedule health: %v", err)
				}
				health.recheckAt = recheck
			case "clock at publication":
				if !errors.Is(err, errClockStepped) || state.preparedLease != p || calls != 1 {
					t.Fatalf("clock step at publication was accepted: %v", err)
				}
			case "expired at publication":
				if !errors.Is(err, errEvidenceUnavailable) || state.preparedLease != p || calls != 1 {
					t.Fatalf("expired health was renewed at publication: %v", err)
				}
			default:
				if err == nil || state.preparedLease != nil || (mode == "unavailable monitor") != (calls == 0) {
					t.Fatalf("failed monitor kept authorization: %v", err)
				}
			}
			if p.monitor != health {
				t.Fatalf("failure changed the previous health: %v", err)
			}
			record := f.labs.candidateRetirementSnapshot(preparation.Intent.ReservationNonce)
			if record == nil || record.candidate.TunnelGeneration != ipcGenerationA {
				t.Fatal("lost the route's retirement record")
			}
			switch mode {
			case "wrong generation", "backend generation contradiction":
				if record.retired {
					t.Fatal("a contradicted generation was retired")
				}
				if receipt, err := runRevokeLease(f, revokeRequest(t, f, preparation)); err == nil || receipt.GenerationRetired {
					t.Fatalf("retry retired a contradicted generation: %+v %v", receipt, err)
				}
			case "cleanup uncertain":
				if record.retired {
					t.Fatal("uncertain cleanup retired the route")
				}
			}
		})
	}
}

func TestRouteMonitorRefusesApplicationTraffic(t *testing.T) {
	monitor := routeMonitorTestBackend(func(context.Context, string, string, netip.Addr, *MonitorTrafficOverlay) (MultiProbeObservation, error) {
		t.Error("a traffic request ran the monitor")
		return MultiProbeObservation{}, errLabInvalid
	})
	f, _, req := newPreparedRouteMonitorFixture(t, monitor)
	state := f.labs.tunnelStates.current()
	p := state.preparedLease
	ctx := context.Background()
	if err := f.labs.WithPreparedTrafficWindow(ctx, p.info.ReservationID, 1001, func(context.Context) error {
		t.Error("a route admitted a traffic window")
		return nil
	}); !errors.Is(err, errLabUnavailable) {
		t.Fatalf("route traffic window was not refused: %v", err)
	}
	proxyReq := profileProxyRequest(t, f, *req.Intent)
	plane, err := f.labs.joinProxyPlane(ctx, proxyReq, proxyKeeper{uid: 1001, verifier: f.verifier})
	if !errors.Is(err, errLabUnavailable) || plane != nil || state.proxyPlane.Load() != nil || state.preparedLease != p {
		t.Fatalf("route published a proxy plane or lost its prepared state: %v", err)
	}
}

func TestRouteRebuildRetirementFromFaultedLab(t *testing.T) {
	monitor := routeMonitorTestBackend(func(context.Context, string, string, netip.Addr, *MonitorTrafficOverlay) (MultiProbeObservation, error) {
		return MultiProbeObservation{}, errors.New("injected route fault")
	})
	f, _, preparation := newPreparedRouteMonitorFixture(t, monitor)
	state := f.labs.tunnelStates.current()
	state.preparedLease.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)
	if _, err := f.labs.monitorProfilePreparedOnce(t.Context(), state); !errors.Is(err, errLabFaulted) {
		t.Fatalf("faulted route could not be retired: %v", err)
	}
	faulted := f.labs.labs.peek(preparation.Intent.ProfileID)
	if faulted.State != LabFaulted || faulted.Topology != LabDoubleHop || state.preparedLease != nil {
		t.Fatalf("faulted route lost its topology or kept authorization: %+v", faulted)
	}
	revoke := revokeRequest(t, f, preparation)
	receipt, err := runRevokeLease(f, revoke)
	if err != nil || !receipt.GenerationRetired || receipt.Intent.TunnelGeneration != ipcGenerationA {
		t.Fatalf("confirmed route retirement did not yield a receipt: %+v %v", receipt, err)
	}
}

func TestRouteMonitorMixedTopology(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entered := make(chan struct{})
	release := make(chan struct{})
	monitor := routeMonitorTestBackend(func(ctx context.Context, _, _ string, _ netip.Addr, _ *MonitorTrafficOverlay) (MultiProbeObservation, error) {
		close(entered)
		select {
		case <-release:
			return MultiProbeObservation{}, errors.New("injected route-only failure")
		case <-ctx.Done():
			return MultiProbeObservation{}, ctx.Err()
		}
	})
	f, routeBackend, req := newPreparedRouteMonitorFixture(t, monitor)
	route := f.labs.tunnelStates.current()
	f.labs.tunnelStates.maxSlots = 4
	other := f.createLab(t, tunnelTestProfile)
	single := newMultiProfileTestTunnel(netip.MustParseAddr("8.8.8.8"))
	backend := &multiProfileTestBackend{byNamespace: map[string]*fakeTrafficWindowBackend{
		route.namespace: {fakeGenerationProbeBackend: routeBackend.fakeGenerationProbeBackend},
		other.Namespace: single,
	}}
	f.labs.tunnels, f.labs.generationProbes, f.labs.multiProbes = backend, backend, backend
	if _, err := f.execute(f.connectRequestFor(other)); err != nil {
		t.Fatal(err)
	}
	single.generation = ipcGenerationB
	lease := prepareIsolationLease(t, f, backend, other, isolationReservationB)
	makeMonitorDue(lease)
	p := lease.state.preparedLease
	before := p.monitor
	route.preparedLease.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)
	legacyCalls := routeBackend.calls
	var scheduler egressMonitorScheduler
	defer func() { cancel(); scheduler.wait() }()
	results := make(chan monitorTestResult, 2)
	if err := scheduler.dispatch(ctx, f.labs, func(profileID string, err error) {
		results <- monitorTestResult{profileID, err}
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("route monitor did not start")
	}
	if result := awaitMonitorResult(ctx, t, results); result.profileID != other.ProfileID || result.err != nil ||
		!p.monitor.checkedAt.After(before.checkedAt) {
		t.Fatalf("single-hop check did not complete beside the route: %+v", result)
	}
	close(release)
	if result := awaitMonitorResult(ctx, t, results); result.profileID != req.Intent.ProfileID || result.err == nil ||
		route.preparedLease != nil || lease.state.preparedLease != p || routeBackend.calls != legacyCalls {
		t.Fatalf("route fault reached the other topology or used the legacy backend: %+v", result)
	}
}
