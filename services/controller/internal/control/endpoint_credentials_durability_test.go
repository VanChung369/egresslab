package control

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var errSimulatedCredentialWrite = errors.New("simulated credential write failure")

// failCredentialSync makes the credential folder sync fail for one folder.
func failCredentialSync(t *testing.T, failing string) {
	t.Helper()

	saved := syncCredentialDir
	syncCredentialDir = func(dir string) error {
		if dir == failing {
			return errSimulatedCredentialWrite
		}
		return saved(dir)
	}
	t.Cleanup(func() { syncCredentialDir = saved })
}

func failCredentialReplace(t *testing.T) {
	t.Helper()

	saved := replaceCredentialRecord
	replaceCredentialRecord = func(string, string) error { return errSimulatedCredentialWrite }
	t.Cleanup(func() { replaceCredentialRecord = saved })
}

func credentialRecord(t *testing.T, dir, endpointID string) []byte {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(dir, endpointCredentialDir, endpointID))
	if err != nil {
		t.Fatal(err)
	}

	return data
}

var customTestCredentials = EndpointCredentials{Username: "custom-user", Password: "custom-password-1"}

func writeCustomCredentials(t *testing.T, dir string, signer LabSigner, endpointID string) {
	t.Helper()

	record, err := sealCustomEndpointCredentials(signer, endpointID, customTestCredentials)
	if err != nil {
		t.Fatal(err)
	}

	folder := filepath.Join(dir, endpointCredentialDir)
	if err := writeEndpointCredentialRecord(dir, folder, filepath.Join(folder, endpointID), record); err != nil {
		t.Fatal(err)
	}
}

// A rotation that fails before its record replaces the old one keeps the old credentials; one whose
// replacement is in place but not durable is in force, and says so.
func TestCredentialRotationDurability(t *testing.T) {
	signer := newSeedSigner()

	kinds := []struct {
		name    string
		prepare func(t *testing.T, dir, endpointID string)
	}{
		{"generated", func(t *testing.T, dir, endpointID string) {
			if _, err := LoadEndpointCredentials(dir, signer, endpointID); err != nil {
				t.Fatal(err)
			}
		}},
		{"custom", func(t *testing.T, dir, endpointID string) { writeCustomCredentials(t, dir, signer, endpointID) }},
	}

	failures := []struct {
		name     string
		fail     func(t *testing.T, dir string)
		unsynced bool
	}{
		{"replacement fails", func(t *testing.T, _ string) { failCredentialReplace(t) }, false},
		{"data folder sync fails", func(t *testing.T, dir string) { failCredentialSync(t, dir) }, false},
		{"folder sync after the replacement fails", func(t *testing.T, dir string) {
			failCredentialSync(t, filepath.Join(dir, endpointCredentialDir))
		}, true},
	}

	for _, kind := range kinds {
		for _, failure := range failures {
			t.Run(kind.name+"/"+failure.name, func(t *testing.T) {
				dir, _, a, _ := credentialFixture(t)
				kind.prepare(t, dir, a)

				before, err := LoadEndpointCredentials(dir, signer, a)
				if err != nil {
					t.Fatal(err)
				}
				record := credentialRecord(t, dir, a)

				failure.fail(t, dir)

				rotated, err := RotateEndpointCredentials(dir, signer, a)
				after, loadErr := LoadEndpointCredentials(dir, signer, a)
				if loadErr != nil || rotated != (EndpointCredentials{}) {
					t.Fatalf("after the rotation: %v, rotation returned credentials", loadErr)
				}

				if !failure.unsynced {
					if err == nil || errors.Is(err, ErrEndpointNonceUnsynced) || after != before ||
						!bytes.Equal(credentialRecord(t, dir, a), record) {
						t.Fatalf("a rotation that failed before its replacement: %v", err)
					}
					return
				}

				if !errors.Is(err, ErrEndpointNonceUnsynced) || after == before || !credentialHex.MatchString(after.Password) {
					t.Fatalf("an unsynced rotation: %v", err)
				}
			})
		}
	}
}

// A first read whose record is in place but not durable says so; the next read returns that record.
func TestFirstCredentialReadWhoseSyncFailed(t *testing.T) {
	dir, _, a, _ := credentialFixture(t)
	signer := newSeedSigner()

	saved := syncCredentialDir
	failCredentialSync(t, filepath.Join(dir, endpointCredentialDir))

	if _, err := LoadEndpointCredentials(dir, signer, a); !errors.Is(err, ErrEndpointNonceUnsynced) {
		t.Fatalf("first read: %v", err)
	}

	record := credentialRecord(t, dir, a)
	syncCredentialDir = saved

	first, err := LoadEndpointCredentials(dir, signer, a)
	if err != nil || !bytes.Equal(credentialRecord(t, dir, a), record) {
		t.Fatalf("second read: %v", err)
	}

	if again, err := LoadEndpointCredentials(dir, signer, a); err != nil || again != first {
		t.Fatalf("third read: %v", err)
	}
}

func TestCredentialRecordRemoval(t *testing.T) {
	dir, _, a, b := credentialFixture(t)
	signer := newSeedSigner()
	folder := filepath.Join(dir, endpointCredentialDir)

	for _, id := range []string{a, b} {
		if _, err := LoadEndpointCredentials(dir, signer, id); err != nil {
			t.Fatal(err)
		}
	}

	if err := removeEndpointCredentialsRecord(dir, "../"+a); !errors.Is(err, ErrValidation) {
		t.Fatalf("invalid ID: %v", err)
	}

	if err := removeEndpointCredentialsRecord(dir, "proxy_0123456789abcdef"); err != nil {
		t.Fatalf("no record: %v", err)
	}

	lock, err := lockNamedFile(filepath.Join(dir, endpointCredentialLock))
	if err != nil {
		t.Fatal(err)
	}

	saved := endpointCredentialRemoveWait
	endpointCredentialRemoveWait = 100 * time.Millisecond
	t.Cleanup(func() { endpointCredentialRemoveWait = saved })

	if err := removeEndpointCredentialsRecord(dir, a); !errors.Is(err, ErrEndpointCredentialsBusy) || !credentialRecordExists(t, dir, a) {
		t.Fatalf("lock busy: %v", err)
	}

	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}

	var synced []string
	savedSync := syncCredentialDir
	syncCredentialDir = func(path string) error {
		synced = append(synced, path)
		return savedSync(path)
	}
	t.Cleanup(func() { syncCredentialDir = savedSync })

	if err := removeEndpointCredentialsRecord(dir, a); err != nil || credentialRecordExists(t, dir, a) ||
		len(synced) != 1 || synced[0] != folder {
		t.Fatalf("removal: %v, synced %v", err, synced)
	}

	syncCredentialDir = savedSync
	failCredentialSync(t, folder)

	if err := removeEndpointCredentialsRecord(dir, b); !errors.Is(err, errCredentialRemovalUnsynced) || credentialRecordExists(t, dir, b) {
		t.Fatalf("unsynced removal: %v", err)
	}
}

// A cleanup that fails leaves the deletion standing and logs what failed, without a path.
func TestDeletionLogsAnIncompleteCleanup(t *testing.T) {
	dir, store, a, b := credentialFixture(t)
	signer := newSeedSigner()

	for _, id := range []string{a, b} {
		if _, err := LoadEndpointCredentials(dir, signer, id); err != nil {
			t.Fatal(err)
		}
	}

	var logged bytes.Buffer
	savedOutput, savedFlags := log.Writer(), log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(savedOutput); log.SetFlags(savedFlags) })

	failCredentialSync(t, filepath.Join(dir, endpointCredentialDir))

	if err := store.DeleteEndpoint(a); err != nil {
		t.Fatalf("delete with an unsynced cleanup: %v", err)
	}

	lock, err := lockNamedFile(filepath.Join(dir, endpointCredentialLock))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	saved := endpointCredentialRemoveWait
	endpointCredentialRemoveWait = 100 * time.Millisecond
	t.Cleanup(func() { endpointCredentialRemoveWait = saved })

	if err := store.DeleteEndpoint(b); err != nil {
		t.Fatalf("delete with a busy cleanup: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
	if len(lines) != 2 ||
		lines[0] != "endpoint "+a+": credential record cleanup incomplete: the folder was not synced" ||
		lines[1] != "endpoint "+b+": credential record cleanup incomplete: the credentials lock is busy" ||
		strings.Contains(logged.String(), dir) {
		t.Fatalf("logged %q", logged.String())
	}

	if credentialRecordExists(t, dir, a) || !credentialRecordExists(t, dir, b) {
		t.Fatal("the records do not match the cleanups")
	}
}

// A record left by a crash before the cleanup brings nothing back: the endpoint stays deleted and no
// use of the record changes it.
func TestARecordLeftByACrashRestoresNothing(t *testing.T) {
	dir, store, a, _ := credentialFixture(t)
	signer := newSeedSigner()

	if _, err := LoadEndpointCredentials(dir, signer, a); err != nil {
		t.Fatal(err)
	}
	record := credentialRecord(t, dir, a)

	if err := store.DeleteEndpoint(a); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, endpointCredentialDir, a)
	if err := os.WriteFile(path, record, 0o600); err != nil {
		t.Fatal(err)
	}

	reloaded, err := NewStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range reloaded.Endpoints() {
		if endpoint.ID == a {
			t.Fatal("the deleted endpoint came back")
		}
	}

	if _, err := LoadEndpointCredentials(dir, signer, a); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read: %v", err)
	}
	if _, err := RotateEndpointCredentials(dir, signer, a); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rotation: %v", err)
	}
	if _, _, err := ServedEndpointCredentials(dir, signer, a); !errors.Is(err, ErrNotFound) {
		t.Fatalf("serving: %v", err)
	}
	if _, err := reloaded.UpdateEndpointPort(a, endpointPortBase); !errors.Is(err, ErrNotFound) {
		t.Fatalf("port change: %v", err)
	}

	if !bytes.Equal(credentialRecord(t, dir, a), record) {
		t.Fatal("the leftover record was changed")
	}
}

// A damaged record fails closed: neither a read nor a listener replaces it.
func TestADamagedRecordIsNeverReplacedByUse(t *testing.T) {
	dir, _, a, _ := credentialFixture(t)
	signer := newSeedSigner()
	damaged := []byte("not a nonce")

	if err := os.MkdirAll(filepath.Join(dir, endpointCredentialDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, endpointCredentialDir, a), damaged, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := LoadEndpointCredentials(dir, signer, a); !errors.Is(err, ErrEndpointCredentialsDamaged) {
		t.Fatalf("read: %v", err)
	}
	if _, _, err := ServedEndpointCredentials(dir, signer, a); !errors.Is(err, ErrEndpointCredentialsDamaged) {
		t.Fatalf("serving: %v", err)
	}

	if !bytes.Equal(credentialRecord(t, dir, a), damaged) {
		t.Fatal("the damaged record was replaced")
	}
}
