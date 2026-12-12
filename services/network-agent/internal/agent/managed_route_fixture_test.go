package agent

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/VanChung369/egresslab/services/network-agent/internal/transport"
)

func newRouteFixture(t *testing.T) (*ManagedTunnelBackend, *routeKernel) {
	t.Helper()

	k := &routeKernel{
		t: t, present: map[string]bool{routeLab: true, routeOther: true}, next: 30,
		wg: map[string]*routeWG{}, rulesets: map[string]map[string]any{}, windows: map[string][]byte{},
		opened: map[string]int{}, tables: map[string]string{}, ipv6: &fakeNamespaceIPv6{}, crossed: 3,
	}
	k.ctx, k.stop = context.WithCancel(context.Background())

	b := k.backend(t)
	for _, lab := range []string{routeLab, routeOther} {
		sealRouteLab(t, b, lab)
	}

	k.clearLog()

	// After the directories above, so it runs before they go, and before any pause, so after its resume.
	t.Cleanup(k.joinWorkers)

	return b, k
}

func (k *routeKernel) backend(t *testing.T) *ManagedTunnelBackend {
	manager := newTestLabManager(k.serial(k.ipv6.wrap(k.runIP)), nil, k.exists)
	manager.markers = testMarkers(t, 4242, "s1")

	firewall := newVerifyingLabFirewall(manager, k.nftRun, k.nftList)
	vpn := newVPNEgressLab(manager, firewall, k.runWG, nil, k.linkName, underlayNFT{run: k.rootRun, list: k.rootList})

	sealed := &SealedLabBackend{manager: manager, firewall: firewall, sysctlPath: testSysctlPath,
		kernelCheck: func() error { return nil }}
	sealed.recovery = &LabRecovery{manager: manager, env: recoveryEnv{
		listNamespaces: k.namespaces,
		alive:          func(pid int, start string) bool { return pid == 4242 && start == "s1" },
		listTables:     k.listTables,
	}}

	b := &ManagedTunnelBackend{sealed: sealed, vpn: vpn}
	sealed.labHeld = b.labHeld

	return b
}

func sealRouteLab(t *testing.T, b *ManagedTunnelBackend, lab string) {
	t.Helper()

	ownForTest(t, b.sealed.manager, lab)

	if err := b.sealed.Seal(context.Background(), lab); err != nil {
		t.Fatal(err)
	}
}

func (k *routeKernel) exists(name string) (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	return k.present[name], nil
}

func (k *routeKernel) serial(run netNSCommand) netNSCommand {
	return func(ctx context.Context, args ...string) ([]byte, error) {
		if k.gate != nil {
			k.gate(args)
		}

		k.mu.Lock()
		defer k.mu.Unlock()

		return run(ctx, args...)
	}
}

func (k *routeKernel) clearLog() {
	k.commands, k.trace = nil, nil
}

func routeExitConfig(t *testing.T, edits ...[2]string) *ImportedWireGuardConfig {
	t.Helper()

	src := routeExitSource()
	for _, edit := range edits {
		src = strings.Replace(src, edit[0], edit[1], 1)
	}

	return mustParse(t, src)
}

func routeExitSource() string {
	return strings.NewReplacer(demoKey(1), demoKey(4), demoKey(2), demoKey(5), "vpn.example.com:51820", routeExit,
		"MTU = 1280\n", "").Replace(demoConfig())
}

func (k *routeKernel) connect(b *ManagedTunnelBackend, entry, exit *ImportedWireGuardConfig) error {
	return k.connectWith(context.Background(), b, entry, exit)
}

func (k *routeKernel) connectWith(ctx context.Context, b *ManagedTunnelBackend, entry, exit *ImportedWireGuardConfig) error {
	b.sealed.manager.mu.Lock()
	defer b.sealed.manager.mu.Unlock()

	return b.connectRouteLocked(ctx, vaultProfileA, routeLab, entry, exit, transport.DirectDoubleHopPlan())
}

func (k *routeKernel) ran(fragment string) bool {
	return slices.ContainsFunc(k.commands, func(c string) bool { return strings.Contains(c, fragment) })
}

func (k *routeKernel) failOn(match string, after bool, times int) {
	k.failures = append(k.failures, &routeFailure{match: match, after: after, times: times})
}
