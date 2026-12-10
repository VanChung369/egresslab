package labops

import (
	"fmt"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func (s *Session) ListLabs() ([]control.LabInfo, error) {
	return s.Provider.Transport().ListLabs(s.Ctx)
}

func (s *Session) CreateLab(profileID string) (control.LabInfo, error) {
	return s.newLab(profileID, false, false)
}

func (s *Session) CreateRouteLab(profileID string) (control.LabInfo, error) {
	return s.newLab(profileID, false, true)
}

// CreateLabForRecovery is CreateLab for an automatic recovery, which already holds the profile's
// binding lock for its whole attempt and requires the profile still bound: it never binds it again.
func (s *Session) CreateLabForRecovery(profileID string) (control.LabInfo, error) {
	return s.newLab(profileID, true, false)
}

func (s *Session) newLab(profileID string, recovering, doubleHop bool) (control.LabInfo, error) {
	// Held from the first binding update to the record: an unbind-profile or another create-lab of
	// this profile in between would be undone, or would leave a lab on two runtimes. The profile is
	// read under it, so a profile deleted meanwhile is never bound.
	if !recovering {
		unlock, err := s.LockBinding(s.Ctx, profileID, s.bindingWait())
		if err != nil {
			return control.LabInfo{}, err
		}
		defer unlock()
	}
	return s.newLabLocked(profileID, recovering, doubleHop)
}

// newLabLocked requires the caller to hold the profile binding lock.
func (s *Session) newLabLocked(profileID string, recovering, doubleHop bool) (control.LabInfo, error) {
	profile, err := LoadProfile(s.DataDir, profileID)
	if err != nil {
		return control.LabInfo{}, err
	}

	if err := requireRequestedTopology(profile, doubleHop); err != nil {
		return control.LabInfo{}, err
	}

	state, err := control.LoadRuntimeState(s.DataDir)
	if err != nil {
		return control.LabInfo{}, err
	}

	rt, info, err := s.CurrentRuntime(state)
	if err != nil {
		return control.LabInfo{}, err
	}

	if err := RequireSigningRuntime(rt, info); err != nil {
		return control.LabInfo{}, err
	}

	binding, bound := state.Binding(profile.ID)

	if bound && binding.RuntimeID != rt.ID {
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeOwnershipMismatch,
			fmt.Sprintf("profile is bound to runtime %s; run unbind-profile there first", binding.RuntimeID))
	}

	// A record from an earlier helper process is stale: a normal stop deleted that lab, and a
	// crash left an orphan that the helper's recovery gate refuses until it is cleaned up.
	if bound && binding.Namespace != "" && binding.HelperEpoch == info.HelperID {
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeLabExists,
			fmt.Sprintf("profile already has lab %s; delete-lab first", binding.Namespace))
	}

	keys, err := s.OpenKeys(s.DataDir)
	if err != nil {
		return control.LabInfo{}, err
	}

	mint := control.MintCreateLab
	if doubleHop {
		mint = control.MintCreateRouteLab
	}
	capability, err := mint(keys, profile, info, s.Now())
	if err != nil {
		return control.LabInfo{}, err
	}

	kind, target := s.Provider.Kind(), s.Provider.Target()

	// The profile is bound before the kernel changes, so an uncertain result can only ever be
	// a lab on this runtime. The checks above are made again on the state read under the lock.
	_, err = control.UpdateRuntimeState(s.DataDir, func(state *control.RuntimeState) error {
		if err := requireBoundRuntime(state, kind, target, rt, profile.ID); err != nil {
			return err
		}

		binding, bound := state.Binding(profile.ID)

		if bound && binding.Namespace != "" && binding.HelperEpoch == info.HelperID {
			return labruntime.Errorf(labruntime.CodeLabExists, fmt.Sprintf("profile already has lab %s; delete-lab first", binding.Namespace))
		}

		// Checked here, under both locks: an untrust-runtime (which takes no binding lock) followed by
		// a new trust leaves the runtime trusted but the profile unbound.
		if recovering && !bound {
			return errProfileUnbound
		}

		return state.SetBinding(control.RuntimeBinding{ProfileID: profile.ID, RuntimeID: rt.ID, UpdatedAt: s.Now().UTC()})
	})
	if err != nil {
		return control.LabInfo{}, err
	}

	lab, err := s.Provider.Transport().CreateLab(s.Ctx, profile.ID, capability)
	if err != nil {
		switch labruntime.ErrorCode(err) {
		case labruntime.CodeRuntimeUnavailable, labruntime.CodeInternal, labruntime.CodeStateUncertain:
			return control.LabInfo{}, labruntime.Errorf(labruntime.CodeStateUncertain,
				"CreateLab result uncertain; run list-labs before retrying: "+err.Error())
		}

		return control.LabInfo{}, err
	}

	record := control.RuntimeBinding{ProfileID: profile.ID, RuntimeID: rt.ID, Namespace: lab.Namespace,
		HelperEpoch: info.HelperID, UpdatedAt: s.Now().UTC()}

	_, err = control.UpdateRuntimeState(s.DataDir, func(state *control.RuntimeState) error {
		if err := requireBoundRuntime(state, kind, target, rt, profile.ID); err != nil {
			return err
		}

		return state.SetBinding(record)
	})
	if err != nil {
		return lab, fmt.Errorf("lab %s created but its record was not saved (delete-lab still works): %w", lab.Namespace, err)
	}

	return lab, nil
}

func (s *Session) VerifyLab(profileID, namespace string) (control.LabInfo, error) {
	return s.existingLab(profileID, namespace, "verify-lab")
}

func (s *Session) DeleteLab(profileID, namespace string) (control.LabInfo, error) {
	return s.existingLab(profileID, namespace, "delete-lab")
}

// DeleteLabWithoutHold deletes the profile's lab only if the journal holds no address for the profile.
// The check and the delete share the binding lock that every reservation commit holds.
func (s *Session) DeleteLabWithoutHold(profileID, namespace string) (control.LabInfo, error) {
	unlock, err := s.LockBinding(s.Ctx, profileID, s.longBindingWait())
	if err != nil {
		return control.LabInfo{}, err
	}
	defer unlock()

	holds, err := s.ListReservations()
	if err != nil {
		return control.LabInfo{}, err
	}

	for _, hold := range holds.Reservations {
		if hold.Owner.ProfileID == profileID {
			return control.LabInfo{}, labruntime.Errorf(CodeReservationHeld, "profile still holds an address")
		}
	}

	return s.existingLabLocked(profileID, namespace, "delete-lab")
}

func (s *Session) Disconnect(profileID, namespace string) (control.LabInfo, error) {
	return s.existingLab(profileID, namespace, "disconnect")
}

// existingLab needs no signing key. Without a current record the helper's own registry decides, so
// cleanup never depends on controller state.
func (s *Session) existingLab(profileID, namespace, operation string) (control.LabInfo, error) {
	// verify-lab may write the record after its helper call, and delete-lab clears it: both take the
	// binding lock, or a late write could bring back the record of a lab deleted meanwhile.
	// delete-lab waits long rather than refuse a cleanup; disconnect writes no record.
	var wait time.Duration

	locks := true

	switch operation {
	case "verify-lab":
		wait = s.bindingWait()
	case "delete-lab":
		wait = s.longBindingWait()
	default:
		locks = false
	}

	if locks && control.ValidProfileID(profileID) {
		unlock, err := s.LockBinding(s.Ctx, profileID, wait)
		if err != nil {
			return control.LabInfo{}, err
		}
		defer unlock()
	}

	return s.existingLabLocked(profileID, namespace, operation)
}

// The caller holds the binding lock when the operation changes a binding.
func (s *Session) existingLabLocked(profileID, namespace, operation string) (control.LabInfo, error) {
	remove := operation == "delete-lab"
	state, err := control.LoadRuntimeState(s.DataDir)
	if err != nil {
		return control.LabInfo{}, err
	}

	rt, info, err := s.CurrentRuntime(state)
	if err != nil {
		return control.LabInfo{}, err
	}

	// An unbound profile (for example after untrust-runtime) is judged by the helper alone.
	binding, bound := state.Binding(profileID)
	if !bound {
		binding = control.RuntimeBinding{RuntimeID: rt.ID}
	}

	if binding.RuntimeID != rt.ID {
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeOwnershipMismatch,
			fmt.Sprintf("profile is bound to runtime %s, not %s", binding.RuntimeID, rt.ID))
	}

	current := binding.Namespace != "" && binding.HelperEpoch == info.HelperID
	if current && binding.Namespace != namespace {
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeOwnershipMismatch,
			fmt.Sprintf("profile's lab is %s", binding.Namespace))
	}

	transport := s.Provider.Transport()

	var lab control.LabInfo

	switch operation {
	case "delete-lab":
		lab, err = transport.DeleteLab(s.Ctx, profileID, namespace)
	case "disconnect":
		lab, err = transport.Disconnect(s.Ctx, profileID, namespace)
	case "verify-lab":
		lab, err = transport.VerifyLab(s.Ctx, profileID, namespace)
	default:
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeInvalidRequest, "invalid lab operation")
	}

	if err != nil {
		return control.LabInfo{}, err
	}

	// Disconnect keeps the namespace and never creates or releases a binding.
	if (remove || operation == "disconnect") && !bound {
		return lab, nil
	}

	kind, target := s.Provider.Kind(), s.Provider.Target()

	// Read again under the lock: an untrust-runtime, unbind-profile, rebind or another lab's record
	// written during the helper call wins.
	_, err = control.UpdateRuntimeState(s.DataDir, func(state *control.RuntimeState) error {
		record, nowBound := state.Binding(profileID)

		if remove {
			// Only a record naming the deleted lab is cleared. Namespaces are random, so that record
			// is this lab's, whichever helper epoch wrote it.
			if !nowBound || record.RuntimeID != rt.ID || record.Namespace != namespace {
				return nil
			}

			record.Namespace, record.HelperEpoch, record.UpdatedAt = "", "", s.Now().UTC()

			return state.SetBinding(record)
		}

		if err := requireBoundRuntime(state, kind, target, rt, profileID); err != nil {
			return err
		}

		if nowBound != bound || (bound && !sameBinding(record, binding)) {
			// A disconnect changes no record of its own; a verify is asked again.
			if operation == "disconnect" {
				return nil
			}

			return labruntime.Errorf(labruntime.CodeOwnershipMismatch,
				"the profile's record changed during the helper call; run verify-lab again")
		}

		if !nowBound {
			record = control.RuntimeBinding{ProfileID: profileID, RuntimeID: rt.ID}
		}

		record.Namespace, record.HelperEpoch, record.UpdatedAt = namespace, info.HelperID, s.Now().UTC()

		return state.SetBinding(record)
	})
	if err != nil {
		return lab, fmt.Errorf("lab %s: the helper succeeded but the controller record was not saved: %w", namespace, err)
	}

	return lab, nil
}

// UnbindProfile releases a profile from its runtime once that runtime's helper owns no lab for it.
// If the runtime is gone for good, untrust-runtime removes its bindings instead, once it holds no
// reservation; abandon-runtime does so while it still holds some.
func (s *Session) UnbindProfile(profileID string) (*control.RuntimeState, error) {
	// From the helper's answer to the removal: a create-lab between them would bind the profile again.
	unlock, err := s.LockBinding(s.Ctx, profileID, s.bindingWait())
	if err != nil {
		return nil, err
	}
	defer unlock()

	state, err := control.LoadRuntimeState(s.DataDir)
	if err != nil {
		return nil, err
	}

	binding, bound := state.Binding(profileID)
	if !bound {
		return nil, labruntime.Errorf(labruntime.CodeLabNotFound, "profile is not bound to a runtime")
	}

	rt, _, err := s.CurrentRuntime(state)
	if err != nil {
		return nil, err
	}

	if binding.RuntimeID != rt.ID {
		return nil, labruntime.Errorf(labruntime.CodeOwnershipMismatch,
			fmt.Sprintf("profile is bound to runtime %s; reach that runtime, or untrust it", binding.RuntimeID))
	}

	labs, err := s.Provider.Transport().ListLabs(s.Ctx)
	if err != nil && labruntime.ErrorCode(err) != labruntime.CodeOperationDisabled {
		return nil, err
	}

	for _, lab := range labs {
		if lab.ProfileID == profileID {
			return nil, labruntime.Errorf(labruntime.CodeLabExists, fmt.Sprintf("the helper still owns lab %s; delete-lab first", lab.Namespace))
		}
	}

	return control.UpdateRuntimeState(s.DataDir, func(state *control.RuntimeState) error {
		// A binding changed after the helper was asked wins; with the lock held, only a process that
		// does not take it (an older controller, say) can change it.
		if current, bound := state.Binding(profileID); bound && !sameBinding(current, binding) {
			return labruntime.Errorf(labruntime.CodeLabExists, "the profile's binding changed meanwhile; run unbind-profile again")
		}

		state.RemoveBinding(profileID)

		return nil
	})
}
