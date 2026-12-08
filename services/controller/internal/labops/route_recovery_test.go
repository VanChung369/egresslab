//go:build windows || linux || darwin

package labops

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func TestDoubleHopRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		want       error
		oldHold    bool
		newHold    bool
		revoked    bool
	}{
		{"same exit", "success", nil, false, true, true},
		{"different exit approved", "different exit approved", nil, false, true, true},
		{"changed stage", "changed stage", nil, true, false, false},
		{"budget exhausted", "success", ErrRecoveryExceeded, true, false, false},
		{"retirement unconfirmed", "lost receipt", control.ErrLeaseRevocationUnconfirmed, true, false, true},
		{"preparation refused", "prepare refused", control.ErrLeasePreparationUnconfirmed, false, true, true},
		{"wrong preparation receipt", "wrong receipt", control.ErrLeasePreparationUnconfirmed, false, true, true},
		{"changed policy", "success", nil, true, false, false},
		{"same IP required", "changed exit", ErrAddressChanged, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, plan, authority := newRouteRebuildSession(t)
			f.info.Interface = control.LabRouteTrafficInterface
			f.lab.State = control.LabTunnelConfigured
			f.lease = control.LabLeaseInfo{ProfileID: plan.owner.ProfileID, Namespace: plan.owner.Namespace,
				Topology: control.TopologyDoubleHop, AuthorityID: authority.Info().ID,
				ReservationID: plan.reservationID, Prepared: true, Healthy: true}
			store, err := control.NewStore(filepath.Join(s.DataDir, "state.json"))
			if err != nil {
				t.Fatal(err)
			}
			endpoint, err := store.CreateEndpoint("Local route", control.ProxyProtocolSOCKS5, plan.owner.ProfileID, 18080)
			if err != nil {
				t.Fatal(err)
			}
			target, err := ReadDesktopEndpointPlan(s.DataDir, endpoint.ID, authority)
			if err != nil {
				t.Fatal(err)
			}
			old, err := s.EndpointLive(endpoint.ID, target, authority)
			if err != nil {
				t.Fatal(err)
			}
			policy := plan.policy
			policy.SameIP = tc.name != "different exit approved"
			approval, err := s.CaptureRouteRecoveryApproval(t.Context(), target, authority, policy)
			if err != nil {
				t.Fatal(err)
			}
			f.lab.State, f.mode, f.mutations = control.LabFaulted, tc.mode, nil
			if tc.name == "changed policy" {
				policy.SameIP = !policy.SameIP
			}
			budget := NewRecoveryBudget(policy)
			if tc.name == "budget exhausted" {
				for range budget.Limit() {
					budget.Spend(time.Now())
				}
			}
			published := false
			r := &Recovery{Session: s, Timings: DefaultRecoveryTimings(), Authority: authority, Policy: policy, Budget: budget,
				Preflight: func() error { return nil },
				RecordAttempt: func(used, limit int) error {
					if used != 1 || limit != policy.MaxAttempts || slices.Contains(f.mutations, "revoke") {
						t.Fatal("budget was recorded after a mutation")
					}
					return nil
				},
				Rebuilt: func(ctx context.Context, op *Session, reserved ReserveResult) error {
					live, err := op.RecoveredEndpoint(ctx, authority, reserved, old)
					if err != nil {
						return err
					}
					if live.Plan.Owner.TunnelGeneration == old.Plan.Owner.TunnelGeneration || live.Plan.Port != old.Plan.Port ||
						live.Route.DNS == old.Route.DNS || live.Route.Clients == old.Route.Clients {
						t.Fatal("recovered endpoint did not use an independent generation on the same port")
					}
					published = true
					return nil
				}}
			err = r.RunDoubleHop(t.Context(), old, approval)
			wantSuccess := tc.name == "same exit" || tc.name == "different exit approved"
			wantCode := labruntime.ErrorCode(ReservationError(tc.want))
			wrongError := tc.want != nil && !errors.Is(err, tc.want) &&
				(wantCode == labruntime.CodeInternal || labruntime.ErrorCode(err) != wantCode)
			if (err == nil) != wantSuccess || published != wantSuccess || wrongError {
				t.Fatalf("recovery %v, published %v, want success %v", err, published, wantSuccess)
			}
			holds, err := authority.List()
			if err != nil {
				t.Fatal(err)
			}
			if len(holds) > 1 || (len(holds) == 1 && holds[0].ID == old.Hold.ID) != tc.oldHold ||
				(len(holds) == 1 && holds[0].ID != old.Hold.ID) != tc.newHold {
				t.Fatalf("unexpected journal state: %+v", holds)
			}
			if slices.Contains(f.mutations, "revoke") != tc.revoked || slices.Contains(f.mutations, "stage") {
				t.Fatalf("unexpected helper mutations: %v", f.mutations)
			}
			if tc.revoked && budget.Used(time.Now()) != 1 {
				t.Fatal("failed or successful recovery consumed more than one attempt")
			}
		})
	}
}

func TestDoubleHopRecoveryManualRebuildConflict(t *testing.T) {
	s, f, plan, authority := newRouteRebuildSession(t)
	lock, err := control.LockProfileRecovery(authority.Info().Directory, plan.owner.ProfileID)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := s.RebuildRouteOnce(plan.reservationID, plan.entryStageID, plan.exitStageID); labruntime.ErrorCode(err) != CodeProfileSupervised {
		t.Fatalf("manual rebuild ignored the supervisor's lock: %v", err)
	}
	if len(f.mutations) != 0 {
		t.Fatalf("manual rebuild reached the helper: %v", f.mutations)
	}
}
