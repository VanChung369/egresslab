//go:build windows || linux || darwin

package main

import (
	"context"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

type validationRuntime struct {
	*fakeRuntime
	probe control.LabRouteProbeInfo
}

func (f *validationRuntime) Transport() labruntime.HelperTransport { return f }

func (f *validationRuntime) ListLabs(ctx context.Context) ([]control.LabInfo, error) {
	labs, err := f.fakeRuntime.ListLabs(ctx)
	for i := range labs {
		labs[i].Topology = control.TopologyDoubleHop
	}
	return labs, err
}

func (f *validationRuntime) routeTarget(profileID, namespace string) control.LabMultiProbeTarget {
	policy := f.multiPolicy()
	policy.Policy = control.LabRouteProbeOp
	return control.LabMultiProbeTarget{ProfileID: profileID, Namespace: namespace, Topology: control.TopologyDoubleHop,
		TunnelGeneration: f.tunnelGeneration, LabMultiProbePolicy: policy}
}

func (f *validationRuntime) RouteProbeTarget(_ context.Context, profileID, namespace string) (control.LabMultiProbeTarget, error) {
	return f.routeTarget(profileID, namespace), nil
}

func (f *validationRuntime) ProbeEgressRoute(_ context.Context, profileID, namespace string,
	capability control.LabCapability,
) (control.LabRouteProbeInfo, error) {
	now := time.Now().UTC()
	pin := netip.MustParseAddr(f.multiPolicy().IdentIPv4)
	hop := func(ip netip.Addr) control.LabRouteHopObservation {
		return control.LabRouteHopObservation{TunnelGeneration: f.tunnelGeneration, IPv4: ip, StartedAt: now,
			FinishedAt: now, ObservedAt: now, HandshakeAt: now.Add(-time.Second), Sources: []control.LabMultiProbeSourceInfo{
				{Source: control.LabProbeSource, DestinationIPv4: netip.MustParseAddr(control.LabProbeIPv4), IPv4: ip, ObservedAt: now},
				{Source: control.LabMultiProbeIdentSource, DestinationIPv4: pin, IPv4: ip, ObservedAt: now},
			}}
	}
	f.probe = control.LabRouteProbeInfo{ProfileID: profileID, Namespace: namespace, Topology: control.TopologyDoubleHop,
		TunnelGeneration: f.tunnelGeneration, AttemptNonce: capability.Claims.Nonce, ObservedAt: now,
		Entry: hop(netip.MustParseAddr("8.8.8.8")), Exit: hop(netip.MustParseAddr("8.8.4.4"))}
	return f.probe, nil
}

func (f *validationRuntime) ReserveRouteEgressCandidate(_ context.Context, profileID, namespace string,
	capability control.LabCapability,
) (control.LabCandidateInfo, error) {
	candidate := control.LabCandidateInfo{LabMultiProbeTarget: f.routeTarget(profileID, namespace),
		EvidenceNonce: f.probe.AttemptNonce, ReservationNonce: capability.Claims.Nonce,
		IPv4: f.probe.Exit.IPv4, ObservedAt: f.probe.ObservedAt, ExpiresAt: f.probe.ObservedAt.Add(59 * time.Second)}
	f.lastCandidate = &candidate
	f.revocationRecords = map[string]*fakeRetirementRecord{candidate.ReservationNonce: {candidate: candidate}}
	return candidate, nil
}

func TestRouteValidationCLIArguments(t *testing.T) {
	h := newHarness(t)
	reservation := "reservation_00000000000000000000000000000001"
	for _, args := range [][]string{{"prepare-monitored-route", h.profile.ID, labNS},
		{"rebuild-route-once", reservation, cliTestStage, "wgstage_00000000000000000000000000000002"}} {
		if err := h.run(args...); err == nil || !strings.Contains(err.Error(), "requires -approve") {
			t.Fatalf("unapproved %q: %v", args[0], err)
		}
	}
	for _, args := range [][]string{{"-approve", "prepare-monitored-route", "invalid", labNS},
		{"-approve", "prepare-monitored-route", h.profile.ID, "invalid"},
		{"-approve", "rebuild-route-once", reservation, cliTestStage, cliTestStage},
		{"-approve", "rebuild-route-once", reservation},
		{"route-monitor-status", "invalid"}} {
		if err := h.run(args...); err == nil || !strings.Contains(err.Error(), "usage:") {
			t.Fatalf("invalid arguments %v: %v", args, err)
		}
	}
	if err := h.run("-approve", "-retry-evidence", "prepare-monitored-route", h.profile.ID, labNS); err == nil ||
		!strings.Contains(err.Error(), "applies only to reserve-egress") {
		t.Fatalf("unexpected retry opt-in: %v", err)
	}
	h.mustRun("-approve", "init-reservations")
	h.requireCode(codeReservationNotFound, "route-monitor-status", reservation)
}

func TestRouteValidationCLILostStdout(t *testing.T) {
	h := newHarness(t)
	store, err := control.NewStore(filepath.Join(h.dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	profile, err := store.CreateProfileWithRoute("Controlled Double-hop", control.RouteDefinition{
		Topology: control.TopologyDoubleHop, Transport: control.TransportDirect,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.mustRun("-approve", "init-reservations")
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "trust-runtime")
	f := &validationRuntime{fakeRuntime: h.runtimes["Ubuntu-A"]}
	f.info.Interface = control.LabRouteMonitorInterface
	f.labs[profile.ID], f.tunnelProfile = labNS, profile.ID
	f.tunnelGeneration = "tunnelgen_00000000000000000000000000000001"
	if _, err := control.UpdateRuntimeState(h.dir, func(state *control.RuntimeState) error {
		return state.SetBinding(control.RuntimeBinding{ProfileID: profile.ID, RuntimeID: f.info.RuntimeID,
			HelperEpoch: f.info.HelperID, Namespace: labNS, UpdatedAt: time.Now().UTC()})
	}); err != nil {
		t.Fatal(err)
	}
	d := h.deps()
	d.newRuntime = func(string, labruntime.Options) (labruntime.RuntimeProvider, error) { return f, nil }
	d.stdout = failingWriter{}
	err = run([]string{"-approve", "prepare-monitored-route", profile.ID, labNS}, d)
	if err == nil || labruntime.ErrorCode(err) != labruntime.CodeStateUncertain || !strings.Contains(err.Error(), "list-reservations") {
		t.Fatalf("closed stdout: %v", err)
	}
	listed := reservationList(t, h)
	if len(listed.Reservations) != 1 || f.prepared == nil || listed.Reservations[0].ID != f.prepared.ReservationID {
		t.Fatalf("lost stdout did not keep the prepared hold: %+v", listed)
	}
}
