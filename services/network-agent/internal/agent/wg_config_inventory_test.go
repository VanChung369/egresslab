package agent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

const (
	inventoryEndpoint = "1.0.0.9:51820"
	inventoryProfileC = "profile_00112233445566ff"
	readerQueueWait   = 50 * time.Millisecond
)

func inventoryConfig() []byte {
	return []byte(replaced("vpn.example.com:51820", inventoryEndpoint))
}

func openInventoryVault(t *testing.T, paths storePaths) *WireGuardConfigVault {
	t.Helper()
	vault, err := OpenPersistentWireGuardConfigVault(openStore(t, paths))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vault.Close)
	return vault
}

type stagedProfile struct {
	legacy, entry, exit string
}

func stageAllRoles(t *testing.T, vault *WireGuardConfigVault, profileID string) stagedProfile {
	t.Helper()
	config := inventoryConfig()
	defer clear(config)
	legacy, err := vault.StageManagedConfig(profileID, config)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := vault.StageRouteConfig(profileID, helperauth.StageRoleEntry, config)
	if err != nil {
		t.Fatal(err)
	}
	exit, err := vault.StageRouteConfig(profileID, helperauth.StageRoleExit, config)
	if err != nil {
		t.Fatal(err)
	}
	return stagedProfile{legacy: legacy.StageID, entry: entry.StageID, exit: exit.StageID}
}

func (s stagedProfile) refs(profileID string) []WireGuardStageReference {
	return []WireGuardStageReference{
		{ProfileID: profileID, Role: helperauth.StageRoleEntry, StageID: s.entry},
		{ProfileID: profileID, Role: helperauth.StageRoleExit, StageID: s.exit},
		{ProfileID: profileID, Role: StageInventoryLegacyRole, StageID: s.legacy},
	}
}

func mustInventory(t *testing.T, vault *WireGuardConfigVault) []WireGuardStageReference {
	t.Helper()
	items, err := vault.Inventory()
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func TestInventoryOfAnEmptyVaultIsAnEmptyList(t *testing.T) {
	items := mustInventory(t, NewWireGuardConfigVault())
	if items == nil || len(items) != 0 {
		t.Fatalf("empty inventory: %#v", items)
	}
	data, err := json.Marshal(items)
	if err != nil || string(data) != "[]" {
		t.Fatalf("encoded: %s %v", data, err)
	}
}

func TestInventoryNamesEveryRoleInAStableOrder(t *testing.T) {
	vault := openInventoryVault(t, newStorePaths(t))
	b := stageAllRoles(t, vault, vaultProfileB)
	a := stageAllRoles(t, vault, vaultProfileA)

	want := append(a.refs(vaultProfileA), b.refs(vaultProfileB)...)
	for range 3 {
		if got := mustInventory(t, vault); !reflect.DeepEqual(got, want) {
			t.Fatalf("inventory:\n got %+v\nwant %+v", got, want)
		}
	}
}

func TestInventoryCarriesIdentifiersOnly(t *testing.T) {
	vault := openInventoryVault(t, newStorePaths(t))
	stageAllRoles(t, vault, vaultProfileA)

	data, err := json.Marshal(mustInventory(t, vault))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{demoKey(1), demoKey(2), "1.0.0.9", "10.2.0", "fd00:", "PrivateKey"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("inventory reveals %q", secret)
		}
	}

	var decoded []map[string]string
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	roles := map[string]bool{StageInventoryLegacyRole: true, helperauth.StageRoleEntry: true, helperauth.StageRoleExit: true}
	for _, item := range decoded {
		if len(item) != 3 || item["profile_id"] != vaultProfileA || !roles[item["role"]] || !stageIDPattern.MatchString(item["stage_id"]) {
			t.Fatalf("inventory item: %v", item)
		}
	}
}

func TestInventoryRefusesAClosedVault(t *testing.T) {
	vault := NewWireGuardConfigVault()
	vault.Close()
	if _, err := vault.Inventory(); !errors.Is(err, ErrWGVaultClosed) {
		t.Fatalf("closed: %v", err)
	}
	if err := vault.RevokeChecked(vaultProfileA, []WireGuardStageReference{
		{ProfileID: vaultProfileA, Role: StageInventoryLegacyRole, StageID: "wgstage_" + strings.Repeat("a", 32)},
	}); !errors.Is(err, ErrWGVaultClosed) {
		t.Fatalf("closed revoke: %v", err)
	}
	var none *WireGuardConfigVault
	if _, err := none.Inventory(); err == nil {
		t.Fatal("nil vault listed")
	}
	if err := none.RevokeChecked(vaultProfileA, nil); err == nil {
		t.Fatal("nil vault revoked")
	}
}

func TestCheckedRevokeRemovesExactlyTheExpectedProfile(t *testing.T) {
	paths := newStorePaths(t)
	vault := openInventoryVault(t, paths)
	a := stageAllRoles(t, vault, vaultProfileA)
	b := stageAllRoles(t, vault, vaultProfileB)

	if err := vault.RevokeChecked(vaultProfileA, a.refs(vaultProfileA)); err != nil {
		t.Fatal(err)
	}
	if got := mustInventory(t, vault); !reflect.DeepEqual(got, b.refs(vaultProfileB)) {
		t.Fatalf("after revoke: %+v", got)
	}
	if err := vault.RevokeChecked(vaultProfileA, a.refs(vaultProfileA)); !errors.Is(err, ErrWGStageNotFound) {
		t.Fatalf("second revoke: %v", err)
	}
	vault.Close()

	if got := mustInventory(t, openInventoryVault(t, paths)); !reflect.DeepEqual(got, b.refs(vaultProfileB)) {
		t.Fatalf("reopened: %+v", got)
	}
}

func TestCheckedRevokeRefusesAnyOtherSet(t *testing.T) {
	vault := openInventoryVault(t, newStorePaths(t))
	a := stageAllRoles(t, vault, vaultProfileA)
	b := stageAllRoles(t, vault, vaultProfileB)
	config := inventoryConfig()
	defer clear(config)
	routeOnly := map[string]string{}
	for _, role := range []string{helperauth.StageRoleEntry, helperauth.StageRoleExit} {
		status, err := vault.StageRouteConfig(inventoryProfileC, role, config)
		if err != nil {
			t.Fatal(err)
		}
		routeOnly[role] = status.StageID
	}
	before := mustInventory(t, vault)
	other := "wgstage_" + strings.Repeat("e", 32)
	full := a.refs(vaultProfileA)

	changed := map[string]struct {
		profileID string
		refs      []WireGuardStageReference
	}{
		"entry changed":     {vaultProfileA, []WireGuardStageReference{{vaultProfileA, helperauth.StageRoleEntry, other}, full[1], full[2]}},
		"exit changed":      {vaultProfileA, []WireGuardStageReference{full[0], {vaultProfileA, helperauth.StageRoleExit, other}, full[2]}},
		"legacy changed":    {vaultProfileA, []WireGuardStageReference{full[0], full[1], {vaultProfileA, StageInventoryLegacyRole, other}}},
		"a stage not named": {vaultProfileA, full[:2]},
		"a stage gone": {inventoryProfileC, []WireGuardStageReference{
			{inventoryProfileC, helperauth.StageRoleEntry, routeOnly[helperauth.StageRoleEntry]},
			{inventoryProfileC, helperauth.StageRoleExit, routeOnly[helperauth.StageRoleExit]},
			{inventoryProfileC, StageInventoryLegacyRole, other},
		}},
	}
	invalid := map[string][]WireGuardStageReference{
		"empty":           {},
		"other profile":   {full[0], full[1], {vaultProfileB, StageInventoryLegacyRole, b.legacy}},
		"repeated role":   {full[0], full[0], full[2]},
		"unknown role":    {full[0], full[1], {vaultProfileA, "single", a.legacy}},
		"empty role":      {full[0], full[1], {vaultProfileA, "", a.legacy}},
		"bad stage ID":    {full[0], full[1], {vaultProfileA, StageInventoryLegacyRole, "stage_0123456789abcdef"}},
		"another profile": b.refs(vaultProfileB),
	}

	for name, tc := range changed {
		if err := vault.RevokeChecked(tc.profileID, tc.refs); !errors.Is(err, ErrWGStageChanged) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, refs := range invalid {
		if err := vault.RevokeChecked(vaultProfileA, refs); err == nil || errors.Is(err, ErrWGStageChanged) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := mustInventory(t, vault); !reflect.DeepEqual(got, before) {
		t.Fatalf("a refused revoke changed the vault: %+v", got)
	}

	if _, err := vault.StageRouteConfig(vaultProfileB, helperauth.StageRoleEntry, config); err != nil {
		t.Fatal(err)
	}
	if err := vault.RevokeChecked(vaultProfileB, b.refs(vaultProfileB)); !errors.Is(err, ErrWGStageChanged) {
		t.Fatalf("restaged entry: %v", err)
	}
}

func TestCheckedRevokeThatCannotPersistKeepsTheStages(t *testing.T) {
	paths := newStorePaths(t)
	vault := openInventoryVault(t, paths)
	a := stageAllRoles(t, vault, vaultProfileA)

	if err := os.RemoveAll(filepath.Dir(paths.data)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Dir(paths.data), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := vault.RevokeChecked(vaultProfileA, a.refs(vaultProfileA)); err == nil {
		t.Fatal("revoke succeeded without persisting")
	}
	if got := mustInventory(t, vault); !reflect.DeepEqual(got, a.refs(vaultProfileA)) {
		t.Fatalf("failed revoke changed memory: %+v", got)
	}
}

func TestCheckedRevokeReleasesNoLockBetweenCheckAndRevoke(t *testing.T) {
	vault := openInventoryVault(t, newStorePaths(t))
	a := stageAllRoles(t, vault, vaultProfileA)

	vault.mu.RLock()
	revoked := make(chan error, 1)
	go func() {
		revoked <- vault.RevokeChecked(vaultProfileA, a.refs(vaultProfileA))
	}()
	for vault.mu.TryRLock() {
		vault.mu.RUnlock()
		select {
		case err := <-revoked:
			vault.mu.RUnlock()
			t.Fatalf("checked revoke returned without waiting for the lock: %v", err)
		default:
		}
		runtime.Gosched()
	}
	seen := make(chan []WireGuardStageReference, 1)
	go func() {
		items, _ := vault.Inventory()
		seen <- items
	}()
	time.Sleep(readerQueueWait)
	vault.mu.RUnlock()

	if err := <-revoked; err != nil {
		t.Fatal(err)
	}
	if items := <-seen; len(items) != 0 {
		t.Fatalf("a reader ran between the check and the revoke: %+v", items)
	}
}

func TestCheckedRevokeNeverRemovesAConcurrentRestage(t *testing.T) {
	vault := openInventoryVault(t, newStorePaths(t))
	config := inventoryConfig()
	defer clear(config)

	for range 50 {
		old, err := vault.StageManagedConfig(vaultProfileA, config)
		if err != nil {
			t.Fatal(err)
		}
		var restaged WireGuardStageStatus
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			restaged, err = vault.StageManagedConfig(vaultProfileA, config)
		}()
		var revokeErr error
		go func() {
			defer wg.Done()
			revokeErr = vault.RevokeChecked(vaultProfileA, []WireGuardStageReference{
				{ProfileID: vaultProfileA, Role: StageInventoryLegacyRole, StageID: old.StageID},
			})
		}()
		wg.Wait()
		if err != nil {
			t.Fatal(err)
		}
		if revokeErr != nil && !errors.Is(revokeErr, ErrWGStageChanged) {
			t.Fatal(revokeErr)
		}
		status, statusErr := vault.Status(vaultProfileA)
		if statusErr != nil || status.StageID != restaged.StageID {
			t.Fatalf("the restaged config was lost: %v", statusErr)
		}
	}
}
