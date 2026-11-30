package helperipc

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"
)

func TestProfileMonitorLockBusyProfile(t *testing.T) {
	f, backend, req := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, req); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	p := state.preparedLease
	p.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

	health := p.monitor
	calls := backend.calls

	guard, ok := f.labs.profileOps.tryAcquire(f.lab.ProfileID)
	if !ok {
		t.Fatal("profile guard refused")
	}
	t.Cleanup(func() { guard.release() })

	if err := f.labs.monitorPreparedOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	if backend.calls != calls || backend.cleanups != 0 || p.monitor != health || state.preparedLease != p {
		t.Fatal("a busy profile was monitored")
	}

	guard.release()

	other, ok := f.labs.profileOps.tryAcquire(tunnelTestProfile)
	if !ok {
		t.Fatal("other profile guard refused")
	}
	defer other.release()

	if err := f.labs.monitorPreparedOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	if backend.calls != calls+1 || !p.monitor.checkedAt.After(health.checkedAt) {
		t.Fatal("the monitor did not resume beside another profile's operation")
	}
}

func TestProfileMonitorLockHeldDuringProbe(t *testing.T) {
	f, backend, req := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, req); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	state.preparedLease.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

	checked := false

	backend.mutate = func(*MultiProbeObservation) {
		checked = true

		if own, ok := f.labs.profileOps.tryAcquire(f.lab.ProfileID); ok {
			own.release()
			t.Error("the monitor did not hold its profile's guard")
		}

		if other, ok := f.labs.profileOps.tryAcquire(tunnelTestProfile); !ok {
			t.Error("the monitor blocked another profile")
		} else {
			other.release()
		}

		if !f.labs.tunnelStates.mu.TryLock() {
			t.Error("registry locked during a probe")
		} else {
			f.labs.tunnelStates.mu.Unlock()
		}
	}

	if err := f.labs.monitorPreparedOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	if !checked {
		t.Fatal("the monitor did not reach the backend")
	}

	guard, ok := f.labs.profileOps.tryAcquire(f.lab.ProfileID)
	if !ok {
		t.Fatal("the monitor leaked its profile guard")
	}

	guard.release()
}

func TestProfileMonitorLockStaleAttempt(t *testing.T) {
	f, backend, req := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, req); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	p := state.preparedLease
	p.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

	stale := &profileTunnelState{
		tunnelProfile:       state.tunnelProfile,
		namespace:           state.namespace,
		candidateGeneration: state.candidateGeneration,
		preparedLease:       p,
	}

	health := p.monitor
	calls := backend.calls

	renewed, err := f.labs.monitorProfilePreparedOnce(context.Background(), stale)
	if err != nil || renewed != nil || backend.calls != calls || backend.cleanups != 0 || p.monitor != health ||
		f.labs.safety.creationBlocked() {
		t.Fatalf("a stale attempt's check changed the current one: %v", err)
	}

	if err := f.labs.monitorPreparedOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	if backend.calls != calls+1 {
		t.Fatal("the current attempt was not monitored")
	}
}

func TestProfileMonitorLockLegacyBusyDoesNotLeak(t *testing.T) {
	f, backend, req := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, req); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	state.preparedLease.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)
	calls := backend.calls

	f.labs.mu.Lock()
	renewed, err := f.labs.monitorProfilePreparedOnce(context.Background(), state)
	f.labs.mu.Unlock()

	if err != nil || renewed != nil || backend.calls != calls {
		t.Fatal("the monitor bypassed the lifecycle mutex")
	}

	guard, ok := f.labs.profileOps.tryAcquire(f.lab.ProfileID)
	if !ok {
		t.Fatal("a failed lifecycle lock leaked the profile guard")
	}

	guard.release()
}

func TestProfileMonitorLockReleasedOnFault(t *testing.T) {
	f, backend, req := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, req); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	state.preparedLease.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

	backend.mutate = func(o *MultiProbeObservation) { o.IPv4 = netip.MustParseAddr("8.8.8.8") }

	if err := f.labs.monitorPreparedOnce(context.Background()); err == nil {
		t.Fatal("another address did not fault the tunnel")
	}

	if state.preparedLease != nil || backend.cleanups != 1 {
		t.Fatal("the fault kept the authorization")
	}

	guard, ok := f.labs.profileOps.tryAcquire(f.lab.ProfileID)
	if !ok {
		t.Fatal("the fault leaked the profile guard")
	}

	guard.release()

	if !f.labs.mu.TryLock() {
		t.Fatal("the fault leaked the lifecycle mutex")
	}

	f.labs.mu.Unlock()
}

func TestProfileMonitorLockDivergenceContainment(t *testing.T) {
	f := newTunnelFixture(t)

	if _, err := f.execute(f.connectRequest()); err != nil {
		t.Fatal(err)
	}

	if err := f.labs.containMonitorRegistryDivergence(context.Background()); err != nil || f.labs.safety.creationBlocked() {
		t.Fatalf("a consistent registry was contained: %v", err)
	}

	f.labs.tunnelStates.published.Store(&profileTunnelSnapshot{byProfile: map[string]*profileTunnelState{
		f.lab.ProfileID: {tunnelProfile: f.lab.ProfileID, namespace: f.lab.Namespace},
	}})

	f.labs.mu.Lock()
	err := f.labs.monitorPreparedOnce(context.Background())
	f.labs.mu.Unlock()

	if err != nil || f.labs.safety.creationBlocked() {
		t.Fatalf("contained without the lifecycle lock: %v", err)
	}

	if err := f.labs.monitorPreparedOnce(context.Background()); !errors.Is(err, errLabUncertain) ||
		!f.labs.safety.creationBlocked() || f.labs.labs.peek(f.lab.ProfileID).State != LabFaulted {
		t.Fatalf("a diverged registry was not contained: %v", err)
	}
}
