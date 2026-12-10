package agent

import (
	"errors"
	"sort"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

// StageInventoryLegacyRole names a single-hop stage, stored without a role, in the inventory.
const StageInventoryLegacyRole = "legacy"

var ErrWGStageChanged = errors.New("staged WireGuard configurations changed; read the inventory again")

// WireGuardStageReference holds identifiers only, never config content.
type WireGuardStageReference struct {
	ProfileID string `json:"profile_id"`
	Role      string `json:"role"`
	StageID   string `json:"stage_id"`
}

func inventoryRole(key wireGuardStageKey) string {
	if key.role == "" {
		return StageInventoryLegacyRole
	}
	return key.role
}

func stageKey(profileID, role string) (wireGuardStageKey, bool) {
	switch {
	case role == StageInventoryLegacyRole:
		return wireGuardStageKey{profileID: profileID}, true
	case helperauth.ValidRouteStageRole(role):
		return wireGuardStageKey{profileID: profileID, role: role}, true
	}
	return wireGuardStageKey{}, false
}

func (v *WireGuardConfigVault) Inventory() ([]WireGuardStageReference, error) {
	if v == nil {
		return nil, errors.New("nil WireGuard vault")
	}

	v.mu.RLock()
	defer v.mu.RUnlock()

	if v.closed {
		return nil, ErrWGVaultClosed
	}

	items := make([]WireGuardStageReference, 0, len(v.entries))
	for key, entry := range v.entries {
		items = append(items, WireGuardStageReference{ProfileID: key.profileID, Role: inventoryRole(key), StageID: entry.id})
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].ProfileID != items[j].ProfileID {
			return items[i].ProfileID < items[j].ProfileID
		}
		return items[i].Role < items[j].Role
	})

	return items, nil
}

// RevokeChecked revokes the profile's stages only if they are exactly the expected set, compared and
// persisted under one write lock.
func (v *WireGuardConfigVault) RevokeChecked(profileID string, expected []WireGuardStageReference) error {
	if v == nil {
		return errors.New("nil WireGuard vault")
	}

	if !profileIDPattern.MatchString(profileID) || len(expected) == 0 {
		return errors.New("invalid checked revocation")
	}

	want := make(map[wireGuardStageKey]string, len(expected))
	for _, ref := range expected {
		key, ok := stageKey(ref.ProfileID, ref.Role)
		if !ok || ref.ProfileID != profileID || !stageIDPattern.MatchString(ref.StageID) {
			return errors.New("invalid checked revocation")
		}
		if _, repeated := want[key]; repeated {
			return errors.New("invalid checked revocation")
		}
		want[key] = ref.StageID
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	if v.closed {
		return ErrWGVaultClosed
	}

	current := 0
	for key, entry := range v.entries {
		if key.profileID != profileID {
			continue
		}
		current++
		if want[key] != entry.id {
			return ErrWGStageChanged
		}
	}

	if current == 0 {
		return ErrWGStageNotFound
	}
	if current != len(want) {
		return ErrWGStageChanged
	}

	return v.revokeLocked(profileID)
}
