package desktop

import (
	"context"
	"crypto/ed25519"
	"slices"
	"testing"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
)

func TestRotateCredentialsOnlyWhileStopped(t *testing.T) {
	f := newEndpointFixture(t)
	keys := fakeKeys{seed: 7}
	f.engine.deps.OpenKeys = func(string) (keystore.KeyStore, error) { return keys, nil }

	request := OperationRequest{Kind: OpRotateCredentials, EndpointID: f.endpointID}
	rotate := func() error { return f.engine.RotateCredentials(context.Background(), f.endpointID, f.step) }

	before, err := control.LoadEndpointCredentials(f.dataDir, keys, f.endpointID)
	if err != nil {
		t.Fatal(err)
	}

	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	if _, err := f.engine.Admit(request); code(err) != CodeEndpointActive {
		t.Fatalf("admitted while served: %v", err)
	}

	if err := rotate(); code(err) != CodeEndpointActive {
		t.Fatalf("rotated while served: %v", err)
	}

	if err := f.stop(); err != nil {
		t.Fatal(err)
	}

	// The lab CLI's serve-endpoint holds the same lock.
	_, serving, err := control.ServedEndpointCredentials(f.dataDir, keys, f.endpointID)
	if err != nil {
		t.Fatal(err)
	}

	f.steps = nil

	if err := rotate(); code(err) != CodeEndpointActive || !slices.Equal(f.steps, []string{"check_endpoint", "rotate_credentials!"}) {
		t.Fatalf("rotated while another process serves: %v, steps %v", err, f.steps)
	}

	if status, _ := classify(rotate(), true); status != OpFailed {
		t.Fatalf("a refused rotation reads as %s", status)
	}

	_ = serving.Close()

	if err := rotate(); err != nil {
		t.Fatal(err)
	}

	after, err := control.LoadEndpointCredentials(f.dataDir, keys, f.endpointID)
	if err != nil || after == before {
		t.Fatalf("credentials kept: %v", err)
	}

	if _, err := f.engine.Admit(OperationRequest{Kind: OpRotateCredentials, EndpointID: "proxy_ffffffffffffffff"}); code(err) != CodeEndpointNotFound {
		t.Fatalf("unknown endpoint: %v", err)
	}
}

type keylessStore struct{ fakeKeys }

func (keylessStore) PublicKey() (ed25519.PublicKey, error) { return nil, keystore.ErrNoKey }

func TestRotateCredentialsWithoutAKeyChangesNothing(t *testing.T) {
	f := newEndpointFixture(t)
	f.engine.deps.OpenKeys = func(string) (keystore.KeyStore, error) { return keylessStore{}, nil }

	err := f.engine.RotateCredentials(context.Background(), f.endpointID, f.step)
	if status, code := classify(err, false); status != OpFailed || code != CodeKeysUnavailable || slices.Contains(f.steps, "rotate_credentials!") {
		t.Fatalf("%s %s, steps %v", status, code, f.steps)
	}
}
