package control

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func profileNames(profiles []RoutingProfile) []string {
	names := []string{}
	for _, p := range profiles {
		names = append(names, p.Name)
	}

	return names
}

func snapshotJSON(t *testing.T, store *Store) string {
	t.Helper()

	profiles, endpoints := store.Snapshot()

	data, err := json.Marshal(snapshot{Profiles: profiles, Endpoints: endpoints})
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

// requireStoreMatchesFile: the store serves what a reload reads, with these profile names.
func requireStoreMatchesFile(t *testing.T, store *Store, want ...string) {
	t.Helper()

	reloaded, err := NewStore(store.path)
	if err != nil {
		t.Fatal(err)
	}

	served, onDisk := snapshotJSON(t, store), snapshotJSON(t, reloaded)
	if served != onDisk || !slices.Equal(profileNames(store.Profiles()), want) {
		t.Fatalf("store %s, file %s, want profiles %v", served, onDisk, want)
	}
}

func TestStoreKeepsAnEditMadeWhileRunning(t *testing.T) {
	path := writeState(t, validStateJSON)

	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(strings.Replace(validStateJSON, `"Office"`, `"Edited"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := store.CreateProfile("Second"); err != nil {
		t.Fatal(err)
	}

	requireStoreMatchesFile(t, store, "Edited", "Second")
}

func TestStoreRefusesToWriteOverAnInvalidEdit(t *testing.T) {
	path := writeState(t, validStateJSON)

	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}

	broken := strings.Replace(validStateJSON, `"version": 1`, `"version": 9`, 1)
	if err := os.WriteFile(path, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := store.CreateProfile("Second"); err == nil {
		t.Fatal("wrote over an invalid state")
	}

	if got := stateFile(t, path); got != broken {
		t.Fatalf("the invalid state was replaced:\n%s", got)
	}
}

func TestStoreReadsAMissingFileAsEmpty(t *testing.T) {
	path := writeState(t, validStateJSON)

	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	if _, err := store.CreateProfile("Fresh"); err != nil {
		t.Fatal(err)
	}

	requireStoreMatchesFile(t, store, "Fresh")
}

func failDirectorySync(t *testing.T) {
	t.Helper()

	saved := syncStateDir
	syncStateDir = func(string) error { return errors.New("simulated directory sync failure") }
	t.Cleanup(func() { syncStateDir = saved })
}

// After the replace the change is visible, so the store keeps it; before, a refusal changes nothing.
func TestStoreKeepsAChangeWhoseSyncFailed(t *testing.T) {
	store, err := NewStore(writeState(t, validStateJSON))
	if err != nil {
		t.Fatal(err)
	}

	failDirectorySync(t)

	created, err := store.CreateProfile("Unsynced")
	if !errors.Is(err, ErrUnsynced) || created.ID == "" {
		t.Fatalf("create: %+v %v", created, err)
	}

	requireStoreMatchesFile(t, store, "Office", "Unsynced")

	if _, err := store.CreateProfile("unsynced"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate: %v", err)
	}

	requireStoreMatchesFile(t, store, "Office", "Unsynced")
}

// apiReply sends one request to a fresh API over store and decodes its error.
func apiReply(t *testing.T, store *Store, method, path, body string) (int, apiError) {
	t.Helper()

	ts := httptest.NewServer((&API{Store: store, Started: time.Now()}).Handler())
	defer ts.Close()

	req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var reply struct{ Error apiError }
	if resp.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil {
			t.Fatal(err)
		}
	}

	return resp.StatusCode, reply.Error
}

// A change in force whose sync failed answers STATE_UNSYNCED; one refused before the replace does not.
func TestAPIReportsAnUnsyncedSave(t *testing.T) {
	for name, c := range map[string]struct{ method, path, body, kept string }{
		"create profile":  {http.MethodPost, "/api/v1/profiles", `{"name": "Unsynced"}`, "Unsynced"},
		"delete endpoint": {http.MethodDelete, "/api/v1/endpoints/proxy_0123456789abcdef", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			store, err := NewStore(writeState(t, validStateJSON))
			if err != nil {
				t.Fatal(err)
			}

			failDirectorySync(t)

			status, reply := apiReply(t, store, c.method, c.path, c.body)
			if status != http.StatusInternalServerError || reply.Code != CodeStateUnsynced ||
				reply.Message != "The change was saved, but the disk did not confirm it" {
				t.Fatalf("%d %+v", status, reply)
			}

			if c.kept != "" {
				requireStoreMatchesFile(t, store, "Office", c.kept)
			} else if len(store.Endpoints()) != 0 {
				t.Fatalf("endpoint kept: %+v", store.Endpoints())
			}
		})
	}

	t.Run("failed before the replace", func(t *testing.T) {
		store, err := NewStore(writeState(t, validStateJSON))
		if err != nil {
			t.Fatal(err)
		}

		saved := replaceState
		replaceState = func(string, string) error { return errors.New("simulated replace failure") }
		t.Cleanup(func() { replaceState = saved })

		if status, reply := apiReply(t, store, http.MethodPost, "/api/v1/profiles", `{"name": "Second"}`); status != 500 ||
			reply.Code != CodeInternalError {
			t.Fatalf("%d %+v", status, reply)
		}
	})
}

// A save that fails before the replace leaves the store as the file is, with the edit it reloaded, and
// returns no value.
func TestStoreRollsBackToTheFileWhenASaveFails(t *testing.T) {
	const profileID, endpointID = "profile_0123456789abcdef", "proxy_0123456789abcdef"

	// A profile with an endpoint cannot be deleted.
	unattached := validStateJSON[:strings.Index(validStateJSON, `,
  "endpoints"`)] + "\n}"

	for name, c := range map[string]struct {
		state  string
		change func(*Store) (any, error)
	}{
		"create profile":  {validStateJSON, func(s *Store) (any, error) { return s.CreateProfile("Second") }},
		"rename profile":  {validStateJSON, func(s *Store) (any, error) { return s.RenameProfile(profileID, "Renamed") }},
		"delete profile":  {unattached, func(s *Store) (any, error) { return nil, s.DeleteProfile(profileID) }},
		"create endpoint": {validStateJSON, func(s *Store) (any, error) { return s.CreateEndpoint("Second", "socks5", profileID, 2080) }},
		"delete endpoint": {validStateJSON, func(s *Store) (any, error) { return nil, s.DeleteEndpoint(endpointID) }},
	} {
		t.Run(name, func(t *testing.T) {
			edited := strings.Replace(c.state, `"Office"`, `"Edited"`, 1)
			path := writeState(t, c.state)

			store, err := NewStore(path)
			if err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
				t.Fatal(err)
			}

			replaceErr := errors.New("simulated replace failure")
			saved := replaceState
			replaceState = func(string, string) error { return replaceErr }
			t.Cleanup(func() { replaceState = saved })

			value, err := c.change(store)
			if !errors.Is(err, replaceErr) || errors.Is(err, ErrUnsynced) {
				t.Fatalf("change: %v", err)
			}

			if value != nil && !reflect.ValueOf(value).IsZero() {
				t.Fatalf("returned %+v for a change not made", value)
			}

			if got := stateFile(t, path); got != edited {
				t.Fatalf("the file changed:\n%s", got)
			}

			requireStoreMatchesFile(t, store, "Edited")
		})
	}
}

func TestStoreDeletesAnEndpointAddedWhileRunning(t *testing.T) {
	path := writeState(t, strings.Replace(validStateJSON, `"proxy_0123456789abcdef"`, `"proxy_00000000000000ff"`, 1))

	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(validStateJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := store.DeleteEndpoint("proxy_0123456789abcdef"); err != nil {
		t.Fatal(err)
	}

	if len(store.Endpoints()) != 0 {
		t.Fatalf("endpoints %+v", store.Endpoints())
	}

	requireStoreMatchesFile(t, store, "Office")
}

// The endpoint is gone from the file, but a crash could restore it: its nonce stays.
func TestStoreKeepsTheNonceOfAnUnsyncedEndpointDeletion(t *testing.T) {
	path := writeState(t, validStateJSON)
	id := "proxy_0123456789abcdef"
	nonce := filepath.Join(filepath.Dir(path), endpointCredentialDir, id)

	if err := os.MkdirAll(filepath.Dir(nonce), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(nonce, []byte("nonce"), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}

	failDirectorySync(t)

	if err := store.DeleteEndpoint(id); !errors.Is(err, ErrUnsynced) {
		t.Fatalf("delete: %v", err)
	}

	if len(store.Endpoints()) != 0 {
		t.Fatalf("endpoints %+v", store.Endpoints())
	}

	requireStoreMatchesFile(t, store, "Office")

	if _, err := os.Stat(nonce); err != nil {
		t.Fatalf("nonce: %v", err)
	}
}
