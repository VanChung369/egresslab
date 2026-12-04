package labops

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const (
	stageRuntime      = "runtime_0123456789abcdef0123456789abcdef"
	otherStageRuntime = "runtime_ffffffffffffffffffffffffffffffff"
	stageHelper       = "helper_0123456789abcdef0123456789abcdef"
	stageID           = "wgstage_0123456789abcdef0123456789abcdef"
)

type testKeys struct{ private ed25519.PrivateKey }

func (k *testKeys) Initialize() error { return nil }

func (k *testKeys) PublicKey() (ed25519.PublicKey, error) {
	return k.private.Public().(ed25519.PublicKey), nil
}

func (k *testKeys) Sign(message []byte) ([]byte, error) { return ed25519.Sign(k.private, message), nil }

type stageTransport struct {
	labruntime.HelperTransport

	info       control.LabHelperInfo
	calls      int
	config     []byte
	capability control.LabCapability
}

func (f *stageTransport) HelperInfo(context.Context) (control.LabHelperInfo, error) {
	return f.info, nil
}

func (f *stageTransport) StageConfig(_ context.Context, profileID string, config []byte,
	capability control.LabCapability) (control.LabStageInfo, error) {
	f.calls++
	f.config, f.capability = bytes.Clone(config), capability

	return control.LabStageInfo{ProfileID: profileID, StageID: stageID, Compatible: true}, nil
}

type stageProvider struct {
	labruntime.RuntimeProvider

	transport *stageTransport
}

func (p stageProvider) Name() string                          { return "lima egresslab" }
func (p stageProvider) Kind() string                          { return "lima" }
func (p stageProvider) Target() string                        { return "egresslab" }
func (p stageProvider) Transport() labruntime.HelperTransport { return p.transport }

func stageSession(t *testing.T) (*Session, *stageTransport, string) {
	t.Helper()

	dir := t.TempDir()

	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	keys := &testKeys{private: private}
	public, _ := keys.PublicKey()
	fingerprint := control.LabPublicKeySHA256(public)

	store, err := control.NewStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	profile, err := store.CreateProfile("Import")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()

	if _, err := control.UpdateRuntimeState(dir, func(state *control.RuntimeState) error {
		if err := state.Trust(control.TrustedRuntime{ID: stageRuntime, Provider: "lima", Target: "egresslab",
			PublicKeySHA256: fingerprint, TrustedAt: now}); err != nil {
			return err
		}

		return state.Trust(control.TrustedRuntime{ID: otherStageRuntime, Provider: "lima", Target: "egresslab-b",
			PublicKeySHA256: fingerprint, TrustedAt: now})
	}); err != nil {
		t.Fatal(err)
	}

	transport := &stageTransport{info: control.LabHelperInfo{AuthorizationConfigured: true, HelperID: stageHelper,
		PublicKeySHA256: fingerprint, RuntimeID: stageRuntime, Interface: control.LabStageConfigInterface}}

	session := &Session{
		Deps: Deps{
			OpenKeys: func(string) (keystore.KeyStore, error) { return keys, nil },
			Now:      time.Now,
		},
		DataDir:     dir,
		Provider:    stageProvider{transport: transport},
		Ctx:         context.Background(),
		BindingWait: 50 * time.Millisecond,
	}

	return session, transport, profile.ID
}

func bindForStage(t *testing.T, dir string, binding control.RuntimeBinding) {
	t.Helper()

	if _, err := control.UpdateRuntimeState(dir, func(state *control.RuntimeState) error {
		return state.SetBinding(binding)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStageConfig(t *testing.T) {
	session, transport, profileID := stageSession(t)
	config := []byte("[Interface]\nPrivateKey = test\n")

	stage, err := session.StageConfig(profileID, config)
	if err != nil || stage.StageID != stageID || !bytes.Equal(transport.config, config) {
		t.Fatalf("stage: %+v %v", stage, err)
	}

	want := control.LabIntent{Operation: control.LabStageConfigOp, ProfileID: profileID,
		ConfigSHA256: control.WireGuardConfigSHA256(config)}
	if transport.capability.Claims.Intent != want || transport.capability.Claims.HelperID != stageHelper {
		t.Fatalf("capability: %+v", transport.capability.Claims)
	}

	bindForStage(t, session.DataDir, control.RuntimeBinding{ProfileID: profileID, RuntimeID: stageRuntime,
		Namespace: "egresslab-lab-0123456789abcdef", HelperEpoch: "helper_ffffffffffffffffffffffffffffffff",
		UpdatedAt: time.Now().UTC()})

	if _, err := session.StageConfig(profileID, config); err != nil || transport.calls != 2 {
		t.Fatalf("a lab of an earlier helper refused the stage: %v", err)
	}
}

func TestStageConfigRefusals(t *testing.T) {
	config := []byte("[Interface]\n")

	for name, tc := range map[string]struct {
		prepare func(t *testing.T, s *Session, f *stageTransport, profileID string)
		config  []byte
		code    string
	}{
		"empty config": {nil, nil, labruntime.CodeInvalidRequest},
		"config over 16 KiB": {nil, bytes.Repeat([]byte{'a'}, control.MaxWireGuardConfigBytes+1),
			labruntime.CodeInvalidRequest},
		"helper before interface 2": {func(t *testing.T, s *Session, f *stageTransport, _ string) {
			f.info.Interface = control.LabStageConfigInterface - 1
		}, config, labruntime.CodeOperationDisabled},
		"another helper key": {func(t *testing.T, s *Session, f *stageTransport, _ string) {
			f.info.PublicKeySHA256 = strings.Repeat("0", 64)
		}, config, labruntime.CodeRuntimeUntrusted},
		"bound to another runtime": {func(t *testing.T, s *Session, _ *stageTransport, profileID string) {
			bindForStage(t, s.DataDir, control.RuntimeBinding{ProfileID: profileID, RuntimeID: otherStageRuntime,
				UpdatedAt: time.Now().UTC()})
		}, config, labruntime.CodeOwnershipMismatch},
		"lab of this helper": {func(t *testing.T, s *Session, _ *stageTransport, profileID string) {
			bindForStage(t, s.DataDir, control.RuntimeBinding{ProfileID: profileID, RuntimeID: stageRuntime,
				Namespace: "egresslab-lab-0123456789abcdef", HelperEpoch: stageHelper, UpdatedAt: time.Now().UTC()})
		}, config, labruntime.CodeLabExists},
		"binding busy": {func(t *testing.T, s *Session, _ *stageTransport, profileID string) {
			unlock, err := s.LockBinding(context.Background(), profileID, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(unlock)
		}, config, labruntime.CodeLabBusy},
	} {
		t.Run(name, func(t *testing.T) {
			session, transport, profileID := stageSession(t)
			if tc.prepare != nil {
				tc.prepare(t, session, transport, profileID)
			}

			if _, err := session.StageConfig(profileID, tc.config); labruntime.ErrorCode(err) != tc.code || transport.calls != 0 {
				t.Fatalf("%v (%d calls)", err, transport.calls)
			}
		})
	}
}
