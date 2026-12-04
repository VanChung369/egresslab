package desktop

import (
	"context"
	"slices"
	"testing"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
)

func TestDeleteProfileOnlyOnceNothingIsLeft(t *testing.T) {
	f := newEngineFixture(t, "")
	request := OperationRequest{Kind: OpDeleteProfile, ProfileID: f.profileID}

	if _, err := f.engine.Admit(request); code(err) != labops.CodeProfileHasEndpoints {
		t.Fatalf("with an endpoint: %v", err)
	}

	endpoint := f.store.Endpoints()[0]

	if err := f.engine.endpoints.claim(endpoint); err != nil {
		t.Fatal(err)
	}

	if err := f.store.DeleteEndpoint(endpoint.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := f.engine.Admit(request); code(err) != CodeEndpointActive {
		t.Fatalf("with a listener: %v", err)
	}

	if err := f.engine.DeleteProfile(context.Background(), f.profileID, f.step); code(err) != CodeEndpointActive {
		t.Fatalf("delete with a listener: %v", err)
	}

	f.engine.endpoints.unclaim(endpoint.ID)

	if _, err := f.engine.Admit(request); code(err) != labops.CodeProfileBound {
		t.Fatalf("with a binding: %v", err)
	}

	if err := f.engine.DeleteProfile(context.Background(), f.profileID, f.step); code(err) != labops.CodeProfileBound {
		t.Fatalf("delete with a binding: %v", err)
	}

	if _, err := control.UpdateRuntimeState(f.dataDir, func(s *control.RuntimeState) error {
		s.RemoveBinding(f.profileID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := f.engine.Admit(request); err != nil {
		t.Fatal(err)
	}

	f.steps = nil

	if err := f.engine.DeleteProfile(context.Background(), f.profileID, f.step); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(f.steps, []string{"check_profile", "delete_profile!"}) || len(f.store.Profiles()) != 0 {
		t.Fatalf("steps %v, profiles %v", f.steps, f.store.Profiles())
	}

	if _, err := f.engine.Admit(request); code(err) != CodeProfileNotFound {
		t.Fatalf("after the delete: %v", err)
	}

	if err := f.engine.DeleteProfile(context.Background(), f.profileID, f.step); code(err) != CodeProfileNotFound {
		t.Fatalf("a second delete: %v", err)
	}
}

func TestDeleteProfileSupervisedOrUnstored(t *testing.T) {
	f := newEngineFixture(t, "")

	if _, err := control.UpdateRuntimeState(f.dataDir, func(s *control.RuntimeState) error {
		s.RemoveBinding(f.profileID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	lock, err := control.LockProfileRecovery(f.root, f.profileID)
	if err != nil {
		t.Fatal(err)
	}

	if err := f.engine.DeleteProfile(context.Background(), f.profileID, f.step); code(err) != labops.CodeProfileSupervised {
		t.Fatalf("supervised: %v", err)
	}

	_ = lock.Close()

	if err := f.engine.DeleteProfile(context.Background(), f.profileID, f.step); code(err) != labops.CodeProfileHasEndpoints {
		t.Fatalf("with its endpoint: %v", err)
	}

	f.engine.profiles = nil

	if _, err := f.engine.Admit(OperationRequest{Kind: OpDeleteProfile, ProfileID: f.profileID}); code(err) != CodeOperationStore {
		t.Fatalf("without a store: %v", err)
	}
}
