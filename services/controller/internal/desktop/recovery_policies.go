package desktop

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const (
	recoveryPoliciesFile = "profile-recovery.json"

	CodeRecoveryPolicyUnavailable = "RECOVERY_POLICY_UNAVAILABLE"
)

type recoveryPolicyFile struct {
	Version  int                              `json:"version"`
	Profiles map[string]labops.RecoveryPolicy `json:"profiles"`
}

// RecoveryPolicyView is one profile's policy; a profile the user never set has the default.
type RecoveryPolicyView struct {
	ProfileID string `json:"profile_id"`
	labops.RecoveryPolicy
}

// recoveryPolicies keeps each profile's automatic recovery as the user approved it, in its own file:
// state.json stays as older controllers and the lab CLI read it.
type recoveryPolicies struct {
	path string
	mu   sync.Mutex
}

func newRecoveryPolicies(dataDir string) *recoveryPolicies {
	return &recoveryPolicies{path: filepath.Join(dataDir, recoveryPoliciesFile)}
}

func (p *recoveryPolicies) read() (map[string]labops.RecoveryPolicy, error) {
	var file recoveryPolicyFile

	found, err := readJSONFile(p.path, &file)
	if err != nil {
		return nil, err
	}

	if !found {
		return map[string]labops.RecoveryPolicy{}, nil
	}

	if file.Version != 1 || file.Profiles == nil {
		return nil, fmt.Errorf("read %s: unsupported content", recoveryPoliciesFile)
	}

	for id, policy := range file.Profiles {
		if err := policy.Validate(); err != nil {
			return nil, fmt.Errorf("read %s: profile %s: %w", recoveryPoliciesFile, id, err)
		}
	}

	return file.Profiles, nil
}

func (p *recoveryPolicies) policy(profileID string) (labops.RecoveryPolicy, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	policies, err := p.read()
	if err != nil {
		return labops.RecoveryPolicy{}, labruntime.Errorf(CodeRecoveryPolicyUnavailable, err.Error())
	}

	if policy, ok := policies[profileID]; ok {
		return policy, nil
	}

	return labops.DefaultRecoveryPolicy(), nil
}

func (p *recoveryPolicies) views(profileIDs []string) ([]RecoveryPolicyView, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	policies, err := p.read()
	if err != nil {
		return nil, labruntime.Errorf(CodeRecoveryPolicyUnavailable, err.Error())
	}

	items := []RecoveryPolicyView{}

	for _, id := range profileIDs {
		policy, ok := policies[id]
		if !ok {
			policy = labops.DefaultRecoveryPolicy()
		}

		items = append(items, RecoveryPolicyView{ProfileID: id, RecoveryPolicy: policy})
	}

	slices.SortFunc(items, func(a, b RecoveryPolicyView) int { return strings.Compare(a.ProfileID, b.ProfileID) })

	return items, nil
}

// set stores profileID's policy and forgets those of profiles no longer kept.
func (p *recoveryPolicies) set(profileID string, policy labops.RecoveryPolicy, kept func(profileID string) bool) error {
	if err := policy.Validate(); err != nil {
		return errInvalidRequest
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	policies, err := p.read()
	if err != nil {
		return labruntime.Errorf(CodeRecoveryPolicyUnavailable, err.Error())
	}

	for id := range policies {
		if !kept(id) {
			delete(policies, id)
		}
	}

	policies[profileID] = policy

	if err := writeJSONFile(p.path, recoveryPolicyFile{Version: 1, Profiles: policies}); err != nil {
		return labruntime.Errorf(CodeRecoveryPolicyUnavailable, err.Error())
	}

	return nil
}

// forget drops a deleted profile's policy; a profile created later with another ID never has it.
func (p *recoveryPolicies) forget(profileID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	policies, err := p.read()
	if err != nil {
		return err
	}

	if _, ok := policies[profileID]; !ok {
		return nil
	}

	delete(policies, profileID)

	return writeJSONFile(p.path, recoveryPolicyFile{Version: 1, Profiles: policies})
}
