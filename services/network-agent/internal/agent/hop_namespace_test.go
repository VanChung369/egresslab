package agent

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func createHop(t *testing.T, b *SealedLabBackend, lab string) (string, error) {
	t.Helper()

	b.manager.mu.Lock()
	defer b.manager.mu.Unlock()

	return b.createHopLocked(context.Background(), lab)
}

func TestHopNamespaceNames(t *testing.T) {
	hop, err := hopNamespaceFor("egresslab-lab-0123456789abcdef")
	if err != nil || hop != "egresslab-hop-0123456789abcdef" {
		t.Fatalf("hop %q %v", hop, err)
	}

	for _, bad := range []string{"", "egresslab-hop-0123456789abcdef", "egresslab-lab-0123", "egresslab-lab-0123456789ABCDEF"} {
		if _, err := hopNamespaceFor(bad); err == nil {
			t.Errorf("hop namespace for %q", bad)
		}
	}

	// Every check that names a lab refuses a hop namespace by its pattern.
	if labNamePattern.MatchString(hop) || !managedNamespace(hop) || managedNamespace("egresslab-hop-0123") {
		t.Fatal("hop namespace pattern")
	}
}

func TestHopNamespaceLifecycle(t *testing.T) {
	b, kernel, nft := sealedBackendFixture(t)
	ctx := context.Background()

	lab, err := b.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}

	hop, err := createHop(t, b, lab)
	want, _ := hopNamespaceFor(lab)

	if err != nil || hop != want || !kernel.present[hop] {
		t.Fatalf("create: %q %v", hop, err)
	}

	if len(nft.applied) != 1 || nft.applied[0] != sealLabRules {
		t.Fatalf("firewall scripts: %q", nft.applied)
	}

	for _, key := range []string{ipv6DefaultKey, ipv6LoopbackKey} {
		if kernel.ipv6.get(hop, key) != "1" {
			t.Fatalf("%s not disabled in the hop namespace", key)
		}
	}

	if _, err := createHop(t, b, lab); err == nil {
		t.Fatal("a second hop namespace for one lab")
	}

	b.manager.mu.Lock()
	defer b.manager.mu.Unlock()

	if err := b.verifyHopSealedLocked(ctx, hop); err != nil {
		t.Fatal(err)
	}

	nft.ruleset = withObject(t, nft.ruleset, extraICMPRule)
	if err := b.verifyHopSealedLocked(ctx, hop); !errors.Is(err, ErrFirewallDrift) {
		t.Fatalf("drift: %v", err)
	}

	if err := b.deleteHopLocked(ctx, hop); err != nil {
		t.Fatal(err)
	}

	if kernel.present[hop] || !kernel.present[lab] {
		t.Fatalf("namespaces after delete: %v", kernel.present)
	}

	requireForgotten(t, b, hop)
}

func TestHopNamespaceNeedsItsOwnedLab(t *testing.T) {
	b, kernel, _ := sealedBackendFixture(t)

	for _, lab := range []string{"egresslab-lab-00000000000000ff", "egresslab-hop-00000000000000ff"} {
		if _, err := createHop(t, b, lab); err == nil {
			t.Fatalf("hop namespace for %s", lab)
		}
	}

	if kernel.ran("add") != 0 {
		t.Fatal("a namespace was created")
	}
}

func TestLabMethodsRefuseAHopNamespace(t *testing.T) {
	b, kernel, nft := sealedBackendFixture(t)
	ctx := context.Background()

	lab, err := b.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}

	hop, err := createHop(t, b, lab)
	if err != nil {
		t.Fatal(err)
	}

	calls, scripts := len(kernel.calls), len(nft.applied)

	for name, op := range map[string]func() error{
		"seal":          func() error { return b.Seal(ctx, hop) },
		"verify":        func() error { return b.Verify(ctx, hop) },
		"delete":        func() error { return b.Delete(ctx, hop) },
		"firewall seal": func() error { return b.firewall.Seal(ctx, hop) },
	} {
		if err := op(); err == nil {
			t.Errorf("%s accepted a hop namespace", name)
		}
	}

	if len(kernel.calls) != calls || len(nft.applied) != scripts || !kernel.present[hop] {
		t.Fatal("a lab method acted on a hop namespace")
	}
}

// A hop namespace holding an unexpected link is never deleted: it stays owned for cleanup or recovery.
func TestHopNamespaceWithAnExtraLinkIsKept(t *testing.T) {
	b, kernel, nft := sealedBackendFixture(t)
	ctx := context.Background()

	lab, err := b.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}

	hop, _ := hopNamespaceFor(lab)
	kernel.links[hop] = `[{"ifname":"lo","ifindex":1,"link_type":"loopback"},{"ifname":"wg0","ifindex":2,"link_type":"none"}]`

	if _, err := createHop(t, b, lab); !errors.Is(err, ErrLabNotLoopbackOnly) {
		t.Fatalf("create: %v", err)
	}

	if _, owned := b.manager.owned[hop]; !owned || !kernel.present[hop] || kernel.ran("delete") != 0 || len(nft.applied) != 0 {
		t.Fatal("the hop namespace was not kept as it is")
	}
}

func TestHopNamespaceFailedSealIsDeleted(t *testing.T) {
	b, kernel, _ := sealedBackendFixture(t)

	lab, err := b.Create(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	kernel.ipv6.writeErr = true

	hop, _ := hopNamespaceFor(lab)
	if _, err := createHop(t, b, lab); !errors.Is(err, ErrIPv6Isolation) {
		t.Fatalf("create: %v", err)
	}

	if kernel.present[hop] {
		t.Fatal("hop namespace left behind")
	}

	requireForgotten(t, b, hop)
}

// The request ends right after "netns add": the seal fails on it, and the rollback still runs.
func TestHopNamespaceRollbackOutlivesTheRequest(t *testing.T) {
	b, kernel, _ := sealedBackendFixture(t)

	lab, err := b.Create(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	base := b.manager.run
	b.manager.run = func(ctx context.Context, args ...string) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		out, err := base(ctx, args...)
		if args[0] == "netns" && args[1] == "add" {
			cancel()
		}

		return out, err
	}

	b.manager.mu.Lock()
	_, err = b.createHopLocked(ctx, lab)
	b.manager.mu.Unlock()

	hop, _ := hopNamespaceFor(lab)
	if !errors.Is(err, context.Canceled) || kernel.present[hop] {
		t.Fatalf("create: %v, hop left: %t", err, kernel.present[hop])
	}

	requireForgotten(t, b, hop)
}

func TestRecoveryFindsHopNamespaces(t *testing.T) {
	f := newRecoveryFixture(t)

	const hop = "egresslab-hop-00000000000000ee"

	f.present[hop] = true
	f.tables = append(f.tables, "egresslab_ul_00000000000000ee")

	marker := *f.manager.markers
	marker.pid, marker.start = 100, "7"

	if err := marker.write(hop, fakeIdentityOf(f.manager).recorded(hop)); err != nil {
		t.Fatal(err)
	}

	names, err := f.manager.markers.names()
	if err != nil || !slices.Contains(names, hop) {
		t.Fatalf("marker names %v %v", names, err)
	}

	items, err := f.recovery.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	got := states(items)
	if got[hop] != LabStateOrphan || got["egresslab_ul_00000000000000ee"] != LabStateKeptTable {
		t.Fatalf("scan: %v", got)
	}

	if _, err := f.recovery.Clean(context.Background()); !errors.Is(err, ErrNetNSBusy) {
		t.Fatalf("clean: %v", err)
	}

	if f.present[hop] {
		t.Fatal("orphan hop namespace kept")
	}
}

// Orphan hop namespaces go after their labs, never while a lab remains, and never with a veth.
func TestRecoveryCleansAHopNamespaceOnlyAfterItsLab(t *testing.T) {
	f := newRecoveryFixture(t)

	const (
		hopOfOrphan = "egresslab-hop-00000000000000a1" // its lab is an orphan with only lo
		hopOfActive = "egresslab-hop-00000000000000a2" // its lab's owner still runs
		hopWithVeth = "egresslab-hop-00000000000000e1"
	)

	for _, hop := range []string{hopOfOrphan, hopOfActive, hopWithVeth} {
		f.present[hop] = true

		marker := *f.manager.markers
		marker.pid, marker.start = 100, "7"

		if err := marker.write(hop, fakeIdentityOf(f.manager).recorded(hop)); err != nil {
			t.Fatal(err)
		}
	}

	f.recovery.env.inspectLinks = func(_ context.Context, namespace string) ([]byte, error) {
		if namespace == hopWithVeth {
			return []byte(`[{"ifname":"lo"},{"ifname":"ev-a","linkinfo":{"info_kind":"veth"}}]`), nil
		}

		return []byte(`[{"ifname":"lo"}]`), nil
	}

	removed, err := f.recovery.Clean(context.Background())
	if err == nil {
		t.Fatal("unsafe hop namespaces not reported")
	}

	if got := states(removed); got[recOrphan] != LabStateOrphan || got[hopOfOrphan] != LabStateOrphan {
		t.Fatalf("removed %v", got)
	}

	if !f.present[hopOfActive] || !f.present[hopWithVeth] || f.present[hopOfOrphan] {
		t.Fatalf("namespaces left %v", f.present)
	}
}
