package desktop

import (
	"context"
	"fmt"
	"log"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

// profileStore is the controller's own store: the one its HTTP handlers write, so a deletion here is
// never undone by their next save.
type profileStore interface {
	Profiles() []control.RoutingProfile
	Endpoints() []control.ProxyEndpoint
	DeleteProfile(id string) error
}

func (e *labEngine) admitProfileDelete(profileID string) error {
	if e.profiles == nil {
		return labruntime.Errorf(CodeOperationStore, "the profile store is unavailable")
	}

	found := false

	for _, profile := range e.profiles.Profiles() {
		if profile.ID == profileID {
			found = true
		}
	}

	if !found {
		return labruntime.Errorf(CodeProfileNotFound, "profile not found")
	}

	for _, endpoint := range e.profiles.Endpoints() {
		if endpoint.ProfileID == profileID {
			return labruntime.Errorf(labops.CodeProfileHasEndpoints, "the profile has endpoints; delete them first")
		}
	}

	if id, ok := e.endpoints.activeFor(profileID); ok {
		return labruntime.Errorf(CodeEndpointActive, fmt.Sprintf("endpoint %s is served; stop it first", id))
	}

	state, err := control.LoadRuntimeState(e.dataDir)
	if err != nil {
		return err
	}

	if _, bound := state.Binding(profileID); bound {
		return labruntime.Errorf(labops.CodeProfileBound, "the profile is bound to a runtime; disconnect and unbind it first")
	}

	return nil
}

// DeleteProfile removes a profile once nothing of it is served, bound, held or supervised. It runs
// under the operation gate, so no start, connect or import of the profile runs meanwhile; labops holds
// the profile's recovery and binding locks through the delete against the lab CLI.
func (e *labEngine) DeleteProfile(ctx context.Context, profileID string, step Step) error {
	if err := step("check_profile", false); err != nil {
		return err
	}

	if e.profiles == nil {
		return labruntime.Errorf(CodeOperationStore, "the profile store is unavailable")
	}

	if id, ok := e.endpoints.activeFor(profileID); ok {
		return labruntime.Errorf(CodeEndpointActive, fmt.Sprintf("endpoint %s is served; stop it first", id))
	}

	session := &labops.Session{Deps: e.deps, DataDir: e.dataDir, Ctx: ctx}

	return session.DeleteProfile(profileID, func(id string) error {
		if err := step("delete_profile", true); err != nil {
			return err
		}

		if err := e.profiles.DeleteProfile(id); err != nil {
			return labops.StoreDeleteError(err)
		}

		// A profile is never created again with this ID: a policy left behind does nothing.
		if e.policies != nil {
			if err := e.policies.forget(id); err != nil {
				log.Printf("profile %s: recovery policy kept: %v", id, err)
			}
		}

		return nil
	})
}
