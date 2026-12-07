package labruntime

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
)

func TestRouteReservationTransport(t *testing.T) {
	ctx := context.Background()
	fake := &fakeLauncher{mode: "ok"}
	transport := newCommandProvider(fake).Transport().(control.RouteReservationTransport)
	target, err := transport.RouteProbeTarget(ctx, testProfile, testNamespace)
	if err != nil || target.Policy != control.LabRouteProbeOp || target.Topology != control.TopologyDoubleHop {
		t.Fatalf("route target: %+v %v", target, err)
	}
	intent, err := control.NewLabRouteProbeIntent(testProfile, testNamespace, target.IdentIPv4, target.TunnelGeneration)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	probe := control.LabCapability{Claims: control.LabClaims{
		Version: 1, HelperID: testHelperID, Nonce: transportEvidenceNonce, Intent: intent,
		IssuedAt: now, NotAfter: now + 30,
	}}
	observed, err := transport.ProbeEgressRoute(ctx, testProfile, testNamespace, probe)
	if err != nil || observed.AttemptNonce != probe.Claims.Nonce || observed.Exit.IPv4.String() != "8.8.4.4" {
		t.Fatalf("route probe: %+v %v", observed, err)
	}
	intent, err = control.NewLabReserveRouteEgressCandidateIntent(testProfile, testNamespace,
		target.IdentIPv4, target.TunnelGeneration, observed.AttemptNonce)
	if err != nil {
		t.Fatal(err)
	}
	reserve := control.LabCapability{Claims: control.LabClaims{Version: 1, HelperID: testHelperID, Nonce: transportTestNonce, Intent: intent}}
	candidate, err := transport.ReserveRouteEgressCandidate(ctx, testProfile, testNamespace, reserve)
	if err != nil || !candidate.MatchesCapability(reserve) || candidate.IPv4 != observed.Exit.IPv4 {
		t.Fatalf("route candidate: %+v %v", candidate, err)
	}
	want := []string{"route-probe-target", "probe-egress-route", "reserve-route-egress-candidate"}
	if len(fake.calls) != len(want) {
		t.Fatalf("unexpected helper commands: %v", fake.calls)
	}
	for i, op := range want {
		if !slices.Equal(fake.calls[i], []string{op, testProfile, testNamespace}) {
			t.Fatalf("unexpected helper arguments: %v", fake.calls[i])
		}
	}
	fake.mode = "route-legacy-target"
	if _, err := transport.RouteProbeTarget(ctx, testProfile, testNamespace); err == nil {
		t.Fatal("route discovery accepted legacy policy")
	}
	fake.mode = "route-wrong-attempt"
	if _, err := transport.ProbeEgressRoute(ctx, testProfile, testNamespace, probe); err == nil {
		t.Fatal("route probe accepted another nonce")
	}
}
