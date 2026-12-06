package desktop

import (
	"context"
	"fmt"
	"log"
	"slices"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

// profileStore is the HTTP handlers' own, so a deletion here is never undone by their next save.
type profileStore interface {
	Reload() error
	Snapshot() ([]control.RoutingProfile, []control.ProxyEndpoint)
	Profiles() []control.RoutingProfile
	Endpoints() []control.ProxyEndpoint
	DeleteProfile(id string) error
}

// profileTopologies reads the store again, so a profile edited on disk counts at the next round; nil
// when it cannot be read, as a failed reload keeps the profiles read before.
func (e *labEngine) profileTopologies() map[string]string {
	if e.profiles == nil || e.profiles.Reload() != nil {
		return nil
	}

	out := map[string]string{}
	for _, p := range e.profiles.Profiles() {
		out[p.ID] = p.Topology()
	}

	return out
}

func (e *labEngine) admitProfileDelete(profileID string) error {
	if e.profiles == nil {
		return labruntime.Errorf(CodeStateStore, "the profile store is unavailable")
	}

	if err := e.profiles.Reload(); err != nil {
		log.Printf("delete profile %q: %v", profileID, err)
		return labruntime.Errorf(CodeStateStore, "the profile store could not be read: "+err.Error())
	}

	profiles, endpoints := e.profiles.Snapshot()

	if !slices.ContainsFunc(profiles, func(p control.RoutingProfile) bool { return p.ID == profileID }) {
		return labruntime.Errorf(CodeProfileNotFound, "profile not found")
	}

	if slices.ContainsFunc(endpoints, func(ep control.ProxyEndpoint) bool { return ep.ProfileID == profileID }) {
		return labruntime.Errorf(labops.CodeProfileHasEndpoints, "the profile has endpoints; delete them first")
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

// DeleteProfile runs under the operation gate; labops holds the profile's recovery and binding locks
// through the delete against the lab CLI.
func (e *labEngine) DeleteProfile(ctx context.Context, profileID string, step Step) error {
	if err := step("check_profile", false); err != nil {
		return err
	}

	if e.profiles == nil {
		return labruntime.Errorf(CodeStateStore, "the profile store is unavailable")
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
