package labops

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const raceNamespace = "egresslab-lab-0123456789abcdef"

type raceTransport struct {
	*stageTransport

	during func()
	calls  int
}

func (r *raceTransport) CreateLab(_ context.Context, profileID string, _ control.LabCapability) (control.LabInfo, error) {
	r.calls++
	r.during()

	return control.LabInfo{ProfileID: profileID, Namespace: raceNamespace}, nil
}

func (r *raceTransport) VerifyLab(_ context.Context, profileID, namespace string) (control.LabInfo, error) {
	r.calls++
	r.during()

	return control.LabInfo{ProfileID: profileID, Namespace: namespace}, nil
}

type raceProvider struct {
	stageProvider

	race *raceTransport
}

func (p raceProvider) Transport() labruntime.HelperTransport { return p.race }

func raceSession(t *testing.T) (*Session, *raceTransport, string) {
	t.Helper()

	session, transport, profileID := stageSession(t)
	race := &raceTransport{stageTransport: transport, during: func() {}}
	session.Provider = raceProvider{stageProvider: stageProvider{transport: transport}, race: race}

	return session, race, profileID
}

func changeState(t *testing.T, dir string, change func(*control.RuntimeState) error) {
	t.Helper()

	if _, err := control.UpdateRuntimeState(dir, change); err != nil {
		t.Fatal(err)
	}
}

func bindingOf(t *testing.T, dir, profileID string) (control.RuntimeBinding, bool) {
	t.Helper()

	state, err := control.LoadRuntimeState(dir)
	if err != nil {
		t.Fatal(err)
	}

	return state.Binding(profileID)
}

func TestCreateLabKeepsAnUntrustMadeDuringTheHelperCall(t *testing.T) {
	session, race, profileID := raceSession(t)
	race.during = func() {
		changeState(t, session.DataDir, func(s *control.RuntimeState) error { return s.Untrust(stageRuntime) })
	}

	if _, err := session.CreateLab(profileID); labruntime.ErrorCode(err) != labruntime.CodeRuntimeUntrusted || race.calls != 1 {
		t.Fatalf("create-lab across an untrust: %v after %d calls", err, race.calls)
	}

	state, err := control.LoadRuntimeState(session.DataDir)
	if err != nil {
		t.Fatal(err)
	}

	if _, bound := state.Binding(profileID); bound {
		t.Fatal("the binding the untrust removed came back")
	}

	if rt, ok := state.RuntimeFor("lima", "egresslab"); ok {
		t.Fatalf("the untrusted runtime came back: %+v", rt)
	}
}

func TestCreateLabKeepsARebindMadeDuringTheHelperCall(t *testing.T) {
	session, race, profileID := raceSession(t)
	rebind := control.RuntimeBinding{ProfileID: profileID, RuntimeID: otherStageRuntime, UpdatedAt: time.Now().UTC()}
	race.during = func() {
		changeState(t, session.DataDir, func(s *control.RuntimeState) error { return s.SetBinding(rebind) })
	}

	if _, err := session.CreateLab(profileID); labruntime.ErrorCode(err) != labruntime.CodeOwnershipMismatch {
		t.Fatalf("create-lab across a rebind: %v", err)
	}

	if binding, _ := bindingOf(t, session.DataDir, profileID); !sameBinding(binding, rebind) {
		t.Fatalf("the rebind was overwritten: %+v", binding)
	}
}

func TestCreateLabHoldsOffUnbindProfile(t *testing.T) {
	session, race, profileID := raceSession(t)

	var unbindErr error
	race.during = func() { _, unbindErr = session.UnbindProfile(profileID) }

	if _, err := session.CreateLab(profileID); err != nil {
		t.Fatal(err)
	}

	if labruntime.ErrorCode(unbindErr) != labruntime.CodeLabBusy {
		t.Fatalf("unbind-profile during create-lab: %v", unbindErr)
	}

	if binding, bound := bindingOf(t, session.DataDir, profileID); !bound || binding.Namespace != raceNamespace ||
		binding.RuntimeID != stageRuntime || binding.HelperEpoch != stageHelper {
		t.Fatalf("record: %+v", binding)
	}
}

func boundToLab(t *testing.T, session *Session, profileID string) control.RuntimeBinding {
	t.Helper()

	binding := control.RuntimeBinding{ProfileID: profileID, RuntimeID: stageRuntime, Namespace: raceNamespace,
		HelperEpoch: stageHelper, UpdatedAt: time.Now().UTC().Add(-time.Minute)}
	bindForStage(t, session.DataDir, binding)

	return binding
}

func TestVerifyLabKeepsChangesMadeDuringTheHelperCall(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*control.RuntimeState, string) error
		code   string
	}{
		"unbind without the lock": {code: labruntime.CodeOwnershipMismatch,
			change: func(s *control.RuntimeState, profileID string) error { s.RemoveBinding(profileID); return nil }},
		"untrust": {code: labruntime.CodeRuntimeUntrusted,
			change: func(s *control.RuntimeState, _ string) error { return s.Untrust(stageRuntime) }},
		"rebind": {code: labruntime.CodeOwnershipMismatch,
			change: func(s *control.RuntimeState, profileID string) error {
				return s.SetBinding(control.RuntimeBinding{ProfileID: profileID, RuntimeID: otherStageRuntime,
					UpdatedAt: time.Now().UTC()})
			}},
	} {
		t.Run(name, func(t *testing.T) {
			session, race, profileID := raceSession(t)
			boundToLab(t, session, profileID)

			var changed *control.RuntimeState
			race.during = func() {
				state, err := control.UpdateRuntimeState(session.DataDir, func(s *control.RuntimeState) error {
					return tc.change(s, profileID)
				})
				if err != nil {
					t.Fatal(err)
				}
				changed = state
			}

			if _, err := session.VerifyLab(profileID, raceNamespace); labruntime.ErrorCode(err) != tc.code {
				t.Fatalf("verify-lab: %v", err)
			}

			state, err := control.LoadRuntimeState(session.DataDir)
			if err != nil {
				t.Fatal(err)
			}

			after, afterBound := state.Binding(profileID)
			want, wantBound := changed.Binding(profileID)

			if afterBound != wantBound || (wantBound && !sameBinding(after, want)) {
				t.Fatalf("verify-lab rewrote the record: %+v", after)
			}
		})
	}
}

func TestVerifyLabHoldsOffUnbindProfile(t *testing.T) {
	session, race, profileID := raceSession(t)
	before := boundToLab(t, session, profileID)

	var unbindErr error
	race.during = func() { _, unbindErr = session.UnbindProfile(profileID) }

	if _, err := session.VerifyLab(profileID, raceNamespace); err != nil {
		t.Fatal(err)
	}

	if labruntime.ErrorCode(unbindErr) != labruntime.CodeLabBusy {
		t.Fatalf("unbind-profile during verify-lab: %v", unbindErr)
	}

	if binding, bound := bindingOf(t, session.DataDir, profileID); !bound || binding.Namespace != before.Namespace ||
		binding.RuntimeID != before.RuntimeID || !binding.UpdatedAt.After(before.UpdatedAt) {
		t.Fatalf("record: %+v", binding)
	}
}

func TestMaintenanceRefusalsStopRecovery(t *testing.T) {
	pending := fmt.Errorf("%w: maintenance_x on runtime_y", control.ErrRuntimeMaintenancePending)
	for _, tc := range []struct {
		name     string
		err      error
		code     string
		terminal bool
	}{
		{"pending", pending, CodeRuntimeMaintenancePending, true},
		{"invalid fence", control.ErrMaintenanceIdentityMismatch, CodeRuntimeMaintenanceInvalid, true},
		{"refused receipt", errors.Join(pending, control.ErrMaintenanceIdentityMismatch), CodeRuntimeMaintenancePending, true},
		{"another runtime", errors.Join(control.ErrMaintenanceNotPending, pending), CodeRuntimeMaintenanceNotPending, false},
	} {
		err := ReservationError(tc.err)
		if labruntime.ErrorCode(err) != tc.code || RecoveryTerminal(err) != tc.terminal {
			t.Errorf("%s: %v, terminal %v", tc.name, err, RecoveryTerminal(err))
		}
	}
}
