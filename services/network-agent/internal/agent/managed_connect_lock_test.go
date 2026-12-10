package agent

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

const connectLockWait = 100 * time.Millisecond

func requireGuardsOpen(t *testing.T, m *NetNSLabManager, namespace string) {
	t.Helper()

	release, ok := m.tryLockTrafficNamespace(namespace)
	if !ok || waitingCleanups(m) != 0 {
		t.Fatal("guards stayed closed after the connect gave up")
	}

	release()
}

func TestConnectStageGivesUpTheTopologyWaitWithItsContext(t *testing.T) {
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

	f := newRegistryFixture(t)
	f.b.vault = vault
	m := f.b.sealed.manager

	if err := f.connect(t, registryNSA, registryLinkA); err != nil {
		t.Fatal(err)
	}

	f.names = []string{registryLinkB}
	f.connecting = registryNSB
	tables := maps.Clone(f.tables)

	commands := 0
	f.onIP = func([]string) { commands++ }

	held, ok := m.tryLockTrafficNamespace(registryNSA)
	if !ok {
		t.Fatal("guard")
	}

	ctx, cancel := context.WithTimeout(context.Background(), connectLockWait)
	defer cancel()

	started := time.Now()
	err = f.b.ConnectStage(ctx, vaultProfileB, registryNSB, stage.StageID)

	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrManagedTunnelUncertain) || time.Since(started) > awaitLimit {
		held()
		t.Fatalf("connect waited past its context: %v after %v", err, time.Since(started))
	}

	if commands != 0 || !maps.Equal(tables, f.tables) || f.b.trackedTunnel(registryNSB) != nil {
		held()
		t.Fatalf("a connect that never got the lock changed the kernel: %d commands", commands)
	}

	requireGuardsOpen(t, m, registryNSB)
	held()

	f.onIP = nil

	if err := f.b.ConnectStage(context.Background(), vaultProfileB, registryNSB, stage.StageID); err != nil {
		t.Fatalf("connect after the abandoned wait: %v", err)
	}

	f.requireHealthy(t, registryNSA)
	f.requireHealthy(t, registryNSB)
}

func TestConnectRouteStageGivesUpTheTopologyWaitWithItsContext(t *testing.T) {
	b, k := newRouteFixture(t)
	m := b.sealed.manager

	vault := NewWireGuardConfigVault()
	defer vault.Close()
	b.vault = vault

	config := inventoryConfig()
	entry, err := vault.StageRouteConfig(vaultProfileA, helperauth.StageRoleEntry, config)
	if err != nil {
		t.Fatal(err)
	}

	exit, err := vault.StageRouteConfig(vaultProfileA, helperauth.StageRoleExit, config)
	if err != nil {
		t.Fatal(err)
	}

	held, ok := m.tryLockTrafficNamespace(routeOther)
	if !ok {
		t.Fatal("guard")
	}
	defer held()

	ctx, cancel := context.WithTimeout(context.Background(), connectLockWait)
	defer cancel()

	err = b.ConnectRouteStage(ctx, vaultProfileA, routeLab, entry.StageID, exit.StageID)
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrManagedTunnelUncertain) {
		t.Fatalf("route connect: %v", err)
	}

	if len(k.commands) != 0 || b.trackedTunnel(routeLab) != nil {
		t.Fatalf("a route connect that never got the lock changed the kernel: %q", k.commands)
	}

	requireGuardsOpen(t, m, routeLab)
}
