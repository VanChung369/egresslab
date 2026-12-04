package desktop

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
)

func policyHandler(t *testing.T, f *engineFixture) http.Handler {
	t.Helper()

	gate := &sync.Mutex{}
	m := NewManager(t.TempDir(), &fakeEngine{}, gate, time.Now, nil)
	t.Cleanup(m.Wait)

	access := endpointAccess{dataDir: f.dataDir, registry: f.engine.endpoints,
		openKeys:        func(string) (keystore.KeyStore, error) { return fakeKeys{seed: 7}, nil },
		credentialsWait: time.Second, policies: f.engine.policies, profiles: f.store}

	return newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), access, testTargets(), nil, http.NotFoundHandler())
}

func readPolicies(t *testing.T, h http.Handler) []RecoveryPolicyView {
	t.Helper()

	rec := serve(t, h, "GET", "/recovery-policies", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}

	var reply struct{ Items []RecoveryPolicyView }
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}

	return reply.Items
}

func TestRecoveryPolicyRoutes(t *testing.T) {
	f := newEngineFixture(t, "")
	h := policyHandler(t, f)
	path := "/profiles/" + f.profileID + "/recovery"

	if got := readPolicies(t, h); len(got) != 1 || got[0].ProfileID != f.profileID || got[0].RecoveryPolicy != labops.DefaultRecoveryPolicy() {
		t.Fatalf("default: %+v", got)
	}

	for _, body := range []string{
		`{"enabled":true,"same_ip":true}`,
		`{"enabled":true,"same_ip":true,"max_attempts":0}`,
		`{"enabled":true,"same_ip":true,"max_attempts":21}`,
		`{"enabled":true,"same_ip":true,"max_attempts":3,"window":3600}`,
		`{"enabled":true,"same_ip":true,"max_attempts":3}{}`,
		`{"enabled":"yes","same_ip":true,"max_attempts":3}`,
		`{"enabled":true,"same_ip":true,"max_attempts":3,"pad":"` + strings.Repeat("x", maxPolicyRequest) + `"}`,
	} {
		if rec := serve(t, h, "PUT", path, body); rec.Code != http.StatusBadRequest || errorCode(t, rec) != CodeInvalidRequest {
			t.Fatalf("%.60s: %d %s", body, rec.Code, rec.Body)
		}
	}

	enabled := `{"enabled":true,"same_ip":false,"max_attempts":5}`

	if rec := serve(t, h, "PUT", "/profiles/profile_0123456789abcdef/recovery", enabled); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown profile: %d %s", rec.Code, rec.Body)
	}

	endpoint := f.store.Endpoints()[0]

	if err := f.engine.endpoints.claim(endpoint); err != nil {
		t.Fatal(err)
	}

	if rec := serve(t, h, "PUT", path, enabled); rec.Code != http.StatusConflict || errorCode(t, rec) != CodeEndpointActive {
		t.Fatalf("while served: %d %s", rec.Code, rec.Body)
	}

	f.engine.endpoints.unclaim(endpoint.ID)

	if rec := serve(t, h, "PUT", path, enabled); rec.Code != http.StatusOK {
		t.Fatalf("set: %d %s", rec.Code, rec.Body)
	}

	want := labops.RecoveryPolicy{Enabled: true, SameIP: false, MaxAttempts: 5}

	if got := readPolicies(t, h); len(got) != 1 || got[0].RecoveryPolicy != want {
		t.Fatalf("after the set: %+v", got)
	}

	if got, err := f.engine.policies.policy(f.profileID); err != nil || got != want {
		t.Fatalf("the engine reads %+v, %v", got, err)
	}

	if err := f.store.DeleteEndpoint(endpoint.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := control.UpdateRuntimeState(f.dataDir, func(s *control.RuntimeState) error {
		s.RemoveBinding(f.profileID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := f.engine.DeleteProfile(context.Background(), f.profileID, f.step); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(f.dataDir, recoveryPoliciesFile))
	if err != nil || strings.Contains(string(raw), f.profileID) {
		t.Fatalf("a deleted profile kept its policy: %s %v", raw, err)
	}

	if got := readPolicies(t, h); len(got) != 0 {
		t.Fatalf("after the delete: %+v", got)
	}
}

// An unreadable policy file reads as unavailable, to the app and to the start that reads it. No test
// runs listenEndpoint itself (docs/NEXT_MILESTONES.md, test gaps).
func TestUnreadablePoliciesAreUnavailable(t *testing.T) {
	f := newEngineFixture(t, "")
	h := policyHandler(t, f)

	if err := os.WriteFile(filepath.Join(f.dataDir, recoveryPoliciesFile), []byte(`{"version":1,"profiles":{"`+
		f.profileID+`":{"enabled":true,"same_ip":true,"max_attempts":99}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if rec := serve(t, h, "GET", "/recovery-policies", ""); rec.Code != http.StatusServiceUnavailable ||
		errorCode(t, rec) != CodeRecoveryPolicyUnavailable {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}

	if _, err := f.engine.policies.policy(f.profileID); code(err) != CodeRecoveryPolicyUnavailable {
		t.Fatalf("the engine read %v", err)
	}
}
