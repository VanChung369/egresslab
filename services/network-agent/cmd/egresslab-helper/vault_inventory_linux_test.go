//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/VanChung369/egresslab/services/network-agent/internal/agent"
	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

const (
	inventoryOtherProfile = "profile_fedcba9876543210"
	importEndpoint        = "198.51.100.7"
	routeExitEndpoint     = "1.0.0.9"
)

type fileMark struct {
	data  []byte
	inode uint64
	mtime int64
}

func markFile(t *testing.T, path string) fileMark {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fileMark{data: data, inode: info.Sys().(*syscall.Stat_t).Ino, mtime: info.ModTime().UnixNano()}
}

func (m fileMark) same(other fileMark) bool {
	return bytes.Equal(m.data, other.data) && m.inode == other.inode && m.mtime == other.mtime
}

func initializedLayout(t *testing.T) vaultLayout {
	t.Helper()
	l := testLayout(t)
	if err := l.initialize(); err != nil {
		t.Fatal(err)
	}
	return l
}

func adminOutput(t *testing.T, l vaultLayout, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := l.admin(args, &out)
	return out.String(), err
}

func readInventory(t *testing.T, l vaultLayout) []agent.WireGuardStageReference {
	t.Helper()
	out, err := adminOutput(t, l, "vault-inventory")
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		Stages       []agent.WireGuardStageReference `json:"stages"`
		NetworkReady *bool                           `json:"network_ready"`
	}
	decoder := json.NewDecoder(strings.NewReader(out))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&report); err != nil || report.Stages == nil || report.NetworkReady == nil || *report.NetworkReady {
		t.Fatalf("inventory output %q: %v", out, err)
	}
	return report.Stages
}

// stageProfile stages a legacy config through vault-stage and the two route roles through the vault.
func stageProfile(t *testing.T, l vaultLayout, profileID string) map[string]string {
	t.Helper()
	writeImport(t, l)
	if _, err := adminOutput(t, l, "vault-stage", profileID); err != nil {
		t.Fatal(err)
	}
	writeImport(t, l)
	imported, err := os.ReadFile(l.importPath())
	if err != nil {
		t.Fatal(err)
	}
	config := bytes.Replace(imported, []byte(importEndpoint), []byte(routeExitEndpoint), 1)
	clear(imported)
	defer clear(config)
	if err := os.Remove(l.importPath()); err != nil {
		t.Fatal(err)
	}

	vault, err := l.open()
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	stages := map[string]string{}
	legacy, err := vault.Status(profileID)
	if err != nil {
		t.Fatal(err)
	}
	stages[agent.StageInventoryLegacyRole] = legacy.StageID
	for _, role := range []string{helperauth.StageRoleEntry, helperauth.StageRoleExit} {
		status, err := vault.StageRouteConfig(profileID, role, config)
		if err != nil {
			t.Fatal(err)
		}
		stages[role] = status.StageID
	}
	return stages
}

func revokeArgs(profileID string, stages map[string]string) []string {
	args := []string{"vault-revoke", profileID}
	for _, role := range []string{agent.StageInventoryLegacyRole, helperauth.StageRoleEntry, helperauth.StageRoleExit} {
		if id, ok := stages[role]; ok {
			args = append(args, role+"="+id)
		}
	}
	return args
}

func TestVaultInventoryOfAFreshVaultWritesNothing(t *testing.T) {
	l := initializedLayout(t)
	key := markFile(t, l.keyPath())

	out, err := adminOutput(t, l, "vault-inventory")
	if err != nil || out != "{\"stages\":[],\"network_ready\":false}\n" {
		t.Fatalf("fresh inventory %q: %v", out, err)
	}
	if !key.same(markFile(t, l.keyPath())) {
		t.Fatal("inventory changed the key")
	}
	if _, err := os.Lstat(l.dataPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("inventory created the data file: %v", err)
	}
}

func TestVaultInventoryListsIdentifiersOnly(t *testing.T) {
	l := initializedLayout(t)
	a := stageProfile(t, l, vaultTestProfile)
	b := stageProfile(t, l, inventoryOtherProfile)
	key, data := markFile(t, l.keyPath()), markFile(t, l.dataPath())

	out, err := adminOutput(t, l, "vault-inventory")
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{importEndpoint, routeExitEndpoint, "10.2.0.2", ":51820", "PrivateKey", "endpoint", "address"} {
		if strings.Contains(out, leak) {
			t.Fatalf("inventory reveals %q", leak)
		}
	}
	var raw struct {
		Stages []map[string]any `json:"stages"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatal(err)
	}
	for _, item := range raw.Stages {
		if len(item) != 3 {
			t.Fatalf("inventory item: %v", item)
		}
	}

	got := readInventory(t, l)
	want := []agent.WireGuardStageReference{}
	for _, profile := range []struct {
		id     string
		stages map[string]string
	}{{vaultTestProfile, a}, {inventoryOtherProfile, b}} {
		for _, role := range []string{helperauth.StageRoleEntry, helperauth.StageRoleExit, agent.StageInventoryLegacyRole} {
			want = append(want, agent.WireGuardStageReference{ProfileID: profile.id, Role: role, StageID: profile.stages[role]})
		}
	}
	if len(got) != len(want) {
		t.Fatalf("inventory %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("inventory %+v, want %+v", got, want)
		}
	}
	if !key.same(markFile(t, l.keyPath())) || !data.same(markFile(t, l.dataPath())) {
		t.Fatal("inventory changed the vault files")
	}
}

func TestVaultInventoryRefusesAnUnreadableVault(t *testing.T) {
	cases := map[string]func(t *testing.T, l vaultLayout){
		"corrupt data": func(t *testing.T, l vaultLayout) {
			writeMode(t, l.dataPath(), "{\"version\":1,\"entries\":[{\"nonce\":\"x\"}]}", 0o600)
		},
		"another key": func(t *testing.T, l vaultLayout) {
			writeMode(t, l.keyPath(), strings.Repeat("k", 32), 0o600)
		},
		"missing key": func(t *testing.T, l vaultLayout) {
			if err := os.Remove(l.keyPath()); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, damage := range cases {
		t.Run(name, func(t *testing.T) {
			l := initializedLayout(t)
			stageProfile(t, l, vaultTestProfile)
			damage(t, l)
			if out, err := adminOutput(t, l, "vault-inventory"); err == nil || out != "" {
				t.Fatalf("inventory of an unreadable vault: %q %v", out, err)
			}
		})
	}
}

func TestCheckedVaultRevokeRemovesOnlyTheNamedStages(t *testing.T) {
	l := initializedLayout(t)
	a := stageProfile(t, l, vaultTestProfile)
	b := stageProfile(t, l, inventoryOtherProfile)
	key := markFile(t, l.keyPath())

	if _, err := adminOutput(t, l, revokeArgs(vaultTestProfile, a)...); err != nil {
		t.Fatal(err)
	}

	got := readInventory(t, l)
	if len(got) != 3 {
		t.Fatalf("after revoke: %+v", got)
	}
	for _, ref := range got {
		if ref.ProfileID != inventoryOtherProfile || b[ref.Role] != ref.StageID {
			t.Fatalf("after revoke: %+v", got)
		}
	}
	if !key.same(markFile(t, l.keyPath())) {
		t.Fatal("revoke changed the key")
	}
	if _, err := adminOutput(t, l, revokeArgs(vaultTestProfile, a)...); !errors.Is(err, agent.ErrWGStageNotFound) {
		t.Fatalf("second revoke: %v", err)
	}
}

func TestCheckedVaultRevokeRefusesAStaleOrMalformedSet(t *testing.T) {
	l := initializedLayout(t)
	a := stageProfile(t, l, vaultTestProfile)
	data := markFile(t, l.dataPath())

	stale := map[string]string{}
	for role, id := range a {
		stale[role] = id
	}
	stale[helperauth.StageRoleExit] = "wgstage_" + strings.Repeat("0", 32)
	partial := map[string]string{helperauth.StageRoleEntry: a[helperauth.StageRoleEntry], helperauth.StageRoleExit: a[helperauth.StageRoleExit]}
	for name, stages := range map[string]map[string]string{"changed exit": stale, "legacy not named": partial} {
		if _, err := adminOutput(t, l, revokeArgs(vaultTestProfile, stages)...); !errors.Is(err, agent.ErrWGStageChanged) {
			t.Errorf("%s: %v", name, err)
		}
	}

	full := revokeArgs(vaultTestProfile, a)
	for _, args := range [][]string{
		append(full[:2:2], "entry"),
		append(full[:2:2], "entry="),
		append(full[:2:2], "single="+a[helperauth.StageRoleEntry]),
		append(full[:2:2], "entry=stage_0123456789abcdef"),
		append(full[:2:2], "entry:"+a[helperauth.StageRoleEntry]),
		append(full[:len(full):len(full)], "--force"),
		{"vault-revoke", "profile_x", full[2]},
		{"vault-stage", vaultTestProfile, full[2]},
		{"vault-inventory", vaultTestProfile},
	} {
		if _, err := adminOutput(t, l, args...); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%q: %v", args, err)
		}
	}

	if !data.same(markFile(t, l.dataPath())) {
		t.Fatal("a refused revoke changed the vault")
	}
	if got := readInventory(t, l); len(got) != 3 {
		t.Fatalf("stages after refusals: %+v", got)
	}
}

func TestVaultInventoryAndCheckedRevokeWaitForTheHelper(t *testing.T) {
	l := initializedLayout(t)
	a := stageProfile(t, l, vaultTestProfile)
	data := markFile(t, l.dataPath())

	running, err := l.open()
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"vault-inventory"}, revokeArgs(vaultTestProfile, a)} {
		if out, err := adminOutput(t, l, args...); err == nil || !strings.Contains(err.Error(), "vault is in use") || out != "" {
			t.Fatalf("%q while the helper holds the vault: %q %v", args, out, err)
		}
	}
	running.Close()

	if !data.same(markFile(t, l.dataPath())) {
		t.Fatal("a refused command changed the vault")
	}
	if got := readInventory(t, l); len(got) != 3 {
		t.Fatalf("stages: %+v", got)
	}
}
