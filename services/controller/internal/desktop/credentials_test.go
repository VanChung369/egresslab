package desktop

import (
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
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

// A rotation whose new record is in place but not yet durable reports neither success nor the old
// credentials: the caller reads them again.
func TestUnsyncedCredentialsAreUncertain(t *testing.T) {
	err := endpointCredentialsError(errors.Join(control.ErrEndpointNonceUnsynced, errors.New("simulated directory sync failure")))
	if labruntime.ErrorCode(err) != labruntime.CodeStateUncertain {
		t.Fatalf("unsynced credentials: %v", err)
	}

	if status, code := classify(err, true); status != OpUncertain || code != labruntime.CodeStateUncertain {
		t.Fatalf("an unsynced rotation reads as %s %s", status, code)
	}
	if code := labruntime.ErrorCode(credentialsReadError(errors.Join(control.ErrEndpointNonceUnsynced, errors.New("sync")))); code != labruntime.CodeStateUncertain {
		t.Fatalf("an unsynced first read reads as %s", code)
	}
}

// After a rotation the listener accepts only the new credentials.
func TestRotationRetiresTheOldCredentialsAtTheListener(t *testing.T) {
	f := newListenFixture(t)
	addr := loopbackAddr(f.port)

	authenticates := func(credentials control.EndpointCredentials) bool {
		t.Helper()

		answer, err := socksConnect(addr, credentials, socksDestination)
		if err != nil {
			t.Fatal(err)
		}
		if answer.conn != nil {
			_ = answer.conn.Close()
		}

		return answer.auth == 0
	}

	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	old := f.credentials(t, f.endpointID)
	if !authenticates(old) {
		t.Fatal("the first credentials were refused")
	}

	if err := f.engine.RotateCredentials(t.Context(), f.endpointID, f.step); code(err) != CodeEndpointActive {
		t.Fatalf("rotated while served: %v", err)
	}

	if err := f.stop(); err != nil {
		t.Fatal(err)
	}

	if err := f.engine.RotateCredentials(t.Context(), f.endpointID, f.step); err != nil {
		t.Fatal(err)
	}

	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	rotated := f.credentials(t, f.endpointID)
	if rotated == old || authenticates(old) || !authenticates(rotated) {
		t.Fatal("the listener kept the old credentials or refused the new ones")
	}
}

// lostKeys has no key until Initialize makes one.
type lostKeys struct {
	fakeKeys
	made *bool
}

func (k lostKeys) Initialize() error {
	*k.made = true
	return nil
}

func (k lostKeys) PublicKey() (ed25519.PublicKey, error) {
	if !*k.made {
		return nil, keystore.ErrNoKey
	}
	return k.fakeKeys.PublicKey()
}

func (k lostKeys) Sign(message []byte) ([]byte, error) {
	if !*k.made {
		return nil, keystore.ErrNoKey
	}
	return k.fakeKeys.Sign(message)
}

// racedKeys has no key at the first signature, as when a concurrent request makes it meanwhile.
type racedKeys struct {
	fakeKeys
	signed, made *int
}

func (k racedKeys) Initialize() error {
	*k.made++
	return nil
}

func (k racedKeys) Sign(message []byte) ([]byte, error) {
	if *k.signed++; *k.signed == 1 {
		return nil, keystore.ErrNoKey
	}
	return k.fakeKeys.Sign(message)
}

// A request that saw no key, then finds credentials another request made with the new one, reads them.
func TestACredentialsReadAfterAConcurrentKey(t *testing.T) {
	f := newEndpointFixture(t)
	if _, err := control.LoadEndpointCredentials(f.dataDir, fakeKeys{seed: 7}, f.endpointID); err != nil {
		t.Fatal(err)
	}

	signed, made := 0, 0
	access := endpointAccess{dataDir: f.dataDir, registry: f.engine.endpoints, credentialsWait: time.Second,
		openKeys: func(context.Context, string) (keystore.KeyStore, error) {
			return racedKeys{fakeKeys{seed: 7}, &signed, &made}, nil
		}, reservationRoot: f.engine.deps.ReservationRoot}

	if read := access.credentials(t.Context(), f.endpointID); read.err != nil || made != 0 {
		t.Fatalf("read after a concurrent key: %v, keys made %d", read.err, made)
	}
}

// With the key gone, a credentials read makes no replacement while anything made with the old one
// remains: a stored endpoint's credentials, a trusted runtime, a reservation authority. A
// record left by a deleted endpoint does not count.
func TestACredentialsReadMakesNoReplacementKey(t *testing.T) {
	f := newEndpointFixture(t)

	if _, err := control.LoadEndpointCredentials(f.dataDir, fakeKeys{seed: 7}, f.endpointID); err != nil {
		t.Fatal(err)
	}

	made := false
	access := endpointAccess{dataDir: f.dataDir, registry: f.engine.endpoints, credentialsWait: time.Second,
		openKeys: func(context.Context, string) (keystore.KeyStore, error) {
			return lostKeys{fakeKeys{seed: 9}, &made}, nil
		}, reservationRoot: f.engine.deps.ReservationRoot}

	if read := access.credentials(t.Context(), f.endpointID); code(read.err) != CodeKeysUnavailable || made {
		t.Fatalf("read with the key lost: %v, key made %v", read.err, made)
	}

	record := filepath.Join(f.dataDir, "endpoint-credentials", f.endpointID)
	saved, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}

	if err := f.store.DeleteEndpoint(f.endpointID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, saved, 0o600); err != nil {
		t.Fatal(err)
	}

	next, err := f.store.CreateEndpoint("Next", control.ProxyProtocolSOCKS5, f.profileID, control.MaxProxyPort)
	if err != nil {
		t.Fatal(err)
	}

	refused := func(what string) {
		t.Helper()
		if read := access.credentials(t.Context(), next.ID); code(read.err) != CodeKeysUnavailable || made {
			t.Fatalf("read with %s: %v, key made %v", what, read.err, made)
		}
	}

	refused("a trusted runtime")

	if _, err := control.UpdateRuntimeState(f.dataDir, func(s *control.RuntimeState) error {
		s.RemoveBinding(f.profileID)
		return s.Untrust(testRuntime)
	}); err != nil {
		t.Fatal(err)
	}

	authority := t.TempDir()
	if _, err := control.InitializeReservationAuthority(authority, fakeKeys{seed: 7}); err != nil {
		t.Fatal(err)
	}

	access.reservationRoot = func() (string, error) { return authority, nil }
	refused("a reservation authority")

	opened, err := control.OpenReservationAuthority(authority, fakeKeys{seed: 7})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := opened.BeginRuntimeMaintenance("runtime_11111111111111111111111111111111"); err != nil {
		t.Fatal(err)
	}

	// Simulated loss of the marker and the journal, in a test directory only.
	for _, name := range []string{"reservation-authority.json", "egress-reservations.journal"} {
		if err := os.Remove(filepath.Join(authority, name)); err != nil {
			t.Fatal(err)
		}
	}

	refused("only a maintenance fence left of an authority")

	access.reservationRoot = nil
	refused("no known reservation root")

	access.reservationRoot = f.engine.deps.ReservationRoot
	if read := access.credentials(t.Context(), next.ID); read.err != nil || !made {
		t.Fatalf("read with nothing made with the old key: %v, key made %v", read.err, made)
	}
}
