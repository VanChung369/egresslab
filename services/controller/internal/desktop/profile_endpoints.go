package desktop

import (
	"context"
	"slices"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func (e *labEngine) stoppedEndpoints(profileID string) ([]string, error) {
	stored, err := storedEndpoints(e.dataDir)
	if err != nil {
		return nil, err
	}

	ids := []string{}

	for _, endpoint := range stored {
		if endpoint.ProfileID == profileID && !e.endpoints.active(endpoint.ID) {
			ids = append(ids, endpoint.ID)
		}
	}

	slices.Sort(ids)

	return ids, nil
}

func (e *labEngine) admitProfileStart(profileID string) (string, error) {
	profile, err := labops.LoadProfile(e.dataDir, profileID)
	if err != nil {
		return "", labruntime.Errorf(CodeProfileNotFound, "profile not found")
	}

	if err := labops.RequireEndpointProfile(profile); err != nil {
		return "", err
	}

	ids, err := e.stoppedEndpoints(profileID)
	if err != nil {
		return "", err
	}

	if len(ids) == 0 {
		return "", labruntime.Errorf(CodeEndpointNotFound, "the profile has no stopped endpoint")
	}

	state, err := control.LoadRuntimeState(e.dataDir)
	if err != nil {
		return "", err
	}

	binding, ok := state.Binding(profileID)
	if !ok {
		return "", labruntime.Errorf(CodeProfileNotBound, "the profile has no runtime binding")
	}

	if e.endpoints.recovering(profileID) {
		return "", labruntime.Errorf(CodeProfileRecovering, "the profile's route is being recovered")
	}

	return binding.RuntimeID, nil
}

// StartProfileEndpoints stops at the first that fails: the profile's others would fail on the same
// hold, and those already started stay served.
func (e *labEngine) StartProfileEndpoints(ctx context.Context, profileID string, step Step) error {
	if err := step("check_profile", false); err != nil {
		return err
	}

	ids, err := e.stoppedEndpoints(profileID)
	if err != nil {
		return err
	}

	for _, id := range ids {
		if err := e.StartEndpoint(ctx, id, step); err != nil {
			return err
		}
	}

	return nil
}

// StopProfileEndpoints stops them all at once; the last one ends the profile's supervisor.
func (e *labEngine) StopProfileEndpoints(ctx context.Context, profileID string, step Step) error {
	if err := step("check_profile", false); err != nil {
		return err
	}

	if err := step("stop_listener", true); err != nil {
		return err
	}

	err := e.endpoints.stopAll(e.endpoints.servedFor(profileID), e.stopWait)

	// Waited for even after a late listener: an endpoint that ended on its own may have ended it.
	if ended := e.awaitEndedSupervisors(profileID); err == nil {
		err = ended
	}

	if err != nil {
		return err
	}

	return step("stopped", false)
}

func (r *endpointRegistry) servedFor(profileID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	ids := []string{}

	for id, s := range r.served {
		if s.endpoint.ProfileID == profileID {
			ids = append(ids, id)
		}
	}

	slices.Sort(ids)

	return ids
}
