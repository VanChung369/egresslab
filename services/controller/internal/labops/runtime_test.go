package labops

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func withReservationRoot(t *testing.T, session *Session) string {
	t.Helper()

	root := filepath.Join(t.TempDir(), "authority")
	session.ReservationRoot = func() (string, error) { return root, nil }

	return root
}

func TestUntrustUnusedRuntime(t *testing.T) {
	session, _, profileID := stageSession(t)
	withReservationRoot(t, session)
	bindForStage(t, session.DataDir, control.RuntimeBinding{ProfileID: profileID, RuntimeID: stageRuntime,
		UpdatedAt: time.Now().UTC()})

	if _, err := session.UntrustUnusedRuntime(stageRuntime); labruntime.ErrorCode(err) != CodeRuntimeInUse {
		t.Fatalf("bound runtime: %v", err)
	}

	if _, err := session.UntrustUnusedRuntime("runtime_00000000000000000000000000000009"); labruntime.ErrorCode(err) != labruntime.CodeRuntimeUntrusted {
		t.Fatalf("unknown runtime: %v", err)
	}

	state, err := session.UntrustUnusedRuntime(otherStageRuntime)
	if err != nil {
		t.Fatal(err)
	}

	stored, err := control.LoadRuntimeState(session.DataDir)
	if err != nil {
		t.Fatal(err)
	}

	for _, s := range []*control.RuntimeState{state, stored} {
		if len(s.Runtimes) != 1 || s.Runtimes[0].ID != stageRuntime || len(s.Bindings) != 1 {
			t.Fatalf("after untrust: %+v", s)
		}
	}
}

func TestUntrustWithAnAuthority(t *testing.T) {
	session, _, _ := stageSession(t)
	withReservationRoot(t, session)

	if _, err := session.InitReservations(); err != nil {
		t.Fatal(err)
	}

	state, err := session.UntrustRuntime(otherStageRuntime)
	if err != nil || len(state.Runtimes) != 1 || state.Runtimes[0].ID != stageRuntime {
		t.Fatalf("untrust with an empty journal: %+v, %v", state, err)
	}

	if _, err := session.UntrustRuntime(otherStageRuntime); labruntime.ErrorCode(err) != labruntime.CodeInvalidRequest {
		t.Fatalf("untrusted twice: %v", err)
	}
}

func TestUntrustRefusedWithoutAReadableJournal(t *testing.T) {
	cases := map[string]struct {
		setup func(t *testing.T, session *Session, root string)
		code  string
	}{
		"no authority root": {
			setup: func(_ *testing.T, session *Session, _ string) { session.ReservationRoot = nil },
			code:  CodeReservationUnavailable,
		},
		"only a maintenance fence left of an authority": {
			setup: func(t *testing.T, _ *Session, root string) {
				if err := os.MkdirAll(root, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := writeFile(filepath.Join(root, "runtime-maintenance.json")); err != nil {
					t.Fatal(err)
				}
			},
			code: CodeReservationUnavailable,
		},
		"damaged journal": {
			setup: func(t *testing.T, session *Session, root string) {
				if _, err := session.InitReservations(); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(root, "egress-reservations.journal")
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				data[len(data)-1] ^= 0xff
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			code: CodeReservationJournalCorrupt,
		},
		"another controller key": {
			setup: func(t *testing.T, session *Session, _ string) {
				if _, err := session.InitReservations(); err != nil {
					t.Fatal(err)
				}
				_, private, err := ed25519.GenerateKey(rand.Reader)
				if err != nil {
					t.Fatal(err)
				}
				session.OpenKeys = func(string) (keystore.KeyStore, error) { return &testKeys{private: private}, nil }
			},
			code: CodeReservationAuthorityMismatch,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			session, _, _ := stageSession(t)
			root := withReservationRoot(t, session)
			tc.setup(t, session, root)
			before := runtimeStateBytes(t, session.DataDir)

			abandon := func(id string) error {
				_, err := session.AbandonRuntime(id)
				return err
			}
			untrust := func(id string) error {
				_, err := session.UntrustRuntime(id)
				return err
			}
			untrustUnused := func(id string) error {
				_, err := session.UntrustUnusedRuntime(id)
				return err
			}
			for _, remove := range []func(string) error{untrust, untrustUnused, abandon} {
				if err := remove(otherStageRuntime); labruntime.ErrorCode(err) != tc.code {
					t.Fatalf("got %v, want %s", err, tc.code)
				}
			}

			if !bytes.Equal(runtimeStateBytes(t, session.DataDir), before) {
				t.Fatal("runtimes.json changed")
			}
		})
	}
}
