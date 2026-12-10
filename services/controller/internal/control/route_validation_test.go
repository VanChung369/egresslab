//go:build windows || linux || darwin

package control

import (
	"errors"
	"slices"
	"testing"
)

func TestRouteValidationReport(t *testing.T) {
	for _, mode := range []string{"success", "refused"} {
		t.Run(mode, func(t *testing.T) {
			_, authority, signer := newTestAuthority(t)
			fixture := testRouteReservationAdmission(t, 1, "8.8.8.8", "8.8.4.4", reservationTestBase)
			fixture.helper.Interface = LabRouteMonitorInterface
			transport := &routePreparationFlowTransport{authority: authority, prepareMode: mode,
				routeReservationFlowTransport: routeReservationFlowTransport{
					reservationFlowTransport{fixture: fixture, now: reservationTestBase},
				},
			}
			trust := withRuntimeState(t, ReservationContext{Profile: fixture.profile, Binding: fixture.binding,
				Runtime: fixture.runtime, Helper: fixture.helper, Lab: fixture.lab})
			report, err := authority.validateMonitoredRouteAt(t.Context(), transport, signer, trust, transport.clock)
			if !slices.Equal(transport.calls, []string{"route target", "route probe", "route candidate", "prepare"}) || signer.signs != 3 {
				t.Fatalf("unexpected operations or signatures: %v, %d", transport.calls, signer.signs)
			}
			items, listErr := authority.List()
			if listErr != nil || len(items) != 1 || items[0].IPv4 != fixture.routeProbe.Exit.IPv4 {
				t.Fatalf("unexpected holds: %+v, %v", items, listErr)
			}
			if mode == "refused" {
				if !errors.Is(err, ErrLeasePreparationUnconfirmed) || report.Reservation.ID != "" || report.Evidence.AttemptNonce != "" {
					t.Fatalf("unconfirmed preparation returned a report: %+v, %v", report, err)
				}
				return
			}
			hold, probe := report.Reservation, report.Evidence
			if err != nil || report.AuthorityID != authority.Info().ID || hold.ID != items[0].ID ||
				probe.AttemptNonce != hold.EvidenceNonce || probe.TunnelGeneration != hold.Owner.TunnelGeneration ||
				probe.Exit.IPv4 != hold.IPv4 || probe.Entry.IPv4 == hold.IPv4 || !probe.ObservedAt.Equal(hold.ObservedAt) ||
				report.Prepared.ReservationID != hold.ID || report.Prepared.EvidenceNonce != hold.EvidenceNonce ||
				report.ActivationAllowed || report.NetworkReady ||
				report.TotalMilliseconds < report.ProbeMilliseconds+report.CandidateMilliseconds+report.PreparationMilliseconds {
				t.Fatalf("unexpected validation report: %+v, %v", report, err)
			}
			if &probe.Entry.Sources[0] == &fixture.routeProbe.Entry.Sources[0] ||
				&probe.Exit.Sources[0] == &fixture.routeProbe.Exit.Sources[0] {
				t.Fatal("report shares the transport's source slices")
			}
		})
	}
}
