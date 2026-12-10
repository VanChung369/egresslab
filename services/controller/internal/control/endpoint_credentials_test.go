package control

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var credentialHex = regexp.MustCompile(`^[0-9a-f]+$`)

func credentialFixture(t *testing.T) (dir string, store *Store, a, b string) {
	t.Helper()

	dir = t.TempDir()

	store, err := NewStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	profile, err := store.CreateProfile("Credentials")
	if err != nil {
		t.Fatal(err)
	}

	first, err := store.CreateEndpoint("First", "socks5", profile.ID, 1080)
	if err != nil {
		t.Fatal(err)
	}

	second, err := store.CreateEndpoint("Second", "http-connect", profile.ID, 1081)
	if err != nil {
		t.Fatal(err)
	}

	return dir, store, first.ID, second.ID
}

func readNonce(t *testing.T, dir, endpointID string) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(dir, endpointCredentialDir, endpointID))
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func TestEndpointCredentialsStableAndRotatable(t *testing.T) {
	dir, _, a, b := credentialFixture(t)
	signer := newSeedSigner()

	first, err := LoadEndpointCredentials(dir, signer, a)
	if err != nil {
		t.Fatal(err)
	}

	if len(first.Username) != 16 || len(first.Password) != 32 ||
		!credentialHex.MatchString(first.Username) || !credentialHex.MatchString(first.Password) {
		t.Fatalf("unexpected credential shape: %d, %d characters", len(first.Username), len(first.Password))
	}

	if again, err := LoadEndpointCredentials(dir, signer, a); err != nil || again != first {
		t.Fatalf("credentials changed between loads: %v", err)
	}

	other, err := LoadEndpointCredentials(dir, signer, b)
	if err != nil || other.Username == first.Username || other.Password == first.Password {
		t.Fatalf("two endpoints share credentials: %v", err)
	}

	otherKey := &seedSigner{private: ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))}
	if derived, err := LoadEndpointCredentials(dir, otherKey, a); err != nil || derived.Password == first.Password {
		t.Fatalf("another key derived the same password: %v", err)
	}

	rotated, err := RotateEndpointCredentials(dir, signer, a)
	if err != nil || rotated.Username == first.Username || rotated.Password == first.Password {
		t.Fatalf("rotation kept the credentials: %v", err)
	}

	if again, err := LoadEndpointCredentials(dir, signer, a); err != nil || again != rotated {
		t.Fatalf("a load after the rotation: %v", err)
	}

	if again, err := LoadEndpointCredentials(dir, signer, b); err != nil || again != other {
		t.Fatalf("the rotation changed another endpoint: %v", err)
	}

	err = filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		for _, secret := range []string{first.Username, first.Password, rotated.Username, rotated.Password, other.Password} {
			if strings.Contains(string(data), secret) {
				t.Errorf("%s holds a credential", filepath.Base(path))
			}
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if nonce := readNonce(t, dir, a); !endpointNoncePattern.MatchString(nonce) {
		t.Fatal("unexpected nonce file")
	}
}

type shortSigner struct{ seedSigner }

func (shortSigner) Sign([]byte) ([]byte, error) { return []byte("short"), nil }

type refusingSigner struct{ seedSigner }

func (refusingSigner) Sign([]byte) ([]byte, error) { return nil, errors.New("the key is locked") }

func TestEndpointCredentialsRefusals(t *testing.T) {
	dir, _, a, b := credentialFixture(t)
	signer := newSeedSigner()

	for _, id := range []string{"", "../" + a, strings.ToUpper(a), "profile_0123456789abcdef"} {
		if _, err := LoadEndpointCredentials(dir, signer, id); !errors.Is(err, ErrValidation) {
			t.Fatalf("%q accepted: %v", id, err)
		}
	}

	if _, err := LoadEndpointCredentials(dir, signer, "proxy_0123456789abcdef"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an endpoint that is not stored: %v", err)
	}

	if entries, _ := os.ReadDir(filepath.Join(dir, endpointCredentialDir)); len(entries) != 0 {
		t.Fatalf("refused loads left %d nonces", len(entries))
	}

	// A failed signature writes nothing: neither a first nonce nor a rotation.
	for _, failing := range []LabSigner{&shortSigner{*signer}, &refusingSigner{*signer}} {
		if _, err := LoadEndpointCredentials(dir, failing, a); err == nil {
			t.Fatal("a failed signature was accepted")
		}
	}

	if _, err := os.Stat(filepath.Join(dir, endpointCredentialDir, a)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a failed first load wrote a nonce: %v", err)
	}

	before, err := LoadEndpointCredentials(dir, signer, a)
	if err != nil {
		t.Fatal(err)
	}

	nonce := readNonce(t, dir, a)

	if _, err := RotateEndpointCredentials(dir, &refusingSigner{*signer}, a); err == nil {
		t.Fatal("a rotation without a signature succeeded")
	}

	if readNonce(t, dir, a) != nonce {
		t.Fatal("a failed rotation replaced the nonce")
	}

	if after, err := LoadEndpointCredentials(dir, signer, a); err != nil || after != before {
		t.Fatalf("a failed rotation changed the credentials: %v", err)
	}

	// A damaged nonce is refused, never silently replaced; a rotation replaces it.
	if err := os.WriteFile(filepath.Join(dir, endpointCredentialDir, a), []byte("not a nonce"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := LoadEndpointCredentials(dir, signer, a); !errors.Is(err, ErrEndpointCredentialsDamaged) {
		t.Fatalf("damaged nonce: %v", err)
	}

	rotated, err := RotateEndpointCredentials(dir, signer, a)
	if err != nil {
		t.Fatal(err)
	}

	if loaded, err := LoadEndpointCredentials(dir, signer, a); err != nil || loaded != rotated {
		t.Fatalf("after replacing the damaged nonce: %v", err)
	}

	lock, err := lockNamedFile(filepath.Join(dir, endpointCredentialLock))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	saved := endpointCredentialLockWait
	endpointCredentialLockWait = 100 * time.Millisecond
	t.Cleanup(func() { endpointCredentialLockWait = saved })

	if _, err := LoadEndpointCredentials(dir, signer, b); !errors.Is(err, ErrEndpointCredentialsBusy) {
		t.Fatalf("locked credentials: %v", err)
	}
}

type lockedSigner struct {
	mu sync.Mutex
	seedSigner
}

func (s *lockedSigner) Sign(message []byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.seedSigner.Sign(message)
}

func TestEndpointCredentialsConcurrentFirstLoads(t *testing.T) {
	dir, _, a, _ := credentialFixture(t)
	signer := &lockedSigner{seedSigner: *newSeedSigner()}

	const loaders = 16

	results := make([]EndpointCredentials, loaders)
	errs := make([]error, loaders)

	var wg sync.WaitGroup

	for i := range loaders {
		wg.Add(1)

		go func() {
			defer wg.Done()
			results[i], errs[i] = LoadEndpointCredentials(dir, signer, a)
		}()
	}

	wg.Wait()

	for i := range loaders {
		if errs[i] != nil || results[i] != results[0] {
			t.Fatalf("loader %d: %v", i, errs[i])
		}
	}
}

func TestDeleteEndpointForgetsItsCredentials(t *testing.T) {
	dir, store, a, b := credentialFixture(t)
	signer := newSeedSigner()

	for _, id := range []string{a, b} {
		if _, err := LoadEndpointCredentials(dir, signer, id); err != nil {
			t.Fatal(err)
		}
	}

	if err := store.DeleteEndpoint(a); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(dir, endpointCredentialDir, a)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the deleted endpoint's nonce remains: %v", err)
	}

	for _, load := range []func(string, LabSigner, string) (EndpointCredentials, error){LoadEndpointCredentials, RotateEndpointCredentials} {
		if _, err := load(dir, signer, a); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a deleted endpoint: %v", err)
		}
	}

	if _, err := os.Stat(filepath.Join(dir, endpointCredentialDir, a)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a deleted endpoint got a new nonce: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, endpointCredentialDir, b)); err != nil {
		t.Fatalf("the other endpoint's nonce: %v", err)
	}

	// A credentials command holding the lock delays the removal, never the deletion's outcome.
	lock, err := lockNamedFile(filepath.Join(dir, endpointCredentialLock))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	saved := endpointCredentialRemoveWait
	endpointCredentialRemoveWait = 100 * time.Millisecond
	t.Cleanup(func() { endpointCredentialRemoveWait = saved })

	if err := store.DeleteEndpoint(b); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(dir, endpointCredentialDir, b)); err != nil {
		t.Fatalf("cleanup touched a record held by another credential operation: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadEndpointCredentials(dir, signer, b); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the deleted endpoint's credential record remained usable: %v", err)
	}
}

func TestServedEndpointCredentialsHoldTheRotation(t *testing.T) {
	dir, _, a, b := credentialFixture(t)
	signer := newSeedSigner()

	served, serving, err := ServedEndpointCredentials(dir, signer, a)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := RotateEndpointCredentials(dir, signer, a); !errors.Is(err, ErrEndpointServed) {
		t.Fatalf("rotation while served: %v", err)
	}

	if _, _, err := ServedEndpointCredentials(dir, signer, a); !errors.Is(err, ErrEndpointServed) {
		t.Fatalf("a second listener: %v", err)
	}

	if loaded, err := LoadEndpointCredentials(dir, signer, a); err != nil || loaded != served {
		t.Fatalf("a read while served: %v", err)
	}

	if _, err := RotateEndpointCredentials(dir, signer, b); err != nil {
		t.Fatalf("another endpoint: %v", err)
	}

	if err := serving.Close(); err != nil {
		t.Fatal(err)
	}

	rotated, err := RotateEndpointCredentials(dir, signer, a)
	if err != nil || rotated == served {
		t.Fatalf("rotation once stopped: %v", err)
	}

	if _, _, err := ServedEndpointCredentials(dir, &refusingSigner{}, a); err == nil {
		t.Fatal("a failed signature served")
	}

	if again, serving, err := ServedEndpointCredentials(dir, signer, a); err != nil || again != rotated {
		t.Fatalf("serving after a failed signature: %v", err)
	} else {
		_ = serving.Close()
	}
}

func TestServedEndpointIsNotDeleted(t *testing.T) {
	dir, store, a, _ := credentialFixture(t)
	signer := newSeedSigner()

	_, serving, err := ServedEndpointCredentials(dir, signer, a)
	if err != nil {
		t.Fatal(err)
	}

	if err := store.DeleteEndpoint(a); !errors.Is(err, ErrEndpointServed) || !errors.Is(err, ErrConflict) {
		t.Fatalf("deletion while served: %v", err)
	}

	if err := requireStoredEndpoint(dir, a); err != nil {
		t.Fatalf("the served endpoint was deleted: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, endpointCredentialDir, a)); err != nil {
		t.Fatalf("the served endpoint's nonce: %v", err)
	}

	if err := serving.Close(); err != nil {
		t.Fatal(err)
	}

	if err := store.DeleteEndpoint(a); err != nil {
		t.Fatalf("deletion once stopped: %v", err)
	}

	if err := store.DeleteEndpoint("../" + a); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an invalid id: %v", err)
	}
}

func TestServingAfterADeletionFindsItGone(t *testing.T) {
	saved := ProfileLockWait
	ProfileLockWait = 2 * time.Second
	t.Cleanup(func() { ProfileLockWait = saved })

	dir, _, a, _ := credentialFixture(t)

	deleting, err := lockEndpointServing(dir, a)
	if err != nil {
		t.Fatal(err)
	}

	served := make(chan error, 1)

	go func() {
		_, serving, err := ServedEndpointCredentials(dir, newSeedSigner(), a)
		if serving != nil {
			_ = serving.Close()
		}
		served <- err
	}()

	// Past its first check, the listener waits for the serving lock; the deletion commits meanwhile.
	time.Sleep(200 * time.Millisecond)

	other, err := NewStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	other.proxies = slices.DeleteFunc(other.proxies, func(endpoint ProxyEndpoint) bool { return endpoint.ID == a })
	if err := other.saveLocked(); err != nil {
		t.Fatal(err)
	}

	_ = deleting.Close()

	if err := <-served; !errors.Is(err, ErrNotFound) {
		t.Fatalf("served a deleted endpoint: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, endpointCredentialDir, a)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a deleted endpoint got a nonce: %v", err)
	}
}

// A port change that waited for the serving lock while a deletion committed restores nothing.
func TestPortUpdateAfterADeletionFindsItGone(t *testing.T) {
	saved := ProfileLockWait
	ProfileLockWait = 2 * time.Second
	t.Cleanup(func() { ProfileLockWait = saved })

	dir, _, a, _ := credentialFixture(t)

	updating, err := NewStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	deleting, err := lockEndpointServing(dir, a)
	if err != nil {
		t.Fatal(err)
	}

	updated := make(chan error, 1)

	go func() {
		_, err := updating.UpdateEndpointPort(a, MaxProxyPort)
		updated <- err
	}()

	// Past its first check, the port change waits for the serving lock; the deletion commits meanwhile.
	time.Sleep(200 * time.Millisecond)

	other, err := NewStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	other.proxies = slices.DeleteFunc(other.proxies, func(endpoint ProxyEndpoint) bool { return endpoint.ID == a })
	if err := other.saveLocked(); err != nil {
		t.Fatal(err)
	}

	_ = deleting.Close()

	if err := <-updated; !errors.Is(err, ErrNotFound) {
		t.Fatalf("moved a deleted endpoint: %v", err)
	}

	if err := requireStoredEndpoint(dir, a); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the deleted endpoint came back: %v", err)
	}
}

// A rotation that waited for the serving lock while a deletion committed writes no record.
func TestRotationAfterADeletionFindsItGone(t *testing.T) {
	saved := ProfileLockWait
	ProfileLockWait = 2 * time.Second
	t.Cleanup(func() { ProfileLockWait = saved })

	dir, _, a, _ := credentialFixture(t)

	deleting, err := lockEndpointServing(dir, a)
	if err != nil {
		t.Fatal(err)
	}

	served := make(chan error, 1)

	go func() {
		_, err := RotateEndpointCredentials(dir, newSeedSigner(), a)
		served <- err
	}()

	// Past its first check, the rotation waits for the serving lock; the deletion commits meanwhile.
	time.Sleep(200 * time.Millisecond)

	other, err := NewStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	other.proxies = slices.DeleteFunc(other.proxies, func(endpoint ProxyEndpoint) bool { return endpoint.ID == a })
	if err := other.saveLocked(); err != nil {
		t.Fatal(err)
	}

	_ = deleting.Close()

	if err := <-served; !errors.Is(err, ErrNotFound) {
		t.Fatalf("rotated a deleted endpoint: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, endpointCredentialDir, a)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a deleted endpoint got a nonce: %v", err)
	}
}
