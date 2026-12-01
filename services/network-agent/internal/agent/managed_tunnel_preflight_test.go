package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedPreflightRejectsUncertainInventory(t *testing.T) {
	for _, mode := range []string{
		"missing namespace",
		"missing table",
		"missing policy",
		"foreign table",
		"duplicate table",
		"wrong mark",
		"faulted tunnel",
		"root link",
		"device in a sealed lab",
		"shared generation",
		"stray root link",
	} {
		t.Run(mode, func(t *testing.T) {
			f := newRegistryFixture(t)

			if err := f.connect(t, registryNSA, registryLinkA); err != nil {
				t.Fatal(err)
			}

			a := f.b.tunnels[registryNSA]
			ka, kb := f.kernels[registryNSA], f.kernels[registryNSB]

			switch mode {
			case "missing namespace":
				f.present[registryNSA] = false
			case "missing table":
				delete(f.tables, a.table)
			case "missing policy":
				delete(f.b.vpn.underlay, registryNSA)
			case "foreign table":
				f.extraTables = []string{"egresslab_ul_00000000000000cc"}
			case "duplicate table":
				f.extraTables = []string{a.table}
			case "wrong mark":
				ka.wrongMark = true
			case "faulted tunnel":
				a.faulted = true
			case "root link":
				ka.namespace = ""
			case "device in a sealed lab":
				kb.insideExtra = []managedLink{{Name: "veth0", Index: 31, Type: "ether"}}
			case "shared generation":
				if err := f.connect(t, registryNSB, registryLinkB); err != nil {
					t.Fatal(err)
				}

				f.b.tunnels[registryNSB].generation = a.generation
			case "stray root link":
				f.kernels[registryNSB].name, f.kernels[registryNSB].namespace = "egwg000000ff", ""
			}

			mutations := ka.mutations + kb.mutations
			wasFaulted := a.faulted
			tableCreates := kb.tableCreates

			if err := f.b.Preflight(context.Background()); !errors.Is(err, ErrRecoveryRequired) {
				t.Fatalf("unsafe inventory accepted: %v", err)
			}

			if ka.mutations+kb.mutations != mutations || f.b.tunnels[registryNSA] != a || a.faulted != wasFaulted ||
				kb.tableCreates != tableCreates {
				t.Fatal("the preflight changed managed resources")
			}
		})
	}
}

func TestManagedPreflightBesideHealthyTunnels(t *testing.T) {
	f := newRegistryFixture(t)
	f.connectBoth(t)

	a, b := f.b.tunnels[registryNSA], f.b.tunnels[registryNSB]

	if err := f.b.Preflight(context.Background()); err != nil {
		t.Fatal(err)
	}

	if f.b.tunnels[registryNSA] != a || f.b.tunnels[registryNSB] != b {
		t.Fatal("the preflight replaced existing attempts")
	}

	f.requireHealthy(t, registryNSA)
	f.requireHealthy(t, registryNSB)
}

// The public connect runs the managed preflight under the same lock: beside an unverified tunnel, B's
// connect changes nothing in the kernel; beside a healthy one, it connects.
func TestManagedConnectStageChecksInventory(t *testing.T) {
	for _, healthy := range []bool{false, true} {
		name := map[bool]string{false: "faulted tunnel beside", true: "healthy tunnel beside"}[healthy]

		t.Run(name, func(t *testing.T) {
			f := newRegistryFixture(t)

			if err := f.connect(t, registryNSA, registryLinkA); err != nil {
				t.Fatal(err)
			}

			// The config the fake kernel knows, as vpnTestConfig parses it.
			path := filepath.Join(t.TempDir(), "vpn.conf")
			config := strings.Replace(demoConfig(), "vpn.example.com:51820", "198.51.100.7:51820", 1)

			if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}

			vault := NewWireGuardConfigVault()
			defer vault.Close()

			stage, err := vault.StageFile(vaultProfileB, path)
			if err != nil {
				t.Fatal(err)
			}

			f.b.vault = vault
			f.names = append(f.names, registryLinkB)
			f.connecting = registryNSB

			a, kb := f.b.tunnels[registryNSA], f.kernels[registryNSB]
			a.faulted = !healthy

			err = f.b.ConnectStage(context.Background(), vaultProfileB, registryNSB, stage.StageID)

			if !healthy {
				if !errors.Is(err, ErrRecoveryRequired) || kb.mutations != 0 || kb.tableCreates != 0 ||
					f.b.tunnels[registryNSB] != nil {
					t.Fatalf("a tunnel was created beside an unverified one: %v", err)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			f.requireHealthy(t, registryNSA)
			f.requireHealthy(t, registryNSB)
		})
	}
}

func TestManagedPreflightRequiresItsOwnScanner(t *testing.T) {
	f := newRegistryFixture(t)

	other := *f.b.sealed.recovery
	other.manager = &NetNSLabManager{owned: map[string]struct{}{}}
	f.b.sealed.recovery = &other

	if err := f.b.Preflight(context.Background()); !errors.Is(err, ErrRecoveryRequired) {
		t.Fatalf("a scanner of another manager was used: %v", err)
	}
}
