//go:build windows || linux || darwin

package control

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type routePreparationFlowTransport struct {
	routeReservationFlowTransport
	authority   *ReservationAuthority
	candidate   LabCandidateInfo
	prepareMode string
}

func (f *routePreparationFlowTransport) ReserveRouteEgressCandidate(ctx context.Context, profileID, namespace string,
	capability LabCapability,
) (LabCandidateInfo, error) {
	receipt, err := f.routeReservationFlowTransport.ReserveRouteEgressCandidate(ctx, profileID, namespace, capability)
	if err == nil {
		f.candidate = receipt
	}
	return receipt, err
}

func (f *routePreparationFlowTransport) PrepareEgressLease(ctx context.Context, profileID, namespace string,
	capability LabCapability,
) (LabPreparedLeaseInfo, error) {
	existing := preparationFlowTransport{
		reservationFlowTransport: &f.reservationFlowTransport,
		authority:                f.authority,
		candidate:                f.candidate,
		prepareMode:              f.prepareMode,
	}
	receipt, err := existing.PrepareEgressLease(ctx, profileID, namespace, capability)
	if err == nil && f.prepareMode == "wrong topology" {
		receipt.Topology, receipt.Policy = "", LabMultiProbeV2Op
		if !receipt.Valid() {
			return LabPreparedLeaseInfo{}, errors.New("test produced a structurally invalid receipt")
		}
	}
	return receipt, err
}

func TestRoutePreparationFlow(t *testing.T) {
	operations := []string{"route target", "route probe", "route candidate", "prepare"}
	for _, tt := range []struct {
		name          string
		level         int
		mode          string
		wantErr       error
		legacyOnly    bool
		wantOperation bool
	}{
		{name: "success", level: LabRouteMonitorInterface, wantOperation: true},
		{name: "interface 4", level: LabRouteProbeInterface, wantErr: ErrReservationCandidateInvalid},
		{name: "missing route transport", level: LabRouteMonitorInterface, mode: "missing transport", wantErr: ErrReservationUnavailable},
		{name: "legacy entry point", level: LabRouteMonitorInterface, legacyOnly: true, wantErr: ErrReservationCandidateInvalid},
		{name: "preparation refused", level: LabRouteMonitorInterface, mode: "refused", wantErr: ErrLeasePreparationUnconfirmed, wantOperation: true},
		{name: "wrong topology receipt", level: LabRouteMonitorInterface, mode: "wrong topology", wantErr: ErrLeasePreparationUnconfirmed, wantOperation: true},
		{name: "changed evidence deadline", level: LabRouteMonitorInterface, mode: "changed deadline", wantErr: ErrLeasePreparationUnconfirmed, wantOperation: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, authority, signer := newTestAuthority(t)
			a := testRouteReservationAdmission(t, 1, "8.8.8.8", "8.8.4.4", reservationTestBase)
			a.helper.Interface = tt.level
			transport := &routePreparationFlowTransport{
				routeReservationFlowTransport: routeReservationFlowTransport{
					reservationFlowTransport{fixture: a, now: reservationTestBase},
				},
				authority: authority, prepareMode: tt.mode,
			}
			trust := withRuntimeState(t, ReservationContext{Profile: a.profile, Binding: a.binding, Runtime: a.runtime,
				Helper: a.helper, Lab: a.lab})
			var result PreparedEgressResult
			var err error
			switch {
			case tt.legacyOnly:
				result, err = authority.reserveAndPrepareEgressAt(t.Context(), transport, signer, trust, transport.clock)
			case tt.mode == "missing transport":
				legacy := &preparationFlowTransport{reservationFlowTransport: &transport.reservationFlowTransport, authority: authority}
				result, err = authority.reserveAndPrepareRouteEgressAt(t.Context(), legacy, signer, trust, transport.clock)
			default:
				result, err = authority.reserveAndPrepareRouteEgressAt(t.Context(), transport, signer, trust, transport.clock)
			}
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("unexpected result: %v", err)
			}
			if tt.mode == "wrong topology" && !errors.Is(err, ErrReservationCandidateInvalid) {
				t.Fatalf("unexpected receipt validation result: %v", err)
			}
			items, err := authority.List()
			if err != nil {
				t.Fatal(err)
			}
			if !tt.wantOperation {
				if len(transport.calls) != 0 || len(items) != 0 || signer.signs != 0 {
					t.Fatalf("refused request reached an operation: %v, %v", transport.calls, items)
				}
				return
			}
			if !slices.Equal(transport.calls, operations) || signer.signs != 3 || len(items) != 1 ||
				items[0].IPv4 != a.routeProbe.Exit.IPv4 {
				t.Fatalf("unexpected operations or hold: %v, %v", transport.calls, items)
			}
			if tt.wantErr != nil {
				if result != (PreparedEgressResult{}) {
					t.Fatal("failed preparation returned a receipt")
				}
				return
			}
			if result.PreparedLease.Topology != TopologyDoubleHop || result.PreparedLease.Policy != LabRouteProbeOp ||
				!result.PreparedLease.matchesReservation(authority.Info(), result.Reservation) {
				t.Fatal("invalid monitored route lease")
			}
		})
	}
}

func TestRoutePreparationInterfaceKeepsSingleHop(t *testing.T) {
	transport, trust, signer := newPreparationFlowFixture(t, 1, "8.8.4.4")
	trust.Helper.Interface = LabRouteMonitorInterface
	if _, err := transport.authority.reserveAndPrepareRouteEgressAt(t.Context(), transport, signer, trust, transport.clock); !errors.Is(err, ErrReservationCandidateInvalid) || len(transport.calls) != 0 || signer.signs != 0 {
		t.Fatalf("route preparation accepted a Single-hop profile: %v", err)
	}
	result, err := transport.authority.reserveAndPrepareEgressAt(t.Context(), transport, signer, trust, transport.clock)
	if err != nil || result.PreparedLease.Topology != "" || result.PreparedLease.Policy != LabMultiProbeV2Op ||
		!slices.Equal(transport.calls, []string{"target", "probe", "candidate", "prepare"}) {
		t.Fatalf("interface 5 refused the existing Single-hop workflow: %+v, %v", result, err)
	}
}
