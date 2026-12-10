//go:build windows || linux || darwin

package labops

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

// A release that does not confirm the faulted generation's retirement ends a single-hop recovery
// before it deletes the faulted lab, spends an attempt, makes a lab, reserves or publishes a route.
func TestRecoveryStopsWithoutAConfirmedRetirement(t *testing.T) {
	// A real release whose result then claims no retired generation: only Run's own check stops it.
	retiredNothing := func(op *Session, id string) (ReleaseResult, error) {
		released, err := op.ReleaseEgress(id)
		released.RevokedLease.GenerationRetired = false
		return released, err
	}
	uncertain := func(*Session, string) (ReleaseResult, error) {
		return ReleaseResult{}, labruntime.Errorf(labruntime.CodeStateUncertain, "release outcome unknown")
	}

	timings := DefaultRecoveryTimings()
	timings.ReleaseGap, timings.BindingWait, timings.OpTimeout = time.Millisecond, time.Second, 3*time.Second

	// Through the hook, the release's own result; through the fake helper, a receipt the real
	// ReleaseEgress refuses before it writes anything, asked again as release-egress documents.
	refused := "invalid reservation release evidence"
	for _, tt := range []struct {
		name     string
		release  func(*Session, string) (ReleaseResult, error)
		mode     string
		revokes  int
		want     string
		released bool
	}{
		{name: "released without a retired generation", release: retiredNothing, revokes: 1,
			want: "without a retired generation", released: true},
		{name: "release outcome uncertain", release: uncertain, want: "release outcome unknown"},
		{name: "receipt not retired", mode: "not retired", revokes: timings.Releases, want: refused},
		{name: "receipt of another generation", mode: "other generation", revokes: timings.Releases, want: refused},
		{name: "receipt of another reservation", mode: "other reservation", revokes: timings.Releases, want: refused},
		{name: "receipt lost", mode: "lost receipt", revokes: timings.Releases, want: "lost retirement receipt"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, f, plan, authority := newRouteRebuildSession(t)
			f.mode = tt.mode

			attempts, published := 0, false
			r := &Recovery{Session: s, Timings: timings, Authority: authority, Policy: plan.policy,
				Budget: NewRecoveryBudget(plan.policy), Release: tt.release,
				RecordAttempt: func(int, int) error { attempts++; return nil },
				Rebuilt:       func(context.Context, *Session, ReserveResult) error { published = true; return nil }}

			faulted := &EndpointLive{Plan: EndpointPlan{
				EndpointRoute: EndpointRoute{ProfileID: plan.owner.ProfileID, Namespace: plan.owner.Namespace},
				ReservationID: plan.reservationID, Owner: plan.owner,
			}}

			err := r.Run(t.Context(), faulted)

			revokes := slices.Repeat([]string{"revoke"}, tt.revokes)
			if err == nil || !strings.Contains(err.Error(), tt.want) || attempts != 0 || published ||
				!slices.Equal(f.mutations, revokes) {
				t.Fatalf("went on without a confirmed retirement: %v, attempts %d, published %t, steps %v",
					err, attempts, published, f.mutations)
			}

			holds, err := authority.List()
			kept := len(holds) == 1 && holds[0].ID == plan.reservationID
			if err != nil || kept == tt.released || len(holds) > 1 {
				t.Fatalf("holds after the stop: %+v %v", holds, err)
			}
		})
	}
}
