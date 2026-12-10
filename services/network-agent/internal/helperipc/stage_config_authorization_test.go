package helperipc

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

type stageAuthFixture struct {
	labs     *LabLifecycle
	stager   *fakeStager
	private  ed25519.PrivateKey
	public   ed25519.PublicKey
	helperID string
	v        *helperauth.Verifier
	skew     time.Duration
}

func newStageAuthFixture(t *testing.T) *stageAuthFixture {
	t.Helper()

	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	f := &stageAuthFixture{labs: NewLabLifecycle(&fakeLifecycleBackend{}), stager: &fakeStager{}, private: private, public: public}
	f.helperID, f.v = f.startHelper(t)

	return f
}

func (f *stageAuthFixture) startHelper(t *testing.T) (string, *helperauth.Verifier) {
	t.Helper()

	id, err := helperauth.NewHelperID()
	if err != nil {
		t.Fatal(err)
	}

	v, err := helperauth.NewVerifierWithClock(f.public, id, func() time.Time { return time.Now().Add(f.skew) })
	if err != nil {
		t.Fatal(err)
	}

	return id, v
}

func (f *stageAuthFixture) request(t *testing.T, intent helperauth.Intent, signed helperauth.Intent, config []byte) Request {
	t.Helper()

	claims, err := helperauth.NewClaims(signed, f.helperID, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	token, err := helperauth.Mint(f.private, claims)
	if err != nil {
		t.Fatal(err)
	}

	return Request{Version: Version, Operation: intent.Operation, Intent: &intent, Capability: &token, Config: config}
}

func (f *stageAuthFixture) singleHop(t *testing.T) Request {
	t.Helper()

	config := []byte("[Interface]\n")
	intent := helperauth.Intent{Operation: helperauth.OpStageWireGuardConfig, ProfileID: lifecycleProfile, ConfigSHA256: ConfigSHA256(config)}

	return f.request(t, intent, intent, config)
}

func TestStageConfigRefusesAnExpiredCapability(t *testing.T) {
	f := newStageAuthFixture(t)
	req := f.singleHop(t)

	f.skew = helperauth.MaxTTL + 2*time.Second

	if _, err := f.labs.stageConfig(req, f.v, f.stager.stage); labCode(err) != CodeAuthorizationDenied || f.stager.calls != 0 {
		t.Fatalf("expired capability: %v, %d stages", err, f.stager.calls)
	}
}

func TestStageConfigRefusesACapabilityFromBeforeARestart(t *testing.T) {
	f := newStageAuthFixture(t)
	req := f.singleHop(t)

	_, restarted := f.startHelper(t)

	if _, err := f.labs.stageConfig(req, restarted, f.stager.stage); labCode(err) != CodeAuthorizationDenied || f.stager.calls != 0 {
		t.Fatalf("capability of the previous helper: %v, %d stages", err, f.stager.calls)
	}
}

func TestStageConfigBindsTheRole(t *testing.T) {
	f := newStageAuthFixture(t)
	config := []byte("[Interface]\n")
	exit := helperauth.Intent{Operation: helperauth.OpStageRouteWireGuard, ProfileID: lifecycleProfile,
		StageRole: helperauth.StageRoleExit, ConfigSHA256: ConfigSHA256(config)}
	entry := exit
	entry.StageRole = helperauth.StageRoleEntry

	var roles []string
	stager := func(role string) ConfigStager {
		return func(profileID string, config []byte) (StageInfo, error) {
			roles = append(roles, role)
			return StageInfo{ProfileID: profileID, StageID: testStageID, Compatible: true, Role: role}, nil
		}
	}

	if _, err := f.labs.stageConfig(f.request(t, exit, entry, config), f.v, stager(helperauth.StageRoleExit)); labCode(err) != CodeAuthorizationDenied {
		t.Fatalf("an entry capability staged an exit: %v", err)
	}

	if _, err := f.labs.stageConfig(f.request(t, exit, exit, config), f.v, stager(helperauth.StageRoleEntry)); err == nil ||
		labCode(err) == CodeAuthorizationDenied {
		t.Fatalf("a stage of the other role was reported as the exit: %v", err)
	}

	info, err := f.labs.stageConfig(f.request(t, exit, exit, config), f.v, stager(helperauth.StageRoleExit))
	if err != nil || info.Role != helperauth.StageRoleExit || len(roles) != 2 {
		t.Fatalf("exit stage: %+v %v %v", info, err, roles)
	}
}

func TestStageConfigCommitSeesTheSafetyState(t *testing.T) {
	for name, tc := range map[string]struct {
		set, clear func(*lifecycleSafety)
		code       string
	}{
		"ownership lost": {
			set:   func(s *lifecycleSafety) { s.ownershipLost = true },
			clear: func(s *lifecycleSafety) { s.ownershipLost = false },
			code:  CodeStateUncertain,
		},
		"creation blocked": {
			set:   func(s *lifecycleSafety) { s.blockNewCreation() },
			clear: func(s *lifecycleSafety) { s.blocked = false },
			code:  CodeStateUncertain,
		},
		"shut down": {
			set:   func(s *lifecycleSafety) { s.beginShutdown() },
			clear: func(s *lifecycleSafety) { s.closed = false },
			code:  labCode(errLabUnavailable),
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newStageAuthFixture(t)
			req := f.singleHop(t)

			tc.set(&f.labs.safety)

			if _, err := f.labs.stageConfig(req, f.v, f.stager.stage); labCode(err) != tc.code || f.stager.calls != 0 {
				t.Fatalf("staged under the block: %v, %d stages", err, f.stager.calls)
			}

			tc.clear(&f.labs.safety)

			if _, err := f.labs.stageConfig(req, f.v, f.stager.stage); err != nil || f.stager.calls != 1 {
				t.Fatalf("the refusal consumed the capability: %v", err)
			}

			if _, err := f.labs.stageConfig(req, f.v, f.stager.stage); !errors.Is(err, errLabAuthorization) {
				t.Fatalf("replay: %v", err)
			}
		})
	}
}
