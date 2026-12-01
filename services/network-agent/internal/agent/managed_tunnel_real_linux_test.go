//go:build linux

package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// This opt-in test uses the real Linux ip, wg, nft and sysctl commands.
// Run only as root in a dedicated, disposable Linux VM with no EgressLab
// helper, labs, or soak test running:
//
//	go test -c -o /tmp/egresslab-agent.test ./internal/agent
//	sudo env EGRESSLAB_TEST_REAL_KERNEL=1 /tmp/egresslab-agent.test -test.run '^TestManagedTunnelRegistryRealKernel$' -test.v
//
// The two configs have synthetic keys, TEST-NET endpoints, and no keepalive.
// No probe, lease or proxy stream runs. The concurrent part opens real traffic
// gates for two unused UIDs, with no process in either namespace, so nothing
// can pass. This test proves kernel configuration, gates and retirement, not
// a WireGuard handshake or distinct public egress addresses.
func TestManagedTunnelRegistryRealKernel(t *testing.T) {
	if os.Getenv("EGRESSLAB_TEST_REAL_KERNEL") != "1" {
		t.Skip("requires an explicitly selected disposable Linux VM")
	}

	if os.Geteuid() != 0 {
		t.Fatal("real-kernel validation requires root in the disposable VM")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	sealed, err := NewSealedLabBackend()
	if err != nil {
		t.Fatal(err)
	}

	// Do not recover, delete, or otherwise touch resources we did not create.
	if err := sealed.Preflight(ctx); err != nil {
		t.Fatalf("VM must start clean: %v", err)
	}

	vault := NewWireGuardConfigVault()
	t.Cleanup(vault.Close)

	backend, err := NewManagedTunnelBackend(sealed, vault)
	if err != nil {
		t.Fatal(err)
	}

	// Registered before the individual cleanups so it runs after both of them.
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()

		if items, err := sealed.recovery.Scan(cleanupCtx); err != nil {
			t.Errorf("final kernel inventory: %v", err)
		} else if len(items) != 0 {
			t.Errorf("kernel resources remain after test: %+v", items)
		}
	})

	type fixture struct {
		profile   string
		namespace string
		stage     string
	}

	create := func(profile, endpoint string, key byte) fixture {
		t.Helper()

		if err := backend.Preflight(ctx); err != nil {
			t.Fatalf("managed creation preflight: %v", err)
		}

		// Reuse the same inner address to prove that namespace-local network
		// configuration can overlap. The outer endpoint and keys are distinct.
		config := fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = 10.2.0.2/32\nMTU = 1280\n\n[Peer]\nPublicKey = %s\nEndpoint = %s:51820\nAllowedIPs = 0.0.0.0/0, ::/0\n", demoKey(key), demoKey(key+1), endpoint)
		path := filepath.Join(t.TempDir(), "vpn.conf")
		if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}

		stage, err := vault.StageFile(profile, path)
		if err != nil {
			t.Fatal(err)
		}

		namespace, err := sealed.Create(ctx)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() {
			cleanupCtx, stop := context.WithTimeout(context.Background(), time.Minute)
			defer stop()

			// Never remove a namespace around an uncertain tunnel.
			if err := backend.CleanupStage(cleanupCtx, namespace); err != nil {
				t.Errorf("cleanup %s: %v", namespace, err)
				return
			}
			if err := sealed.Delete(cleanupCtx, namespace); err != nil {
				t.Errorf("delete %s: %v", namespace, err)
			}
		})

		if err := sealed.Seal(ctx, namespace); err != nil {
			t.Fatal(err)
		}
		if err := sealed.Verify(ctx, namespace); err != nil {
			t.Fatal(err)
		}

		return fixture{profile: profile, namespace: namespace, stage: stage.StageID}
	}

	connect := func(f fixture) {
		t.Helper()
		if err := backend.ConnectStage(ctx, f.profile, f.namespace, f.stage); err != nil {
			t.Fatalf("connect %s: %v", f.namespace, err)
		}
	}
	verify := func(f fixture) {
		t.Helper()
		if err := backend.VerifyConfigured(ctx, f.namespace); err != nil {
			t.Fatalf("verify %s: %v", f.namespace, err)
		}
	}

	a := create(vaultProfileA, "198.51.100.7", 11)
	connect(a)
	verify(a)

	// B is created while A already has its WireGuard link and underlay policy.
	b := create(vaultProfileB, "203.0.113.7", 21)
	connect(b)

	verify(a)
	verify(b)

	ta, tb := backend.tunnels[a.namespace], backend.tunnels[b.namespace]
	if ta == nil || tb == nil || ta == tb || ta.mark == 0 || tb.mark == 0 ||
		ta.mark == tb.mark || ta.table == tb.table || ta.rootName == tb.rootName ||
		ta.generation == tb.generation {
		t.Fatal("tunnel ownership is not distinct")
	}

	// The production verifier reads the actual kernel, not just the registry.
	if err := backend.Preflight(ctx); err != nil {
		t.Fatalf("preflight refused tracked underlay tables: %v", err)
	}

	if err := backend.Disconnect(ctx, a.namespace); err != nil {
		t.Fatal(err)
	}
	if err := sealed.Verify(ctx, a.namespace); err != nil {
		t.Fatalf("disconnected A was not sealed: %v", err)
	}
	verify(b)

	if backend.tunnels[a.namespace] != nil || backend.tunnels[b.namespace] != tb {
		t.Fatal("disconnect A changed B or retained A")
	}

	// A colliding mark must be refused before a new kernel object is created.
	originalName := backend.vpn.linkName
	backend.vpn.linkName = func() (string, error) { return tb.rootName, nil }
	collisionErr := backend.ConnectStage(ctx, a.profile, a.namespace, a.stage)
	backend.vpn.linkName = originalName

	if !errors.Is(collisionErr, ErrTunnelMarkUnavailable) {
		t.Fatalf("colliding mark: %v", collisionErr)
	}
	if err := sealed.Verify(ctx, a.namespace); err != nil {
		t.Fatalf("mark refusal changed A: %v", err)
	}
	verify(b)

	connect(a)
	verify(a)
	if next := backend.tunnels[a.namespace]; next == nil || next.generation == ta.generation || next.mark == tb.mark {
		t.Fatal("reconnected A reused its generation or B's mark")
	}

	// Fault only A's own WireGuard interface, without deleting any link.
	// Verify must fault A and leave B verifiable with the same generation.
	if _, err := sealed.manager.run(ctx, "-n", a.namespace, "link", "set", "dev", labWGInterface, "down"); err != nil {
		t.Fatal(err)
	}
	if err := backend.VerifyConfigured(ctx, a.namespace); err == nil {
		t.Fatal("down tunnel A passed verification")
	}
	if current := backend.tunnels[a.namespace]; current == nil || !current.faulted {
		t.Fatal("A's fault was not recorded")
	}
	verify(b)
	if backend.tunnels[b.namespace] != tb {
		t.Fatal("A's fault replaced B's tunnel")
	}

	if err := backend.CleanupStage(ctx, a.namespace); err != nil {
		t.Fatal(err)
	}
	if err := sealed.Verify(ctx, a.namespace); err != nil {
		t.Fatal(err)
	}
	verify(b)

	// Inspect the real kernel's table inventory after cleanup. A's table
	// must be gone while B's remains; final cleanup checks for no leftovers.
	items, err := sealed.recovery.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tables := 0
	for _, item := range items {
		if item.Kind != "underlay_table" {
			continue
		}
		tables++
		if item.Name != tb.table {
			t.Fatalf("unexpected underlay table: %s", item.Name)
		}
	}
	if tables != 1 {
		t.Fatalf("want only B's underlay table, got %d", tables)
	}

	// A is sealed again, while B is still configured.
	connect(a)
	testRealConcurrentWindows(t, ctx, backend, a.namespace, b.namespace)

	// A was retired while B's gate was open.
	verify(b)

	connect(a)
	testRealConcurrentCleanup(t, ctx, backend, a.namespace, b.namespace)

	t.Log("two real kernel tunnels verified; collision, reconnect, fault isolation and independent cleanup passed")
}
