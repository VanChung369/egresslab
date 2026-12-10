package labops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const deleteTestProfile = "profile_0123456789abcdef"

func deleteSession(t *testing.T) (*Session, string) {
	t.Helper()

	root := t.TempDir()

	return &Session{
		Deps: Deps{
			OpenKeys:        func(string) (keystore.KeyStore, error) { return nil, errors.New("no keys in this test") },
			ReservationRoot: func() (string, error) { return root, nil },
		},
		DataDir:     t.TempDir(),
		Ctx:         context.Background(),
		BindingWait: 50 * time.Millisecond,
	}, root
}

func TestDeleteProfileWithNothingLeft(t *testing.T) {
	s, _ := deleteSession(t)

	removed := ""
	if err := s.DeleteProfile(deleteTestProfile, func(id string) error { removed = id; return nil }); err != nil || removed != deleteTestProfile {
		t.Fatalf("%v, removed %q", err, removed)
	}
}

func TestDeleteProfileRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		profileID string
		setup     func(t *testing.T, s *Session, root string)
		code      string
	}{
		"an invalid id": {profileID: "../x", code: labruntime.CodeInvalidRequest},
		"a runtime binding": {
			setup: func(t *testing.T, s *Session, _ string) {
				if _, err := control.UpdateRuntimeState(s.DataDir, func(state *control.RuntimeState) error {
					if err := state.Trust(control.TrustedRuntime{ID: "runtime_00000000000000000000000000000001", Provider: "wsl",
						Target: "Ubuntu-A", PublicKeySHA256: strings.Repeat("a", 64), TrustedAt: time.Unix(1, 0)}); err != nil {
						return err
					}

					return state.SetBinding(control.RuntimeBinding{ProfileID: deleteTestProfile,
						RuntimeID: "runtime_00000000000000000000000000000001", UpdatedAt: time.Unix(1, 0)})
				}); err != nil {
					t.Fatal(err)
				}
			},
			code: CodeProfileBound,
		},
		"a recovery supervisor": {
			setup: func(t *testing.T, _ *Session, root string) {
				lock, err := control.LockProfileRecovery(root, deleteTestProfile)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = lock.Close() })
			},
			code: CodeProfileSupervised,
		},
		"a create-lab or unbind": {
			setup: func(t *testing.T, s *Session, _ string) {
				lock, err := control.LockProfileBinding(context.Background(), s.DataDir, deleteTestProfile, time.Second)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = lock.Close() })
			},
			code: labruntime.CodeLabBusy,
		},
		"an authority it cannot read": {
			setup: func(t *testing.T, _ *Session, root string) {
				if err := writeFile(filepath.Join(root, "egress-reservations.journal")); err != nil {
					t.Fatal(err)
				}
			},
			code: labruntime.CodeInternal,
		},
		"only a maintenance fence left of an authority": {
			setup: func(t *testing.T, _ *Session, root string) {
				if err := writeFile(filepath.Join(root, "runtime-maintenance.json")); err != nil {
					t.Fatal(err)
				}
			},
			code: labruntime.CodeInternal,
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, root := deleteSession(t)
			if tc.setup != nil {
				tc.setup(t, s, root)
			}

			profileID := deleteTestProfile
			if tc.profileID != "" {
				profileID = tc.profileID
			}

			removed := false
			err := s.DeleteProfile(profileID, func(string) error { removed = true; return nil })

			if labruntime.ErrorCode(err) != tc.code || removed {
				t.Fatalf("%v, removed %t", err, removed)
			}
		})
	}
}

func TestDeleteProfileStoreRefusals(t *testing.T) {
	store, err := control.NewStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	profile, err := store.CreateProfile("Kept")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := store.CreateEndpoint("Local", "socks5", profile.ID, 1080); err != nil {
		t.Fatal(err)
	}

	s, _ := deleteSession(t)

	if err := s.DeleteProfile(profile.ID, func(id string) error { return StoreDeleteError(store.DeleteProfile(id)) }); labruntime.ErrorCode(err) != CodeProfileHasEndpoints {
		t.Fatal(err)
	}

	if err := s.DeleteProfile(deleteTestProfile, func(id string) error { return StoreDeleteError(store.DeleteProfile(id)) }); labruntime.ErrorCode(err) != CodeProfileNotFound {
		t.Fatal(err)
	}

	if len(store.Profiles()) != 1 {
		t.Fatal("profile removed")
	}
}

func TestProfileDeleterForTheHTTPAPI(t *testing.T) {
	s, _ := deleteSession(t)

	removed := 0
	remove := func(string) error { removed++; return nil }

	deleter := ProfileDeleter(s.Deps, s.DataDir, remove)

	if err := deleter(context.Background(), "../x"); !errors.Is(err, control.ErrNotFound) {
		t.Fatalf("invalid id: %v", err)
	}

	lock, err := control.LockProfileBinding(context.Background(), s.DataDir, deleteTestProfile, time.Second)
	if err != nil {
		t.Fatal(err)
	}

	var refusal *control.ProfileRefusal
	if err := deleter(context.Background(), deleteTestProfile); !errors.As(err, &refusal) || refusal.Code != labruntime.CodeLabBusy {
		t.Fatalf("busy: %v", err)
	}

	_ = lock.Close()

	if err := deleter(context.Background(), deleteTestProfile); err != nil || removed != 1 {
		t.Fatalf("%v, removed %d", err, removed)
	}

	if err := ProfileDeleter(s.Deps, s.DataDir, func(string) error { return control.ErrNotFound })(context.Background(),
		deleteTestProfile); !errors.Is(err, control.ErrNotFound) {
		t.Fatalf("store refusal: %v", err)
	}
}

func TestReservationAuthorityAbsent(t *testing.T) {
	root := t.TempDir()

	for _, tc := range []struct {
		root   string
		absent bool
		fails  bool
	}{
		{root: filepath.Join(root, "missing"), absent: true},
		{root: root, absent: true},
		{root: "relative", fails: true},
	} {
		absent, err := control.ReservationAuthorityAbsent(tc.root)
		if absent != tc.absent || (err != nil) != tc.fails {
			t.Fatalf("%s: %t, %v", tc.root, absent, err)
		}
	}

	if err := writeFile(filepath.Join(root, "reservation-authority.json")); err != nil {
		t.Fatal(err)
	}

	if absent, err := control.ReservationAuthorityAbsent(root); absent || err != nil {
		t.Fatalf("marker present: %t, %v", absent, err)
	}
}

func writeFile(path string) error {
	return os.WriteFile(path, []byte("x"), 0o600)
}
