package helperipc

import (
	"context"
	"net/netip"
	"testing"
	"time"
)

// multiProfileTestBackend routes each namespace to a fake tunnel of its own: its own generation,
// address, kernel state and counters. Membership is fixed before anything runs concurrently.
type multiProfileTestBackend struct {
	byNamespace map[string]*fakeTrafficWindowBackend
}

func (b *multiProfileTestBackend) MultiProbePolicyPin() (netip.Addr, error) {
	return netip.MustParseAddr("9.9.9.9"), nil
}

func (b *multiProfileTestBackend) ConnectStage(ctx context.Context, profile, namespace, stage string) error {
	return b.byNamespace[namespace].ConnectStage(ctx, profile, namespace, stage)
}

func (b *multiProfileTestBackend) VerifyConfigured(ctx context.Context, namespace string) error {
	return b.byNamespace[namespace].VerifyConfigured(ctx, namespace)
}

func (b *multiProfileTestBackend) CleanupStage(ctx context.Context, namespace string) error {
	return b.byNamespace[namespace].CleanupStage(ctx, namespace)
}

func (b *multiProfileTestBackend) CurrentTunnelGeneration(ctx context.Context, namespace string) (string, error) {
	return b.byNamespace[namespace].CurrentTunnelGeneration(ctx, namespace)
}

func (b *multiProfileTestBackend) ProbeConfiguredMulti(ctx context.Context, namespace string) (MultiProbeObservation, error) {
	return b.byNamespace[namespace].ProbeConfiguredMulti(ctx, namespace)
}

func (b *multiProfileTestBackend) ProbeConfiguredMultiForGeneration(
	ctx context.Context,
	namespace, generation string,
) (MultiProbeObservation, error) {
	return b.byNamespace[namespace].ProbeConfiguredMultiForGeneration(ctx, namespace, generation)
}

func (b *multiProfileTestBackend) WithTrafficWindow(
	ctx context.Context,
	namespace, generation string,
	ip netip.Addr,
	uid uint32,
	healthUntil time.Time,
	run func(context.Context) error,
) error {
	return b.byNamespace[namespace].WithTrafficWindow(ctx, namespace, generation, ip, uid, healthUntil, run)
}

func newMultiProfileTestTunnel(ip netip.Addr) *fakeTrafficWindowBackend {
	multi := &fakeMultiProbeTunnelBackend{
		fakeTunnelBackend: &fakeTunnelBackend{},
		pin:               netip.MustParseAddr("9.9.9.9"),
		mutate: func(o *MultiProbeObservation) {
			o.IPv4 = ip

			for i := range o.Sources {
				o.Sources[i].IPv4 = ip
			}
		},
	}

	return &fakeTrafficWindowBackend{
		fakeGenerationProbeBackend: &fakeGenerationProbeBackend{fakeMultiProbeTunnelBackend: multi},
		expectedIPv4:               ip,
		window:                     5 * time.Second,
	}
}

// newTwoAdmittedProfiles admits two tunnels with two slots: A connected and prepared first, then B's
// lab created, connected and prepared beside it, each with its own generation and address.
func newTwoAdmittedProfiles(t *testing.T) (*tunnelFixture, *multiProfileTestBackend, isolationLease, isolationLease) {
	t.Helper()

	f := newTunnelFixture(t)
	f.labs.tunnelStates.maxSlots = 2

	backend := &multiProfileTestBackend{byNamespace: make(map[string]*fakeTrafficWindowBackend)}

	f.labs.tunnels = backend
	f.labs.multiProbes = backend
	f.labs.generationProbes = backend

	ka := newMultiProfileTestTunnel(netip.MustParseAddr("8.8.4.4"))
	backend.byNamespace[f.lab.Namespace] = ka

	if _, err := f.execute(f.connectRequest()); err != nil {
		t.Fatal(err)
	}

	ka.generation = ipcGenerationA

	a := prepareIsolationLease(t, f, backend, f.lab, testLeaseReservation)

	labB := f.createLab(t, tunnelTestProfile)

	kb := newMultiProfileTestTunnel(netip.MustParseAddr("8.8.8.8"))
	backend.byNamespace[labB.Namespace] = kb

	if _, err := f.execute(f.connectRequestFor(labB)); err != nil {
		t.Fatal(err)
	}

	kb.generation = ipcGenerationB

	b := prepareIsolationLease(t, f, backend, labB, isolationReservationB)

	return f, backend, a, b
}
