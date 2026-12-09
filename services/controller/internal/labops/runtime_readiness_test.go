package labops

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const (
	readyRuntime = "runtime_0123456789abcdef0123456789abcdef"
	readyHelper  = "helper_0123456789abcdef0123456789abcdef"
	nextHelper   = "helper_fedcba9876543210fedcba9876543210"
	readyPin     = "9.9.9.9"
)

type readinessTransport struct {
	labruntime.HelperTransport

	infos       []control.LabHelperInfo
	infoCalls   int
	infoErr     error
	policy      control.LabMultiProbePolicy
	policyErr   error
	policyCalls int
	labs        []control.LabInfo
	labsErr     error
	checks      []control.LabCapability
	checkErr    error
	onCheck     func()
}

func (f *readinessTransport) HelperInfo(context.Context) (control.LabHelperInfo, error) {
	if f.infoErr != nil {
		return control.LabHelperInfo{}, f.infoErr
	}

	info := f.infos[min(f.infoCalls, len(f.infos)-1)]
	f.infoCalls++

	return info, nil
}

func (f *readinessTransport) MultiProbePolicy(context.Context) (control.LabMultiProbePolicy, error) {
	f.policyCalls++

	return f.policy, f.policyErr
}

func (f *readinessTransport) ListLabs(context.Context) ([]control.LabInfo, error) {
	return f.labs, f.labsErr
}

func (f *readinessTransport) CheckProvisioningCapability(_ context.Context, capability control.LabCapability) error {
	f.checks = append(f.checks, capability)
	if f.onCheck != nil {
		f.onCheck()
	}

	return f.checkErr
}

type readinessProvider struct {
	labruntime.RuntimeProvider

	kind, target string
	transport    *readinessTransport
}

func (p readinessProvider) Name() string                          { return p.kind + " " + p.target }
func (p readinessProvider) Kind() string                          { return p.kind }
func (p readinessProvider) Target() string                        { return p.target }
func (p readinessProvider) Transport() labruntime.HelperTransport { return p.transport }

type storeOnlyKeys struct {
	keystore.KeyStore

	public    ed25519.PublicKey
	publicErr error
	private   ed25519.PrivateKey
	signErr   error
	signs     int
}

func (k *storeOnlyKeys) PublicKey() (ed25519.PublicKey, error) { return k.public, k.publicErr }

func (k *storeOnlyKeys) Sign(message []byte) ([]byte, error) {
	k.signs++
	if k.signErr != nil {
		return nil, k.signErr
	}

	return ed25519.Sign(k.private, message), nil
}

type readinessFixture struct {
	session   *Session
	transport *readinessTransport
	provider  *readinessProvider
	keys      *storeOnlyKeys
	openErr   error
	info      control.LabHelperInfo
}

func newReadinessFixture(t *testing.T) *readinessFixture {
	t.Helper()

	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	fingerprint := control.LabPublicKeySHA256(public)
	info := control.LabHelperInfo{AuthorizationConfigured: true, HelperID: readyHelper, PublicKeySHA256: fingerprint,
		RuntimeID: readyRuntime, Interface: control.LabRouteTrafficInterface}

	f := &readinessFixture{info: info, keys: &storeOnlyKeys{public: public, private: private}}
	f.transport = &readinessTransport{
		infos: []control.LabHelperInfo{info},
		policy: control.LabMultiProbePolicy{Policy: control.LabMultiProbeV2Op, IdentIPv4: readyPin,
			HelperID: readyHelper, RuntimeID: readyRuntime, PublicKeySHA256: fingerprint},
		labs: []control.LabInfo{},
	}
	f.provider = &readinessProvider{kind: "lima", target: "egresslab", transport: f.transport}
	f.session = &Session{
		Deps: Deps{
			OpenKeys: func(string) (keystore.KeyStore, error) {
				if f.openErr != nil {
					return nil, f.openErr
				}

				return f.keys, nil
			},
			Now: time.Now,
		},
		DataDir:  t.TempDir(),
		Provider: f.provider,
		Ctx:      context.Background(),
	}

	return f
}

func (f *readinessFixture) withProvider(kind, target string) {
	f.provider.kind, f.provider.target = kind, target
	f.session.Provider = f.provider
}

func runtimeStateBytes(t *testing.T, dir string) []byte {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(dir, control.RuntimeStateFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		t.Fatal(err)
	}

	return data
}

func TestVerifyRuntimeReadiness(t *testing.T) {
	for _, level := range ReadinessInterfaces {
		f := newReadinessFixture(t)

		got, err := f.session.VerifyRuntimeReadiness(readyRuntime, level)
		if err != nil {
			t.Fatal(err)
		}

		want := RuntimeReadiness{RuntimeID: readyRuntime, HelperID: readyHelper,
			PublicKeySHA256: f.info.PublicKeySHA256, Interface: control.LabRouteTrafficInterface, Provider: "lima",
			Target: "egresslab", IdentityVerified: true, PolicyVerified: true, InventoryEmpty: true, ReadyForTrust: true}
		if got != want {
			t.Fatalf("readiness:\n got %+v\nwant %+v", got, want)
		}

		if f.transport.infoCalls != 2 {
			t.Fatalf("helper info read %d times", f.transport.infoCalls)
		}

		if runtimeStateBytes(t, f.session.DataDir) != nil {
			t.Fatal("readiness wrote the trusted runtimes")
		}
	}

	f := newReadinessFixture(t)
	f.transport.policy.Policy = control.LabRouteProbeOp
	if _, err := f.session.VerifyRuntimeReadiness(readyRuntime, control.LabRouteInterface); err != nil {
		t.Fatalf("route probe policy: %v", err)
	}
}

func TestVerifyRuntimeReadinessRefusals(t *testing.T) {
	unavailable := labruntime.Errorf(labruntime.CodeRuntimeUnavailable, "helper unreachable")
	storage := errors.New("secure storage locked")

	for _, tt := range []struct {
		name      string
		runtimeID string
		level     int
		change    func(*readinessFixture)
		code      string
		err       error
		identity  bool
	}{
		{name: "invalid runtime ID", runtimeID: "runtime_0123", code: labruntime.CodeInvalidRequest},
		{name: "unsupported level", level: control.LabRouteMonitorInterface, code: labruntime.CodeInvalidRequest},
		{name: "default WSL distribution", change: func(f *readinessFixture) { f.withProvider(wslProvider, "") },
			code: labruntime.CodeInvalidRequest},
		{name: "wrong runtime ID", runtimeID: "runtime_ffffffffffffffffffffffffffffffff",
			code: labruntime.CodeRuntimeUntrusted, identity: true},
		{name: "wrong public key", change: func(f *readinessFixture) {
			other, _, _ := ed25519.GenerateKey(rand.Reader)
			f.keys.public = other
		}, code: labruntime.CodeRuntimeUntrusted, identity: true},
		{name: "invalid helper epoch", change: func(f *readinessFixture) {
			f.transport.infos[0].HelperID = "helper_0123"
		}, code: labruntime.CodeRuntimeUntrusted, identity: true},
		{name: "authorization disabled", change: func(f *readinessFixture) {
			f.transport.infos[0] = control.LabHelperInfo{RuntimeID: readyRuntime, Interface: control.LabRouteTrafficInterface}
		}, code: labruntime.CodeRuntimeUntrusted, identity: true},
		{name: "interface below requirement", change: func(f *readinessFixture) {
			f.transport.infos[0].Interface = control.LabRouteMonitorInterface
		}, code: labruntime.CodeOperationDisabled, identity: true},
		{name: "interface below route level", level: control.LabRouteInterface, change: func(f *readinessFixture) {
			f.transport.infos[0].Interface = control.LabStageConfigInterface
		}, code: labruntime.CodeOperationDisabled, identity: true},
		{name: "policy for another helper", change: func(f *readinessFixture) {
			f.transport.policy.HelperID = nextHelper
		}, code: labruntime.CodeRuntimeUntrusted},
		{name: "policy for another runtime", change: func(f *readinessFixture) {
			f.transport.policy.RuntimeID = "runtime_ffffffffffffffffffffffffffffffff"
		}, code: labruntime.CodeRuntimeUntrusted},
		{name: "single-source policy", change: func(f *readinessFixture) {
			f.transport.policy.Policy = control.LabMultiProbeOp
		}, code: labruntime.CodeRuntimeUntrusted},
		{name: "policy unavailable", change: func(f *readinessFixture) {
			f.transport.policyErr = unavailable
		}, code: labruntime.CodeRuntimeUnavailable},
		{name: "non-empty inventory", change: func(f *readinessFixture) {
			f.transport.labs = []control.LabInfo{{ProfileID: "profile_0123456789abcdef0123456789abcdef"}}
		}, code: labruntime.CodeLabExists},
		{name: "inventory unavailable", change: func(f *readinessFixture) {
			f.transport.labsErr = unavailable
		}, code: labruntime.CodeRuntimeUnavailable},
		{name: "helper restart during verification", change: func(f *readinessFixture) {
			again := f.info
			again.HelperID = nextHelper
			f.transport.infos = append(f.transport.infos, again)
		}, code: labruntime.CodeStateUncertain},
		{name: "secure storage unavailable", change: func(f *readinessFixture) { f.openErr = storage }, err: storage},
		{name: "secure storage read failure", change: func(f *readinessFixture) { f.keys.publicErr = storage },
			err: storage},
		{name: "runtime unavailable", change: func(f *readinessFixture) { f.transport.infoErr = unavailable },
			code: labruntime.CodeRuntimeUnavailable},
		{name: "timeout", change: func(f *readinessFixture) { f.transport.infoErr = context.DeadlineExceeded },
			err: context.DeadlineExceeded},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newReadinessFixture(t)
			if tt.change != nil {
				tt.change(f)
			}

			runtimeID, level := readyRuntime, control.LabRouteTrafficInterface
			if tt.runtimeID != "" {
				runtimeID = tt.runtimeID
			}

			if tt.level != 0 {
				level = tt.level
			}

			got, err := f.session.VerifyRuntimeReadiness(runtimeID, level)
			if got != (RuntimeReadiness{}) {
				t.Fatalf("refused readiness returned %+v", got)
			}

			switch {
			case tt.err != nil && !errors.Is(err, tt.err):
				t.Fatalf("got %v, want %v", err, tt.err)
			case tt.err == nil && (err == nil || labruntime.ErrorCode(err) != tt.code):
				t.Fatalf("got %v, want %s", err, tt.code)
			}

			if tt.identity && f.transport.policyCalls != 0 {
				t.Fatal("the policy was read for a refused identity")
			}

			if _, err := f.session.TrustReadyRuntime(runtimeID, level); err == nil {
				t.Fatal("trust-ready-runtime accepted a refused runtime")
			}

			if runtimeStateBytes(t, f.session.DataDir) != nil {
				t.Fatal("a refused readiness changed the trusted runtimes")
			}
		})
	}
}

func TestTrustReadyRuntime(t *testing.T) {
	f := newReadinessFixture(t)
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	f.session.Now = func() time.Time { return now }

	trusted, err := f.session.TrustReadyRuntime(readyRuntime, control.LabRouteTrafficInterface)
	if err != nil {
		t.Fatal(err)
	}

	want := control.TrustedRuntime{ID: readyRuntime, Provider: "lima", Target: "egresslab",
		PublicKeySHA256: f.info.PublicKeySHA256, TrustedAt: now}
	if trusted != want || f.transport.infoCalls != 4 || len(f.transport.checks) != 1 {
		t.Fatalf("trusted %+v after %d helper info reads", trusted, f.transport.infoCalls)
	}

	state, err := control.LoadRuntimeState(f.session.DataDir)
	if err != nil {
		t.Fatal(err)
	}

	if stored, ok := state.RuntimeFor("lima", "egresslab"); !ok || stored != want {
		t.Fatalf("stored %+v", state)
	}

	before := runtimeStateBytes(t, f.session.DataDir)

	f.transport.infoCalls = 0
	f.transport.infos = []control.LabHelperInfo{f.info, func() control.LabHelperInfo {
		again := f.info
		again.HelperID = nextHelper
		return again
	}()}
	if _, err := f.session.TrustReadyRuntime(readyRuntime, control.LabRouteTrafficInterface); labruntime.ErrorCode(err) != labruntime.CodeStateUncertain {
		t.Fatalf("restart during trust: %v", err)
	}

	if !bytes.Equal(before, runtimeStateBytes(t, f.session.DataDir)) {
		t.Fatal("a refused trust changed the trusted runtimes")
	}

	other := newReadinessFixture(t)
	other.session.DataDir = f.session.DataDir
	other.withProvider("lima", "egresslab")
	other.transport.infos[0].RuntimeID = "runtime_ffffffffffffffffffffffffffffffff"
	other.transport.policy.RuntimeID = "runtime_ffffffffffffffffffffffffffffffff"
	if _, err := other.session.TrustReadyRuntime("runtime_ffffffffffffffffffffffffffffffff",
		control.LabRouteTrafficInterface); labruntime.ErrorCode(err) != labruntime.CodeRuntimeUntrusted {
		t.Fatalf("second runtime for a trusted target: %v", err)
	}

	if !bytes.Equal(before, runtimeStateBytes(t, f.session.DataDir)) {
		t.Fatal("a refused trust changed the trusted runtimes")
	}
}
