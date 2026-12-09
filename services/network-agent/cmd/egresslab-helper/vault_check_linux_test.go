//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
	"github.com/VanChung369/egresslab/services/network-agent/internal/helperipc"
)

func vaultFiles(t *testing.T, l vaultLayout) map[string]string {
	t.Helper()

	files := map[string]string{}
	for _, dir := range []string{l.keyDir, l.dataDir} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			files[filepath.Join(dir, entry.Name())] = string(data)
		}
	}

	return files
}

// checkVault runs vault-check and fails the test if it changed any vault file.
func checkVault(t *testing.T, l vaultLayout) (string, error) {
	t.Helper()

	before := vaultFiles(t, l)
	var out bytes.Buffer
	err := l.admin([]string{"vault-check"}, &out)
	if !maps.Equal(before, vaultFiles(t, l)) {
		t.Fatal("vault-check changed the vault")
	}

	return out.String(), err
}

func storedVaultVersion(t *testing.T, l vaultLayout) int {
	t.Helper()

	data, err := os.ReadFile(l.dataPath())
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}

	return file.Version
}

func requireVaultCompatible(t *testing.T, l vaultLayout) {
	t.Helper()

	out, err := checkVault(t, l)
	if err != nil || strings.TrimSpace(out) != `{"compatible":true,"vault_opened":true,"network_ready":false}` {
		t.Fatalf("vault-check: %q %v", out, err)
	}
}

func stageRoutes(t *testing.T, l vaultLayout) (entry, exit helperipc.StageInfo) {
	t.Helper()

	writeImport(t, l)
	config, err := os.ReadFile(l.importPath())
	if err != nil || os.Remove(l.importPath()) != nil {
		t.Fatal(err)
	}
	// An exit must be reached at a public IPv4 address; the documentation range is not one.
	config = bytes.Replace(config, []byte("198.51.100.7:51820"), []byte("1.0.0.9:51820"), 1)
	defer clear(config)

	vault, err := l.open()
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()

	if entry, err = vault.stageRouteConfig(vaultTestProfile, helperauth.StageRoleEntry, config); err != nil {
		t.Fatal(err)
	}
	if exit, err = vault.stageRouteConfig(vaultTestProfile, helperauth.StageRoleExit, config); err != nil {
		t.Fatal(err)
	}

	return entry, exit
}

func TestVaultCheckReadsEveryVaultVersion(t *testing.T) {
	l := testLayout(t)
	if err := l.initialize(); err != nil {
		t.Fatal(err)
	}

	// Freshly initialized, the vault has no data file, and the check must not write one.
	requireVaultCompatible(t, l)

	writeImport(t, l)
	single, _ := stageViaAdmin(t, l)
	if storedVaultVersion(t, l) != 1 {
		t.Fatal("a single stage was not stored as version 1")
	}
	requireVaultCompatible(t, l)

	entry, exit := stageRoutes(t, l)
	if storedVaultVersion(t, l) != 2 {
		t.Fatal("route stages were not stored as version 2")
	}
	requireVaultCompatible(t, l)

	vault, err := l.open()
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	if info, err := vault.readStage(vaultTestProfile); err != nil || info != single {
		t.Fatalf("legacy stage after the check: %+v %v", info, err)
	}
	for role, want := range map[string]helperipc.StageInfo{helperauth.StageRoleEntry: entry, helperauth.StageRoleExit: exit} {
		if info, err := vault.readRouteStage(vaultTestProfile, role); err != nil || info != want {
			t.Fatalf("%s stage after the check: %+v %v", role, info, err)
		}
	}
}

func TestVaultCheckRefusals(t *testing.T) {
	for name, tt := range map[string]struct {
		setup func(*testing.T, vaultLayout)
		want  string
	}{
		"pending import": {func(t *testing.T, l vaultLayout) { writeImport(t, l) }, "pending vault import"},
		"unsafe import": {func(t *testing.T, l vaultLayout) {
			writeImport(t, l)
			chmod(t, l.importPath(), 0o644)
		}, "unsafe pending vault import"},
		"missing key": {func(t *testing.T, l vaultLayout) {
			if err := os.Remove(l.keyPath()); err != nil {
				t.Fatal(err)
			}
		}, "vault key missing"},
		"wrong key": {func(t *testing.T, l vaultLayout) {
			writeMode(t, l.keyPath(), strings.Repeat("k", 32), 0o600)
		}, "compatibility check failed"},
		"corrupt data": {func(t *testing.T, l vaultLayout) {
			writeMode(t, l.dataPath(), "{not json", 0o600)
		}, "compatibility check failed"},
		"tampered ciphertext": {tamperCiphertext, "compatibility check failed"},
		"repeated entries": {func(t *testing.T, l vaultLayout) {
			data, err := os.ReadFile(l.dataPath())
			if err != nil {
				t.Fatal(err)
			}
			repeated := strings.Replace(string(data), `"entries": [`, `"entries": [], "entries": [`, 1)
			if repeated == string(data) {
				t.Fatal("no entries")
			}
			writeMode(t, l.dataPath(), repeated, 0o600)
		}, "compatibility check failed"},
		"unknown version": {func(t *testing.T, l vaultLayout) {
			data, err := os.ReadFile(l.dataPath())
			if err != nil {
				t.Fatal(err)
			}
			changed := strings.Replace(string(data), `"version": 1,`, `"version": 99,`, 1)
			if changed == string(data) {
				t.Fatal("no version to change")
			}
			writeMode(t, l.dataPath(), changed, 0o600)
		}, "unsupported version 99"},
	} {
		t.Run(name, func(t *testing.T) {
			l := testLayout(t)
			if err := l.initialize(); err != nil {
				t.Fatal(err)
			}
			writeImport(t, l)
			stageViaAdmin(t, l)

			tt.setup(t, l)
			if out, err := checkVault(t, l); err == nil || out != "" || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %q %v, want %q", out, err, tt.want)
			}
		})
	}
}

// A running helper holds the vault lock: the check says so rather than call the vault incompatible.
func TestVaultCheckWhileTheVaultIsInUse(t *testing.T) {
	l := testLayout(t)
	if err := l.initialize(); err != nil {
		t.Fatal(err)
	}

	vault, err := l.open()
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()

	if _, err := checkVault(t, l); err == nil || !strings.Contains(err.Error(), "vault is in use") {
		t.Fatalf("check while open: %v", err)
	}
}

func tamperCiphertext(t *testing.T, l vaultLayout) {
	data, err := os.ReadFile(l.dataPath())
	if err != nil {
		t.Fatal(err)
	}
	at := bytes.Index(data, []byte(`"ciphertext": "`)) + len(`"ciphertext": "`)
	if at < len(`"ciphertext": "`) {
		t.Fatal("no ciphertext")
	}
	if data[at] == 'A' {
		data[at] = 'B'
	} else {
		data[at] = 'A'
	}
	writeMode(t, l.dataPath(), string(data), 0o600)
}
