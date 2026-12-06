//go:build linux

package agent

import (
	"context"
	"net/netip"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

// Uses local WireGuard peers to verify the path without a public VPN service.
func TestManagedRouteRealKernel(t *testing.T) {
	requireDisposableKernel(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	sealed, err := NewSealedLabBackend()
	if err != nil {
		t.Fatal(err)
	}
	if err := sealed.Preflight(ctx); err != nil {
		t.Fatalf("test runtime must start clean: %v", err)
	}

	vault := NewWireGuardConfigVault()
	t.Cleanup(vault.Close)
	backend, err := NewManagedTunnelBackend(sealed, vault)
	if err != nil {
		t.Fatal(err)
	}
	entryPeer := routeKernelPeer{link: "test-entry", address: "198.51.100.7", port: "51820", clientCIDR: "10.2.0.2/32",
		clientKey: 1, serverKey: 2, clientMTU: "MTU = 1280\n"}
	exitPeer := routeKernelPeer{link: "test-exit", address: "1.0.0.9", port: "51821", clientCIDR: "10.3.0.2/32", clientKey: 4, serverKey: 5}
	configureRouteKernelPeer(t, ctx, backend, entryPeer)
	configureRouteKernelPeer(t, ctx, backend, exitPeer)

	lab, err := sealed.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if err := backend.CleanupStage(cleanupCtx, lab); err != nil {
			t.Errorf("cleanup route: %v", err)
			return
		}
		if err := sealed.Delete(cleanupCtx, lab); err != nil {
			t.Errorf("delete lab: %v", err)
			return
		}
		if err := sealed.Preflight(cleanupCtx); err != nil {
			t.Errorf("final kernel inventory: %v", err)
		}
	})

	if err := sealed.Seal(ctx, lab); err != nil {
		t.Fatal(err)
	}
	if err := backend.Preflight(ctx); err != nil {
		t.Fatal(err)
	}

	entryConfig := routeKernelClientConfig(t, ctx, backend, entryPeer)
	defer clear(entryConfig)
	entry, err := vault.StageRouteConfig(vaultProfileA, helperauth.StageRoleEntry, entryConfig)
	if err != nil {
		t.Fatal(err)
	}
	exitConfig := routeKernelClientConfig(t, ctx, backend, exitPeer)
	defer clear(exitConfig)
	exit, err := vault.StageRouteConfig(vaultProfileA, helperauth.StageRoleExit, exitConfig)
	if err != nil {
		t.Fatal(err)
	}
	err = backend.ConnectRouteStage(ctx, vaultProfileA, lab, entry.StageID, exit.StageID)
	if err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	if err := backend.VerifyConfigured(ctx, lab); err != nil {
		t.Fatalf("verify configured route: %v", err)
	}
	t.Logf("verified configured route in %s", time.Since(started))
	if err := backend.Preflight(ctx); err != nil {
		t.Fatalf("preflight beside a configured route: %v", err)
	}
	requireRouteKernelHandshake(t, ctx, backend, lab)

	// Exercise the gate without claiming a verified public address or running a client.
	pin := netip.MustParseAddr("192.0.2.10")
	m := sealed.manager
	m.mu.Lock()
	tunnel := backend.tunnels[lab]
	tunnel.expectedIPv4 = pin
	generation := tunnel.generation
	m.mu.Unlock()

	gateCtx, endGate := context.WithTimeout(ctx, 2*time.Second)
	defer endGate()
	started = time.Now()
	if err := backend.WithTrafficWindow(gateCtx, lab, generation, pin, 1001, time.Now().Add(time.Minute),
		func(context.Context) error { return nil }); err != nil {
		t.Fatalf("open and close route traffic window: %v", err)
	}
	t.Logf("opened and closed route traffic window in %s", time.Since(started))

	hop, err := hopNamespaceFor(lab)
	if err != nil {
		t.Fatal(err)
	}
	// Choose distinct ports so the root namespace's entry socket cannot match the exit filter.
	const entryPort, exitPort = "38154", "38155"
	for namespace, port := range map[string]string{hop: entryPort, lab: exitPort} {
		if _, err := backend.vpn.runWG(ctx, namespace, nil, "set", labWGInterface, "listen-port", port); err != nil {
			t.Fatalf("set test listen port: %v", err)
		}
	}

	ss, err := findSystemBinary("ss")
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-H", "-u", "-a", "-n", "sport", "=", ":" + exitPort}
	for _, namespace := range []string{"", hop, lab} {
		var data []byte
		if namespace == "" {
			data, err = exec.CommandContext(ctx, ss, args...).CombinedOutput()
		} else {
			data, err = m.run(ctx, append([]string{"netns", "exec", namespace, ss}, args...)...)
		}
		if err != nil {
			t.Fatalf("inventory exit sockets in %q: %v: %s", namespace, err, data)
		}
		if present := len(strings.TrimSpace(string(data))) != 0; present != (namespace == hop) {
			t.Fatalf("exit sockets in %q: %q", namespace, data)
		}
	}
}

type routeKernelPeer struct {
	link, address, port, clientCIDR string
	clientKey, serverKey            byte
	clientMTU                       string
}

func configureRouteKernelPeer(t *testing.T, ctx context.Context, b *ManagedTunnelBackend, p routeKernelPeer) {
	t.Helper()
	runIP := b.sealed.manager.run
	runWG := b.vpn.runWG
	ip := func(args ...string) {
		t.Helper()
		if _, err := runIP(ctx, args...); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(args ...string) {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := runIP(cleanupCtx, args...); err != nil {
			t.Errorf("remove test peer resource: %v", err)
		}
	}

	ip("addr", "add", p.address+"/32", "dev", "lo")
	t.Cleanup(func() { remove("addr", "del", p.address+"/32", "dev", "lo") })
	ip("link", "add", p.link, "type", "wireguard")
	t.Cleanup(func() { remove("link", "del", "dev", p.link) })

	clientPublic, err := runWG(ctx, "", []byte(demoKey(p.clientKey)), "pubkey")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runWG(ctx, "", []byte(demoKey(p.serverKey)), "set", p.link, "listen-port", p.port,
		"private-key", "/dev/stdin", "peer", strings.TrimSpace(clientPublic), "allowed-ips", p.clientCIDR); err != nil {
		t.Fatal(err)
	}
	ip("link", "set", p.link, "up")
	ip("route", "add", p.clientCIDR, "dev", p.link)
}

func routeKernelClientConfig(t *testing.T, ctx context.Context, b *ManagedTunnelBackend, p routeKernelPeer) []byte {
	t.Helper()
	serverPublic, err := b.vpn.runWG(ctx, "", []byte(demoKey(p.serverKey)), "pubkey")
	if err != nil {
		t.Fatal(err)
	}
	config := strings.NewReplacer(
		demoKey(1), demoKey(p.clientKey),
		demoKey(2), strings.TrimSpace(serverPublic),
		"10.2.0.2/32", p.clientCIDR,
		"vpn.example.com:51820", p.address+":"+p.port,
		"MTU = 1280\n", p.clientMTU,
		"PersistentKeepalive = 25", "PersistentKeepalive = 1",
	).Replace(demoConfig())
	return []byte(config)
}

func requireRouteKernelHandshake(t *testing.T, ctx context.Context, b *ManagedTunnelBackend, lab string) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	m := b.sealed.manager
	m.mu.RLock()
	defer m.mu.RUnlock()

	tunnel := b.tunnels[lab]
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		read, err := b.readHandshakesLocked(waitCtx, tunnel)
		if err == nil && len(read) == 2 {
			if _, err = oldestHandshake(read, time.Now()); err == nil {
				if err := b.requireExitCrossedEntryLocked(waitCtx, tunnel); err != nil {
					t.Fatal(err)
				}
				t.Log("both local peers completed a handshake and the hop permit counted exit packets")
				return
			}
		}
		select {
		case <-waitCtx.Done():
			t.Fatalf("waiting for both WireGuard handshakes: %v", err)
		case <-tick.C:
		}
	}
}
