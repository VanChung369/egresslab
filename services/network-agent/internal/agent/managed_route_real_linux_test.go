//go:build linux

package agent

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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

	t.Run("entry probe window lifecycle", func(t *testing.T) {
		manager := sealed.manager
		manager.mu.Lock()
		defer manager.mu.Unlock()

		route := backend.trackedRoute(lab)
		if route == nil {
			t.Fatal("route is not tracked")
		}
		if err := backend.verifyRouteLocked(ctx, route); err != nil {
			t.Fatal(err)
		}
		firewall := sealed.firewall
		baseline, generation := firewall.baseline[route.hop], route.generation
		before, err := firewall.readClosedHopPolicyLocked(ctx, route.hop, route.permits)
		if err != nil {
			t.Fatal(err)
		}
		calls := 0
		started := time.Now()
		err = firewall.withHopProbeWindowLocked(ctx, route.hop, route.permits, netip.MustParseAddr(managedProbeIP),
			func(probeCtx context.Context) error {
				// Exercise the real nftables window with a synthetic callback and no network request.
				calls++
				return probeCtx.Err()
			})
		if err != nil || calls != 1 {
			t.Fatalf("entry window: %d callback calls, error %v", calls, err)
		}
		elapsed := time.Since(started)
		after, err := firewall.readClosedHopPolicyLocked(ctx, route.hop, route.permits)
		if err != nil || !sameHopPermitHandles(before, after) {
			t.Fatalf("exit permits changed: %v", err)
		}
		if firewall.baseline[route.hop] != baseline || route.generation != generation || firewall.isDrifted(route.hop) {
			t.Fatal("entry window changed the baseline or route generation")
		}
		if err := backend.verifyRouteLocked(ctx, route); err != nil {
			t.Fatalf("route verification after window: %v", err)
		}
		t.Logf("entry window opened and closed in %s", elapsed)
	})

	t.Run("restricted entry worker", func(t *testing.T) {
		if os.Getenv("EGRESSLAB_TEST_REAL_ENTRY_WORKER") != "1" {
			t.Skip("requires the probe binary in a disposable mount namespace")
		}
		testRestrictedEntryWorker(t, ctx, backend, lab)
	})

	t.Run("capture socket evidence", func(t *testing.T) {
		manager := sealed.manager
		manager.mu.Lock()
		defer manager.mu.Unlock()

		route := backend.trackedRoute(lab)
		evidence, err := backend.captureRouteSocketEvidenceLocked(ctx, route)
		if err != nil {
			t.Fatal(err)
		}
		if evidence.generation != route.generation {
			t.Fatal("socket evidence generation mismatch")
		}
		if evidence.entryPort == 0 || evidence.exitPort == 0 || evidence.entryPort == evidence.exitPort {
			t.Fatal("missing or ambiguous listen port evidence")
		}
		if evidence.rootIdentity[1] == 0 || !evidence.hopIdentity.valid() || !evidence.labIdentity.valid() ||
			evidence.hopIdentity != manager.ids[route.hop] || evidence.labIdentity != manager.ids[lab] {
			t.Fatal("missing or mismatched namespace identity evidence")
		}
		t.Logf("route socket evidence verified, entry port %d and exit port %d", evidence.entryPort, evidence.exitPort)

		entryGeneration := route.entry.generation
		route.entry.generation += "-unrelated"
		got, err := backend.captureRouteSocketEvidenceLocked(ctx, route)
		route.entry.generation = entryGeneration
		if !errors.Is(err, ErrRouteSocketEvidence) || got != (routeSocketEvidence{}) {
			t.Fatalf("mismatched generation produced evidence: %+v, %v", got, err)
		}

		hopID := manager.ids[route.hop]
		defer func() { manager.ids[route.hop] = hopID }()
		altered := hopID
		altered.Token = "egresslab-" + strings.Repeat("0", 32)
		if altered.Token == hopID.Token {
			altered.Token = "egresslab-" + strings.Repeat("1", 32)
		}
		manager.ids[route.hop] = altered
		if got, err := backend.captureRouteSocketEvidenceLocked(ctx, route); !errors.Is(err, ErrRouteSocketEvidence) || got != (routeSocketEvidence{}) {
			t.Fatalf("mismatched namespace token produced evidence: %+v, %v", got, err)
		}
	})

	t.Run("persist socket observation", func(t *testing.T) {
		manager := sealed.manager
		manager.mu.Lock()
		defer manager.mu.Unlock()

		route := backend.trackedRoute(lab)
		if route == nil {
			t.Fatal("route is not tracked")
		}
		before, found, err := manager.markers.read(lab)
		if err != nil || !found || before.Version != labMarkerVersion || before.Identity == nil {
			t.Fatalf("read original lab marker: %+v, %v", before, err)
		}
		hop, found, err := manager.markers.read(route.hop)
		if err != nil || !found || hop.Version != labMarkerVersion || hop.Identity == nil {
			t.Fatalf("read original hop marker: %+v, %v", hop, err)
		}

		if err := backend.persistRouteSocketObservationLocked(ctx, route); err != nil {
			t.Fatal(err)
		}
		reader, err := newLabMarkers(manager.markers.dir)
		if err != nil {
			t.Fatal(err)
		}
		marker, found, err := reader.read(lab)
		if err != nil || !found || marker.Version != routeSocketMarkerVersion || marker.SocketObservation == nil {
			t.Fatalf("read persisted lab observation: %+v, %v", marker, err)
		}
		observation := marker.SocketObservation
		bootID, err := readRouteSocketBootID()
		if err != nil || observation.BootID != bootID || observation.Generation != route.generation ||
			!observation.validForMarker(marker) || observation.HopIdentity != *hop.Identity {
			t.Fatalf("observation does not match the live route and kernel boot: %v", err)
		}
		before.Version, before.SocketObservation = routeSocketMarkerVersion, observation
		if !before.sameRecord(marker) {
			t.Fatal("socket observation changed lab ownership metadata")
		}
		if got, found, err := reader.read(route.hop); err != nil || !found || !hop.sameRecord(got) {
			t.Fatalf("persisting the lab observation changed the hop marker: %v", err)
		}
		t.Logf("lab marker v%d preserved ownership and reloaded both socket ports for the current boot", marker.Version)
	})

	t.Run("route exit monitor overlay", func(t *testing.T) {
		testRouteKernelMonitorOverlay(t, ctx, backend, lab)
	})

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

	t.Run("mixed traffic windows and cleanup", func(t *testing.T) {
		recordRouteKernelSteps(t)
		testMixedRouteKernelLoad(t, ctx, backend, lab, entry.StageID, exit.StageID)
	})
	t.Run("socket retirement before namespace retirement", func(t *testing.T) {
		testRouteKernelSocketRetirement(t, ctx, backend, lab)
	})
	t.Run("route recovery with a fresh lab", func(t *testing.T) {
		testManagedRouteKernelRebuild(t, ctx, backend, entry.StageID, exit.StageID)
	})
}

func testRouteKernelMonitorOverlay(t *testing.T, ctx context.Context, b *ManagedTunnelBackend, lab string) {
	t.Helper()
	pin := netip.MustParseAddr(routeEgressIP)
	sources := testManagedHTTPSources(t)
	manager := b.sealed.manager
	manager.mu.Lock()
	route := b.trackedRoute(lab)
	oldPin, oldConfig := route.exit.expectedIPv4, b.multiProbe
	generation := route.generation
	route.exit.expectedIPv4 = pin
	manager.mu.Unlock()
	defer func() {
		manager.mu.Lock()
		route.exit.expectedIPv4, b.multiProbe = oldPin, oldConfig
		manager.mu.Unlock()
	}()

	firewall := b.sealed.firewall
	const uid = 1001
	overlay := MonitorTrafficOverlay{UID: uid, Alive: func() bool { return true }, HealthUntil: time.Now().Add(time.Minute)}
	calls := 0
	b.multiProbe = &managedMultiProbeConfig{
		identPin: sources[1].destination,
		entryRun: func(context.Context, string, managedProbeHTTPSource) ([]byte, error) {
			t.Fatal("exit monitor ran an entry probe")
			return nil, nil
		},
		run: func(ctx context.Context, ns string, source managedProbeHTTPSource) ([]byte, error) {
			calls++
			if ns != lab {
				return nil, errors.New("exit monitor ran in a different namespace")
			}
			data, err := firewall.readRulesetLocked(ctx, lab)
			if err != nil {
				return nil, err
			}
			if _, _, err := verifyMonitorOverlay(data, uid, source.destination, true, true); err != nil {
				return nil, err
			}
			if _, err := firewall.readClosedHopPolicyLocked(ctx, route.hop, route.permits); err != nil {
				return nil, err
			}
			return syntheticSourceBody(source, routeEgressIP), nil
		},
	}
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	started := time.Now()
	result, err := b.ProbeMonitoredRouteExit(probeCtx, lab, generation, pin, &overlay)
	elapsed := time.Since(started)
	if err != nil || calls != 2 || result.TunnelGeneration != generation || result.IPv4 != pin {
		t.Fatalf("route exit monitor with the kernel overlay: %d callbacks, %+v, %v", calls, result, err)
	}
	if err := b.VerifyConfigured(ctx, lab); err != nil {
		t.Fatalf("verify closed monitor policy: %v", err)
	}
	t.Logf("exit monitor verified and closed both kernel overlays in %s with synthetic source responses", elapsed)
}

func testRouteKernelSocketRetirement(t *testing.T, ctx context.Context, b *ManagedTunnelBackend, lab string) {
	t.Helper()
	hop, err := hopNamespaceFor(lab)
	if err != nil {
		t.Fatal(err)
	}
	readPort := func(namespace string) string {
		t.Helper()
		value, err := b.vpn.runWG(ctx, namespace, nil, "show", labWGInterface, "listen-port")
		port := strings.TrimSpace(value)
		if parsed, parseErr := strconv.ParseUint(port, 10, 16); err != nil || parseErr != nil || parsed == 0 {
			t.Fatalf("read kernel-assigned listen port for %s: %q, %v", namespace, value, err)
		}
		return port
	}
	entryPort, exitPort := readPort(hop), readPort(lab)
	if entryPort == exitPort || exitPort == "51820" || exitPort == "51821" {
		// A collision across socket namespaces is valid, but a port filter cannot tell the sockets apart.
		exitPort = "38155"
		if entryPort == exitPort {
			exitPort = "38156"
		}
		if _, err := b.vpn.runWG(ctx, lab, nil, "set", labWGInterface, "listen-port", exitPort); err != nil {
			t.Fatal(err)
		}
	}
	files := make(map[string]*os.File)
	for _, name := range []string{lab, hop} {
		file, err := os.Open(filepath.Join(netNSRunDir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		files[name] = file
	}

	ss, err := findSystemBinary("ss")
	if err != nil {
		t.Fatal(err)
	}
	kernel := b.sealed.manager.identity.(kernelNetNSIdentity)
	checkSockets := func(port, expectedNamespace string, expectSocket bool) {
		t.Helper()
		args := []string{"-H", "-u", "-a", "-n", "sport", "=", ":" + port}
		for _, namespace := range []string{"", hop, lab} {
			cmd := exec.CommandContext(ctx, ss, args...)
			if file := files[namespace]; file != nil {
				cmd = exec.CommandContext(ctx, kernel.nsenter, append([]string{"--net=/proc/self/fd/3", "--", ss}, args...)...)
				cmd.ExtraFiles = []*os.File{file}
			}
			data, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("inventory sockets in %q: %v: %s", namespace, err, data)
			}
			if present := strings.TrimSpace(string(data)) != ""; present != (expectSocket && namespace == expectedNamespace) {
				t.Fatalf("UDP port %s in %q: %q", port, namespace, data)
			}
		}
	}
	checkSockets(entryPort, "", true)
	checkSockets(exitPort, hop, true)

	root, err := os.Open("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	readCookies := func(namespace string, file *os.File) udpCookieInventory {
		t.Helper()
		inventory, err := readUDPCookieInventory(ctx, kernel, file)
		if err != nil {
			t.Fatalf("read UDP cookies in %s: %v", namespace, err)
		}
		return inventory
	}
	entryNumber, err := parseWireGuardListenPort(entryPort)
	if err != nil {
		t.Fatal(err)
	}
	exitNumber, err := parseWireGuardListenPort(exitPort)
	if err != nil {
		t.Fatal(err)
	}
	rootBefore := readCookies("root", root)
	entryCookies, err := cookiesAtPort(rootBefore, entryNumber)
	if err != nil {
		t.Fatalf("entry socket cookies: %v", err)
	}
	exitCookies, err := cookiesAtPort(readCookies(hop, files[hop]), exitNumber)
	if err != nil {
		t.Fatalf("exit socket cookies: %v", err)
	}
	// The local entry peer serves as a positive control independent of the managed sockets.
	controlCookies, err := cookiesAtPort(rootBefore, 51820)
	if err != nil {
		t.Fatalf("control peer cookies: %v", err)
	}
	for cookie := range entryCookies {
		if _, exists := exitCookies[cookie]; exists {
			t.Fatal("entry and exit returned the same socket cookie")
		}
	}
	t.Logf("captured socket cookies for entry (%d), exit (%d), and control peer (%d)", len(entryCookies), len(exitCookies), len(controlCookies))

	if err := b.CleanupStage(ctx, lab); !errors.Is(err, ErrNetNSStateUncertain) || b.trackedTunnel(lab) == nil {
		t.Fatalf("route must stay tracked while the hop namespace is held: %v", err)
	}
	checkSockets(entryPort, "", false)
	checkSockets(exitPort, hop, false)
	rootAfter := readCookies("root", root)
	hopAfter := readCookies(hop, files[hop])
	labAfter := readCookies(lab, files[lab])
	if err := requireCookiesAbsent(entryCookies, rootAfter, hopAfter, labAfter); err != nil {
		t.Fatalf("entry retirement observation: %v", err)
	}
	if err := requireCookiesAbsent(exitCookies, rootAfter, hopAfter, labAfter); err != nil {
		t.Fatalf("exit retirement observation: %v", err)
	}
	for cookie, port := range controlCookies {
		if rootAfter[cookie] != port {
			t.Fatal("control peer socket disappeared or changed port")
		}
	}
	t.Log("original route cookies no longer observed while namespace descriptors were held; control sockets remain")

	if err := files[hop].Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		err := b.CleanupStage(ctx, lab)
		if err != nil && !errors.Is(err, ErrNetNSStateUncertain) {
			t.Fatalf("retire after releasing the hop descriptor: %v", err)
		}
		return err == nil
	}, "route retirement after releasing the hop descriptor")
	t.Log("both UDP sockets retired before the held hop namespace")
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
