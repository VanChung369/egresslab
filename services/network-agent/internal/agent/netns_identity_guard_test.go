package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A namespace replaced at its name is refused by every check that reads it by name, before any
// readback or table removal.
func TestReplacedNamespaceIsRefusedByName(t *testing.T) {
	ctx := context.Background()

	t.Run("single-hop verify and disconnect", func(t *testing.T) {
		b, kernel := newManagedTunnelFixture(t)
		if err := b.connectConfig(ctx, vpnTestNS, vpnTestConfig(t)); err != nil {
			t.Fatal(err)
		}

		fakeIdentityOf(b.sealed.manager).replace(vpnTestNS, false)

		if err := b.VerifyConfigured(ctx, vpnTestNS); !errors.Is(err, ErrNetNSStateUncertain) {
			t.Fatalf("verify: %v", err)
		}

		if err := b.Disconnect(ctx, vpnTestNS); !errors.Is(err, ErrNetNSStateUncertain) || kernel.tableRemovals != 0 {
			t.Fatalf("disconnect: %v, tables removed %d", err, kernel.tableRemovals)
		}
	})

	t.Run("sealed lab preflight", func(t *testing.T) {
		b, _ := newRouteFixture(t)
		if err := b.sealed.Preflight(ctx); err != nil {
			t.Fatal(err)
		}

		fakeIdentityOf(b.sealed.manager).replace(routeLab, false)

		if err := b.sealed.Preflight(ctx); !errors.Is(err, ErrRecoveryRequired) || !strings.Contains(err.Error(), LabStateReplaced) {
			t.Fatalf("preflight: %v", err)
		}
	})

	t.Run("route preflight", func(t *testing.T) {
		b, _ := connectedRoute(t)
		if err := b.Preflight(ctx); err != nil {
			t.Fatal(err)
		}

		fakeIdentityOf(b.sealed.manager).replace(routeHop, false)

		if err := b.Preflight(ctx); !errors.Is(err, ErrRecoveryRequired) {
			t.Fatalf("preflight: %v", err)
		}
	})
}

// The legacy lab keeps its underlay table while its namespace is replaced or retiring.
func TestLegacyDisconnectKeepsUnderlayWhileUnsettled(t *testing.T) {
	ctx := context.Background()
	lab, rec := testVPNLab(true)

	if err := lab.Connect(ctx, vpnTestNS, vpnTestConfig(t)); err != nil {
		t.Fatal(err)
	}

	m, rootBefore := lab.manager, len(rec.root)

	fakeIdentityOf(m).replace(vpnTestNS, false)

	if err := lab.Disconnect(ctx, vpnTestNS); !errors.Is(err, ErrNetNSStateUncertain) {
		t.Fatalf("replaced: %v", err)
	}

	m.retireLocked(vpnTestNS)

	if err := lab.Disconnect(ctx, vpnTestNS); !errors.Is(err, ErrNetNSStateUncertain) || len(rec.root) != rootBefore {
		t.Fatalf("retiring: %v, root changes %d", err, len(rec.root)-rootBefore)
	}
}
