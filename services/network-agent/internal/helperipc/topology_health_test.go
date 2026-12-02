package helperipc

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

func TestTopologyHealthAllowsMonitorDuringWait(t *testing.T) {
	f, backend, a, b := newTwoAdmittedProfiles(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	p := a.state.preparedLease
	p.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)
	previous := p.monitor

	labB, exists := f.labs.labs.get(b.info.ProfileID)
	if !exists {
		t.Fatal("missing B lab")
	}

	// A third profile's reader keeps the writer waiting.
	releaseReader := holdTopologyReader(t, f.labs, topologyOtherProfile)

	done := startTopology(f.labs, ctx, ctx, existingLabRequest(OpDeleteLab, labB), f.verifier)
	waitTopologyTicket(t, f.labs, done, anyTicket)

	ka := backend.byNamespace[a.info.Namespace]
	before := ka.calls

	renewed, err := f.labs.monitorProfilePreparedOnce(ctx, a.state)
	if err != nil || renewed == nil || ka.calls != before+1 {
		t.Fatalf("monitor blocked by a waiting writer: %v", err)
	}

	if !p.monitor.checkedAt.After(previous.checkedAt) {
		t.Fatal("A's health not renewed")
	}

	releaseReader()

	if err := topologyResult(t, done); err != nil {
		t.Fatal(err)
	}

	if f.labs.tunnelStates.lookupPublished(a.info.ProfileID) != a.state || ka.cleanups != 0 || a.state.preparedLease != p {
		t.Fatal("B's teardown affected A")
	}

	if !topologyIdle(f.labs) {
		t.Fatal("topology ticket leaked")
	}
}

func TestTopologyHealthRefusesDueForeignLease(t *testing.T) {
	f, backend, a, b := newTwoAdmittedProfiles(t)
	ctx := context.Background()

	a.state.preparedLease.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

	labB, exists := f.labs.labs.get(b.info.ProfileID)
	if !exists {
		t.Fatal("missing B")
	}

	req := existingLabRequest(OpDeleteLab, labB)
	kb := backend.byNamespace[b.info.Namespace]

	if _, err := f.labs.execute(ctx, req, f.verifier); !errors.Is(err, errLabBusy) {
		t.Fatalf("writer bypassed a due monitor: %v", err)
	}

	if kb.cleanups != 0 || f.labs.tunnelStates.lookupPublished(b.info.ProfileID) != b.state {
		t.Fatal("a busy writer changed kernel state")
	}

	if !topologyIdle(f.labs) {
		t.Fatal("a busy writer kept its ticket")
	}

	if _, err := f.labs.monitorProfilePreparedOnce(ctx, a.state); err != nil {
		t.Fatal(err)
	}

	// The same teardown may now go ahead.
	if _, err := f.labs.execute(ctx, req, f.verifier); err != nil {
		t.Fatalf("writer refused after renewal: %v", err)
	}

	// A build refused for A's health keeps its capability.
	a.state.preparedLease.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

	create := f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: topologyBuildProfile})
	preflights := f.backend.preflights

	if _, err := f.labs.execute(ctx, create, f.verifier); !errors.Is(err, errLabBusy) || f.backend.preflights != preflights {
		t.Fatalf("create beside a due monitor: %v", err)
	}

	if _, err := f.labs.monitorProfilePreparedOnce(ctx, a.state); err != nil {
		t.Fatal(err)
	}

	if _, err := f.labs.execute(ctx, create, f.verifier); err != nil {
		t.Fatalf("create refused after renewal, or its capability lost: %v", err)
	}
}

// Each refusal on its own, read at a chosen moment.
func TestTopologyHealthConditions(t *testing.T) {
	f, _, a, b := newTwoAdmittedProfiles(t)
	p := a.state.preparedLease

	check := func(profileID string, now time.Time) error {
		f.labs.mu.Lock()
		defer f.labs.mu.Unlock()

		return f.labs.checkTopologyHealthLocked(profileID, now)
	}

	// Checked at T, health until T+50 s: due at T+20 s (the routine check and renewBy).
	base := time.Now().Add(time.Hour)
	p.monitor = egressMonitorHealth{observedAt: base, checkedAt: base, expiresAt: base.Add(50 * time.Second)}

	for _, tc := range []struct {
		name string
		now  time.Time
		want error
	}{
		{"36 s left", base.Add(14 * time.Second), nil},
		{"35 s left", base.Add(15 * time.Second), nil},
		{"34 s left", base.Add(16 * time.Second), errLabBusy},
		{"not fresh: before its check", base.Add(-time.Second), errLabBusy},
	} {
		if err := check(b.info.ProfileID, tc.now); !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}

	// Due, but fresh and with most of its health left.
	p.monitor = egressMonitorHealth{observedAt: base, checkedAt: base, expiresAt: base.Add(time.Minute)}
	if err := check(b.info.ProfileID, base.Add(egressMonitorInterval)); !errors.Is(err, errLabBusy) {
		t.Errorf("due: %v", err)
	}

	if err := check(b.info.ProfileID, base.Add(egressMonitorInterval-time.Second)); err != nil {
		t.Errorf("a second before due: %v", err)
	}

	// Due at its recheck after a source without an answer, long before the routine check.
	p.monitor.recheckAt = base.Add(2 * time.Second)
	if err := check(b.info.ProfileID, base.Add(3*time.Second)); !errors.Is(err, errLabBusy) {
		t.Errorf("due at its recheck: %v", err)
	}

	p.monitor.recheckAt = time.Time{}

	// Expired.
	if err := check(b.info.ProfileID, base.Add(time.Minute)); !errors.Is(err, errLabBusy) {
		t.Errorf("expired: %v", err)
	}

	// A's own operation does not wait for A's check; B is healthy then.
	b.state.preparedLease.monitor = egressMonitorHealth{observedAt: base.Add(50 * time.Second),
		checkedAt: base.Add(50 * time.Second), expiresAt: base.Add(110 * time.Second)}

	if err := check(a.info.ProfileID, base.Add(time.Minute)); err != nil {
		t.Errorf("own profile: %v", err)
	}
}

func TestTopologyHealthContainsDivergentRegistry(t *testing.T) {
	f, _, a, b := newTwoAdmittedProfiles(t)

	f.labs.tunnelStates.setForTest(b.info.ProfileID,
		&profileTunnelState{tunnelProfile: b.info.ProfileID, namespace: a.state.namespace})

	f.labs.mu.Lock()
	err := f.labs.checkTopologyHealthLocked(topologyBuildProfile, time.Now())
	f.labs.mu.Unlock()

	if !errors.Is(err, errLabUncertain) || !f.labs.safety.hasLostOwnership() {
		t.Fatalf("divergent registry: %v", err)
	}
}

func TestTopologyHealthOwnProfileGoesAhead(t *testing.T) {
	f, backend, a, _ := newTwoAdmittedProfiles(t)
	a.state.preparedLease.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

	labA, exists := f.labs.labs.get(a.info.ProfileID)
	if !exists {
		t.Fatal("missing A")
	}

	if _, err := f.labs.execute(context.Background(), existingLabRequest(OpDeleteLab, labA), f.verifier); err != nil {
		t.Fatalf("A's teardown waited for A's own check: %v", err)
	}

	if backend.byNamespace[a.info.Namespace].cleanups != 1 {
		t.Fatal("A's tunnel was not cleaned up")
	}
}

func TestTopologyHealthBlockLeavesTeardown(t *testing.T) {
	f, _, a, b := newTwoAdmittedProfiles(t)
	a.state.preparedLease.monitor.expiresAt = time.Now().Add(-time.Second)

	f.labs.mu.RLock()
	f.labs.blockNewAuthorizationLocked()
	f.labs.mu.RUnlock()

	labB, exists := f.labs.labs.get(b.info.ProfileID)
	if !exists {
		t.Fatal("missing B")
	}

	if _, err := f.labs.execute(context.Background(), existingLabRequest(OpDeleteLab, labB), f.verifier); err != nil {
		t.Fatalf("teardown under a block: %v", err)
	}
}

func TestTopologyHealthMonitorWaitsForAdmittedWriter(t *testing.T) {
	f, backend, a, b := newTwoAdmittedProfiles(t)

	gated := &gatedDeleteBackend{fakeLifecycleBackend: f.backend, started: make(chan struct{}, 1), release: make(chan struct{})}
	f.labs.backend = gated

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	labB, exists := f.labs.labs.get(b.info.ProfileID)
	if !exists {
		t.Fatal("missing B")
	}

	running := startTopology(f.labs, ctx, ctx, existingLabRequest(OpDeleteLab, labB), f.verifier)

	select {
	case <-gated.started:
	case err := <-running:
		t.Fatalf("writer ended before its kernel work: %v", err)
	case <-ctx.Done():
		t.Fatal("writer was not admitted")
	}

	ka := backend.byNamespace[a.info.Namespace]
	before := ka.calls

	f.labs.topology.mu.Lock()
	admitted := f.labs.topology.current != nil && f.labs.topology.current.running
	f.labs.topology.mu.Unlock()

	if !admitted {
		t.Fatal("the writer is not the admitted ticket")
	}

	// Due only now, after the writer's health check: a check that got in would probe.
	a.state.preparedLease.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

	if renewed, err := f.labs.monitorProfilePreparedOnce(ctx, a.state); renewed != nil || err != nil || ka.calls != before {
		t.Fatalf("monitor ran beside an admitted writer: %v", err)
	}

	close(gated.release)

	if err := topologyResult(t, running); err != nil {
		t.Fatal(err)
	}
}

// A profile's own check waits while its own teardown waits; another profile's check enters.
func TestTopologyHealthOwnMonitorWaitsForItsTeardown(t *testing.T) {
	f, backend, a, b := newTwoAdmittedProfiles(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	releaseReader := holdTopologyReader(t, f.labs, topologyOtherProfile)

	labA, exists := f.labs.labs.get(a.info.ProfileID)
	if !exists {
		t.Fatal("missing A")
	}

	done := startTopology(f.labs, ctx, ctx, existingLabRequest(OpDeleteLab, labA), f.verifier)
	waitTopologyTicket(t, f.labs, done, anyTicket)

	due := time.Now().Add(-egressMonitorInterval)
	a.state.preparedLease.monitor.checkedAt, b.state.preparedLease.monitor.checkedAt = due, due

	ka, kb := backend.byNamespace[a.info.Namespace], backend.byNamespace[b.info.Namespace]
	beforeA, beforeB := ka.calls, kb.calls

	if renewed, err := f.labs.monitorProfilePreparedOnce(ctx, a.state); renewed != nil || err != nil || ka.calls != beforeA {
		t.Fatalf("A's check ran beside A's waiting teardown: %v", err)
	}

	if renewed, err := f.labs.monitorProfilePreparedOnce(ctx, b.state); renewed == nil || err != nil || kb.calls != beforeB+1 {
		t.Fatalf("B's check refused beside A's waiting teardown: %v", err)
	}

	releaseReader()

	if err := topologyResult(t, done); err != nil {
		t.Fatal(err)
	}
}

// A connect refused for another profile's health keeps its capability.
func TestTopologyHealthRefusedConnectKeepsCapability(t *testing.T) {
	f, backend, a, b := newTwoAdmittedProfiles(t)
	ctx := context.Background()

	labB, exists := f.labs.labs.get(b.info.ProfileID)
	if !exists {
		t.Fatal("missing B")
	}

	if _, err := f.labs.execute(ctx, existingLabRequest(OpDeleteLab, labB), f.verifier); err != nil {
		t.Fatal(err)
	}

	labC := f.createLab(t, topologyBuildProfile)
	kc := newMultiProfileTestTunnel(netip.MustParseAddr("8.8.8.8"))
	backend.byNamespace[labC.Namespace] = kc

	a.state.preparedLease.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

	connect := f.connectRequestFor(labC)

	if _, err := f.labs.execute(ctx, connect, f.verifier); !errors.Is(err, errLabBusy) || kc.connects != 0 {
		t.Fatalf("connect beside a due monitor: %v", err)
	}

	if _, err := f.labs.monitorProfilePreparedOnce(ctx, a.state); err != nil {
		t.Fatal(err)
	}

	if lab, err := f.labs.execute(ctx, connect, f.verifier); err != nil || lab.State != LabTunnelConfigured {
		t.Fatalf("connect refused after renewal, or its capability lost: %+v %v", lab, err)
	}
}

// Another profile's check enters beside a waiting ticket only. Refusing it beside an admitted ticket
// needs the running flag, not only the held coordinator.
func TestTopologyAdmissionMonitorReader(t *testing.T) {
	var admission topologyAdmission
	var coordinator sync.RWMutex

	ticket, ok := admission.beginFor(true, lifecycleProfile)
	if !ok {
		t.Fatal("ticket refused")
	}

	if !admission.tryMonitorReader(&coordinator, tunnelTestProfile) {
		t.Fatal("another profile's monitor refused beside a waiting ticket")
	}

	coordinator.RUnlock()

	if admission.tryMonitorReader(&coordinator, lifecycleProfile) {
		coordinator.RUnlock()
		t.Fatal("the waiting operation's own monitor entered")
	}

	if !admission.tryAdmit(ticket, &coordinator) {
		t.Fatal("ticket not admitted")
	}

	coordinator.Unlock()

	if admission.tryMonitorReader(&coordinator, tunnelTestProfile) {
		coordinator.RUnlock()
		t.Fatal("monitor entered beside an admitted ticket")
	}

	admission.end(ticket)

	if !admission.tryMonitorReader(&coordinator, lifecycleProfile) {
		t.Fatal("monitor refused with no ticket")
	}

	coordinator.RUnlock()
}

// With one slot no health is read: a sealed lab's teardown goes ahead beside a due lease.
func TestTopologyHealthOnlyWithSeveralSlots(t *testing.T) {
	f := newTunnelFixture(t)
	sealed := f.createLab(t, tunnelTestProfile)

	backend := &multiProfileTestBackend{byNamespace: make(map[string]*fakeTrafficWindowBackend)}
	f.labs.tunnels, f.labs.multiProbes, f.labs.generationProbes = backend, backend, backend

	ka := newMultiProfileTestTunnel(netip.MustParseAddr("8.8.4.4"))
	backend.byNamespace[f.lab.Namespace] = ka

	if _, err := f.execute(f.connectRequest()); err != nil {
		t.Fatal(err)
	}

	ka.generation = ipcGenerationA
	a := prepareIsolationLease(t, f, backend, f.lab, testLeaseReservation)
	a.state.preparedLease.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

	if _, err := f.labs.execute(context.Background(), existingLabRequest(OpDeleteLab, sealed), f.verifier); err != nil {
		t.Fatalf("one slot read another profile's health: %v", err)
	}
}

func TestExperimentalDualTunnelLifecycle(t *testing.T) {
	backend := &multiProfileTestBackend{byNamespace: make(map[string]*fakeTrafficWindowBackend)}

	if limit := NewGenerationProbeLifecycle(&fakeLifecycleBackend{}, backend).tunnelStates.slotLimit(); limit != 1 {
		t.Fatalf("default slots: %d", limit)
	}

	l := NewExperimentalDualTunnelLifecycle(&fakeLifecycleBackend{}, backend)
	if limit := l.tunnelStates.slotLimit(); limit != 2 || l.generationProbes == nil || l.multiProbes == nil {
		t.Fatalf("experimental slots: %d", limit)
	}
}
