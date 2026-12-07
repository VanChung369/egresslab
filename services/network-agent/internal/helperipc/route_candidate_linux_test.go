//go:build linux

package helperipc

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

func TestRouteProbeTargetDiscovery(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"disabled", "provisioned", "single hop"} {
		t.Run(mode, func(t *testing.T) {
			f, _, lab := configureRouteIPCFixture(t)
			if mode == "single hop" {
				f, _ = newGenerationProbeFixture(t)
				lab = f.lab
			}
			if mode != "disabled" {
				f.labs.routeProbes = routeProbeTestBackend(func(context.Context, string, string) (MultiProbeObservation, MultiProbeObservation, error) {
					t.Error("discovery started a probe")
					return MultiProbeObservation{}, MultiProbeObservation{}, errLabInvalid
				})
			}
			socket := serveCandidateTest(t, f)
			info := rawRequest(t, socket, Request{Version: Version, Operation: OpHelperInfo})
			wantInterface := RouteProbeInterface
			if mode == "disabled" {
				wantInterface = HelperInterface
			}
			if !info.OK || info.Info == nil || info.Info.Interface != wantInterface {
				t.Fatalf("unexpected helper interface: %+v", info.Info)
			}
			legacy, err := ReadMultiProbeTarget(ctx, socket, lab.ProfileID, lab.Namespace)
			if err != nil || legacy.MultiProbeTarget.Policy != helperauth.OpPermitMultiProbeV2 ||
				legacy.MultiProbeTarget.Topology != lab.Topology {
				t.Fatalf("legacy target changed: %+v %v", legacy, err)
			}
			target, err := ReadRouteProbeTarget(ctx, socket, lab.ProfileID, lab.Namespace)
			switch mode {
			case "disabled":
				if ErrorCode(err) != CodeOperationDisabled || target.MultiProbeTarget != nil {
					t.Fatalf("disabled discovery: %+v %v", target, err)
				}
				intent, err := helperauth.NewReserveRouteEgressCandidateIntent(lab.ProfileID, lab.Namespace,
					"9.9.9.9", ipcGenerationA, "00112233445566778899aabbccddeeff")
				if err != nil {
					t.Fatal(err)
				}
				req := f.mint(intent)
				if receipt, err := ReserveRouteEgressCandidate(ctx, socket, lab.ProfileID, lab.Namespace, *req.Capability); ErrorCode(err) != CodeOperationDisabled || receipt.Candidate != nil || f.verifier.VerifyAndConsume(*req.Capability, intent) != nil {
					t.Fatalf("disabled route candidate consumed capability: %+v %v", receipt, err)
				}
			case "single hop":
				if ErrorCode(err) != CodeInvalidRequest || target.MultiProbeTarget != nil {
					t.Fatalf("single-hop discovery: %+v %v", target, err)
				}
			default:
				if err != nil || target.MultiProbeTarget.Policy != helperauth.OpPermitRouteProbe ||
					target.MultiProbeTarget.Topology != LabDoubleHop ||
					target.MultiProbeTarget.TunnelGeneration != ipcGenerationA {
					t.Fatalf("route discovery failed: %+v %v", target, err)
				}
				req := labRequest(OpRouteProbeTarget, lab)
				req.Operation = OpMultiProbeTarget
				if mismatch := rawRequest(t, socket, req); mismatch.Code != CodeInvalidRequest || mismatch.OK {
					t.Fatalf("mismatched request and intent: %+v", mismatch)
				}
			}
		})
	}
}

func TestRouteCandidateConsumesExitEvidence(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"success", "wrong nonce", "wrong generation", "bad signature", "expired"} {
		t.Run(mode, func(t *testing.T) {
			f, backend, lab := configureRouteIPCFixture(t)
			template, _, _ := routeProbeEvidenceFixture(t)
			f.labs.routeProbes = routeProbeTestBackend(func(_ context.Context, _, generation string) (MultiProbeObservation, MultiProbeObservation, error) {
				entry, exit := routeProbeAttemptObservations(template, generation, time.Now().UTC())
				return entry, exit, nil
			})
			probe := routeProbeRequest(t, f, lab, backend.generation)
			info, err := f.labs.executeRouteProbe(ctx, probe, f.verifier)
			if err != nil {
				t.Fatal(err)
			}
			state := f.labs.tunnelStates.current()
			original := state.verifiedRouteEvidence
			nonce, generation := info.AttemptNonce, info.TunnelGeneration
			switch mode {
			case "wrong nonce":
				nonce = "ffffffffffffffffffffffffffffffff"
			case "wrong generation":
				generation = ipcGenerationB
			case "expired":
				original.expiresAt = time.Now().Add(-time.Second)
			}
			intent, err := helperauth.NewReserveRouteEgressCandidateIntent(lab.ProfileID, lab.Namespace, backend.pin.String(), generation, nonce)
			if err != nil {
				t.Fatal(err)
			}
			req := f.mint(intent)
			token := *req.Capability
			if mode == "bad signature" {
				token.Signature = "invalid"
			}
			socket := serveCandidateTest(t, f)
			resp, err := ReserveRouteEgressCandidate(ctx, socket, lab.ProfileID, lab.Namespace, token)
			if mode != "success" {
				want := CodeAuthorizationDenied
				if mode == "expired" {
					want = CodeEvidenceUnavailable
				}
				if ErrorCode(err) != want || resp.Candidate != nil || state.verifiedRouteEvidence != original ||
					state.localCandidate != nil || f.verifier.VerifyAndConsume(*req.Capability, intent) != nil {
					t.Fatalf("refusal consumed authorization: %v", err)
				}
				return
			}
			c := resp.Candidate
			if err != nil || c == nil || c.IPv4 != info.Exit.IPv4 || c.IPv4 == info.Entry.IPv4 ||
				c.Policy != helperauth.OpPermitRouteProbe || c.Topology != LabDoubleHop ||
				!c.ObservedAt.Equal(info.Entry.ObservedAt) || !c.ExpiresAt.Equal(original.expiresAt) ||
				state.verifiedRouteEvidence != nil || state.localCandidate == nil {
				t.Fatalf("invalid candidate: %+v %v", c, err)
			}
			if _, err := ReserveRouteEgressCandidate(ctx, socket, lab.ProfileID, lab.Namespace, token); ErrorCode(err) != CodeEvidenceUnavailable {
				t.Fatalf("replay recovered evidence: %v", err)
			}
			preparation, err := prepareLeaseIntent(*c, testLeaseAuthority, testLeaseReservation)
			if err != nil {
				t.Fatal(err)
			}
			prep := f.mint(preparation)
			if _, err := PrepareEgressLease(ctx, socket, lab.ProfileID, lab.Namespace, *prep.Capability); ErrorCode(err) != CodeInvalidRequest ||
				state.localCandidate == nil || state.preparedLease != nil || f.verifier.VerifyAndConsume(*prep.Capability, preparation) != nil {
				t.Fatalf("route candidate reached lease preparation: %v", err)
			}
			revoke := revokeRequest(t, f, prep)
			backend.cleanupErr = errors.New("injected uncertain cleanup")
			if receipt, err := runRevokeLease(f, revoke); !errors.Is(err, errLabUncertain) || receipt.GenerationRetired {
				t.Fatalf("unconfirmed cleanup retired the route: %+v %v", receipt, err)
			}
			if record := f.labs.candidateRetirementSnapshot(c.ReservationNonce); record == nil || record.retired ||
				record.candidate.TunnelGeneration != ipcGenerationA {
				t.Fatal("uncertain cleanup lost the candidate retirement binding")
			}
			backend.cleanupErr = nil
			revoke = revokeRequest(t, f, prep)
			receipt, err := runRevokeLease(f, revoke)
			if err != nil || !receipt.GenerationRetired || receipt.Intent.TunnelGeneration != ipcGenerationA {
				t.Fatalf("confirmed cleanup did not retire the route: %+v %v", receipt, err)
			}
		})
	}
}

func TestRouteCandidateRefusesSingleHopEvidence(t *testing.T) {
	f, _, req := newVerifiedCandidateFixture(t)
	// Use a non-nil dependency so the topology refusal is tested independently of provisioning.
	f.labs.routeProbes = routeProbeTestBackend(func(context.Context, string, string) (MultiProbeObservation, MultiProbeObservation, error) {
		t.Error("reservation started a probe")
		return MultiProbeObservation{}, MultiProbeObservation{}, errLabInvalid
	})
	signed := *req.Intent
	route, err := helperauth.NewReserveRouteEgressCandidateIntent(signed.ProfileID, signed.Namespace, signed.ProbeIPv4,
		signed.TunnelGeneration, signed.EvidenceNonce)
	if err != nil {
		t.Fatal(err)
	}
	request := f.mint(route)
	original := f.labs.tunnelStates.current().verifiedEvidence
	if _, err := runCandidateRequest(f, request); !errors.Is(err, errLabInvalid) ||
		f.labs.tunnelStates.current().verifiedEvidence != original || f.verifier.VerifyAndConsume(*request.Capability, route) != nil {
		t.Fatalf("route capability consumed V2 evidence: %v", err)
	}
}
