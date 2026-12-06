package labops

import (
	"context"
	"errors"
	"fmt"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const (
	CodeProfileBound        = "PROFILE_BOUND"
	CodeProfileSupervised   = "PROFILE_SUPERVISED"
	CodeProfileHasEndpoints = "PROFILE_HAS_ENDPOINTS"
	CodeProfileNotFound     = "PROFILE_NOT_FOUND"
	CodeRouteUnsupported    = "ROUTE_TOPOLOGY_UNSUPPORTED"
)

// RequireSingleHop refuses a profile whose route the helper cannot build: it builds single-hop routes
// only (docs/ROUTE-TOPOLOGY.md). Checked before a profile is bound, staged, connected, probed, reserved
// or served; teardown never checks it. The signers refuse it too; this gives the refusal its code.
func RequireSingleHop(profile control.RoutingProfile) error {
	if profile.SingleHop() {
		return nil
	}

	return labruntime.Errorf(CodeRouteUnsupported, "this runtime builds single-hop routes only")
}

// withUnboundProfile holds the recovery and binding locks through change. A lab is bound before
// it is created, and unbind asks the helper to confirm the lab is gone before clearing the binding.
func (s *Session) withUnboundProfile(profileID string, change func() error) error {
	if !control.ValidProfileID(profileID) {
		return labruntime.Errorf(labruntime.CodeInvalidRequest, "invalid profile id")
	}

	if s.ReservationRoot == nil {
		return ReservationError(control.ErrReservationUnavailable)
	}

	root, err := s.ReservationRoot()
	if err != nil {
		return ReservationError(errors.Join(control.ErrReservationUnavailable, err))
	}

	supervisor, err := control.LockProfileRecovery(root, profileID)
	if errors.Is(err, control.ErrProfileSupervised) {
		return labruntime.Errorf(CodeProfileSupervised, "an automatic recovery supervises this profile; stop its endpoints first")
	}

	if err != nil {
		return err
	}
	defer supervisor.Close()

	unlock, err := s.LockBinding(s.Ctx, profileID, s.bindingWait())
	if err != nil {
		return err
	}
	defer unlock()

	state, err := control.LoadRuntimeState(s.DataDir)
	if err != nil {
		return err
	}

	if binding, bound := state.Binding(profileID); bound {
		return labruntime.Errorf(CodeProfileBound, fmt.Sprintf("the profile is bound to runtime %s; disconnect and unbind it first",
			binding.RuntimeID))
	}

	// A user who never provisioned the authority holds nothing; the binding lock keeps a lab, and so
	// a hold, from appearing for the profile until remove returns.
	absent, err := control.ReservationAuthorityAbsent(root)
	if err != nil {
		return ReservationError(err)
	}

	if !absent {
		holds, err := s.ListReservations()
		if err != nil {
			return err
		}

		for _, hold := range holds.Reservations {
			if hold.Owner.ProfileID == profileID {
				return labruntime.Errorf(CodeReservationHeld, "the profile still holds an address; release it first")
			}
		}
	}

	return change()
}

func (s *Session) DeleteProfile(profileID string, remove func(profileID string) error) error {
	return s.withUnboundProfile(profileID, func() error { return remove(profileID) })
}

// ProfileDeleter is DeleteProfile for the HTTP API, which knows no engine codes: the guard's refusals
// come back as control.ProfileRefusal, the store's own as they are.
func ProfileDeleter(deps Deps, dataDir string, remove func(profileID string) error) func(context.Context, string) error {
	guard := ProfileConfigurationGuard(deps, dataDir)
	return func(ctx context.Context, profileID string) error {
		return guard(ctx, profileID, func() error { return remove(profileID) })
	}
}

// ProfileConfigurationGuard keeps a lab or recovery from starting during a routing settings write.
func ProfileConfigurationGuard(deps Deps, dataDir string) func(context.Context, string, func() error) error {
	return func(ctx context.Context, profileID string, change func() error) error {
		if !control.ValidProfileID(profileID) {
			return control.ErrNotFound
		}

		session := &Session{Deps: deps, DataDir: dataDir, Ctx: ctx}

		err := session.withUnboundProfile(profileID, change)
		if code := labruntime.ErrorCode(err); err != nil && code != labruntime.CodeInternal {
			return &control.ProfileRefusal{Code: code, Message: err.Error()}
		}

		return err
	}
}

func StoreDeleteError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, control.ErrNotFound):
		return labruntime.Errorf(CodeProfileNotFound, "profile not found")
	case errors.Is(err, control.ErrConflict):
		return labruntime.Errorf(CodeProfileHasEndpoints, "the profile has endpoints; delete them first")
	}

	return err
}
