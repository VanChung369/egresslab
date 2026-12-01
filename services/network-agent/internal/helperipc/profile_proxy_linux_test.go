//go:build linux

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

func profileProxyBinding(t *testing.T, lease PreparedLeaseInfo) helperauth.Intent {
	t.Helper()

	binding, err := prepareLeaseIntent(lease.CandidateInfo, lease.AuthorityID, lease.ReservationID)
	if err != nil {
		t.Fatal(err)
	}

	return binding
}

// profileProxyRequest is a stream request for binding, consumed on arrival as the server does.
func profileProxyRequest(t *testing.T, f *tunnelFixture, binding helperauth.Intent) *proxyRequest {
	t.Helper()

	intent, err := helperauth.NewOpenProxyStreamIntent(binding, netip.MustParseAddrPort("93.184.216.34:443"))
	if err != nil {
		t.Fatal(err)
	}

	req := f.mint(intent)
	if err := consumeProxyRequest(req, f.verifier); err != nil {
		t.Fatal(err)
	}

	return &proxyRequest{ctx: context.Background(), req: req, result: make(chan proxyAdmission, 1)}
}

// A request for any other binding is refused before the published plane's queue, and leaves it alone.
func TestProfileProxyPlaneRejectsForeignBinding(t *testing.T) {
	f, _, _, lease := newTrafficWindowFixture(t)

	binding := profileProxyBinding(t, lease)
	state := f.labs.tunnelStates.publishedSingle()

	plane := newPreparedTestPlane(t, state.preparedLease)
	plane.uid = 1001
	state.proxyPlane.Store(plane)
	t.Cleanup(func() { plane.close(errLabAuthorization) })

	k := proxyKeeper{verifier: f.verifier, runtimeID: multiProbeTestRuntimeID, uid: 1001}

	// A keeper holds the lock through its windows: admission must not need it.
	f.labs.mu.Lock()
	defer f.labs.mu.Unlock()

	for _, mode := range []string{"profile", "namespace", "generation", "reservation", "authority", "egress IP"} {
		t.Run(mode, func(t *testing.T) {
			bad := binding

			switch mode {
			case "profile":
				bad.ProfileID = tunnelTestProfile
			case "namespace":
				bad.Namespace = "egresslab-lab-ffffffffffffffff"
			case "generation":
				bad.TunnelGeneration = ipcGenerationB
			case "reservation":
				bad.ReservationID = "reservation_ffffffffffffffffffffffffffffffff"
			case "authority":
				bad.AuthorityID = "authority_ffffffffffffffffffffffffffffffff"
			case "egress IP":
				bad.EgressIPv4 = "8.8.8.8"
			}

			got, err := f.labs.joinProxyPlane(context.Background(), profileProxyRequest(t, f, bad), k)
			if !errors.Is(err, errLabAuthorization) || got != nil {
				t.Fatalf("a foreign request joined: %v", err)
			}

			if !plane.idle() || plane.ctx.Err() != nil || state.proxyPlane.Load() != plane {
				t.Fatal("a foreign request changed the plane")
			}
		})
	}

	t.Run("UID", func(t *testing.T) {
		other := k
		other.uid = 1002

		got, err := f.labs.joinProxyPlane(context.Background(), profileProxyRequest(t, f, binding), other)
		if !errors.Is(err, errLabAuthorization) || got != nil {
			t.Fatalf("another UID joined: %v", err)
		}

		if !plane.idle() || plane.ctx.Err() != nil || state.proxyPlane.Load() != plane {
			t.Fatal("another UID changed the plane")
		}
	})

	foreign, err := preparedRevocationIntent(state.preparedLease)
	if err != nil {
		t.Fatal(err)
	}

	foreign.ReservationID = isolationReservationB
	defer f.labs.proxyReleases.begin(foreign)()

	valid := profileProxyRequest(t, f, binding)

	if got, err := f.labs.joinProxyPlane(context.Background(), valid, k); err != nil || got != plane {
		t.Fatalf("a valid request refused: %v", err)
	}

	if !plane.withdraw(valid) {
		t.Fatal("the valid request was not queued")
	}
}

// From the published snapshot alone, with the lock held and the barrier up: another profile's tunnel
// refuses at once, even with no plane, and a malformed snapshot is uncertain for any profile.
func TestProfileProxySnapshotLookup(t *testing.T) {
	f, _, _, lease := newTrafficWindowFixture(t)

	binding := profileProxyBinding(t, lease)
	state := f.labs.tunnelStates.publishedSingle()
	published := f.labs.tunnelStates.published.Load()
	k := proxyKeeper{verifier: f.verifier, runtimeID: multiProbeTestRuntimeID, uid: 1001}

	f.labs.mu.Lock()
	defer f.labs.mu.Unlock()
	defer f.labs.tunnelStates.published.Store(published)

	own, err := preparedRevocationIntent(state.preparedLease)
	if err != nil {
		t.Fatal(err)
	}

	defer f.labs.proxyReleases.begin(own)()

	other := binding
	other.ProfileID = tunnelTestProfile

	if got, err := f.labs.joinProxyPlane(context.Background(), profileProxyRequest(t, f, other), k); !errors.Is(err, errLabAuthorization) || got != nil {
		t.Fatalf("another profile's request: %v", err)
	}

	for name, snapshot := range map[string]*profileTunnelSnapshot{
		"two tunnels": {byProfile: map[string]*profileTunnelState{
			binding.ProfileID: state,
			tunnelTestProfile: {tunnelProfile: tunnelTestProfile, namespace: "egresslab-lab-ffffffffffffffff"},
		}},
		"nil state":         {byProfile: map[string]*profileTunnelState{binding.ProfileID: nil}},
		"empty":             {byProfile: map[string]*profileTunnelState{}},
		"under another key": {byProfile: map[string]*profileTunnelState{tunnelTestProfile: state}},
	} {
		f.labs.tunnelStates.published.Store(snapshot)

		for _, request := range []helperauth.Intent{binding, other} {
			if got, err := f.labs.joinProxyPlane(context.Background(), profileProxyRequest(t, f, request), k); !errors.Is(err, errLabUncertain) || got != nil {
				t.Errorf("%s, %s: %v", name, request.ProfileID, err)
			}
		}
	}
}

// With the lock free, a malformed snapshot goes to the locked path, which contains it.
func TestProfileProxyMalformedSnapshotContains(t *testing.T) {
	f, _, _, lease := newTrafficWindowFixture(t)

	state := f.labs.tunnelStates.publishedSingle()
	k := proxyKeeper{verifier: f.verifier, runtimeID: multiProbeTestRuntimeID, uid: 1001}

	f.labs.tunnelStates.published.Store(&profileTunnelSnapshot{byProfile: map[string]*profileTunnelState{state.tunnelProfile: nil}})

	if got, err := f.labs.joinProxyPlane(context.Background(), profileProxyRequest(t, f, profileProxyBinding(t, lease)), k); !errors.Is(err, errLabUncertain) || got != nil {
		t.Fatalf("a malformed snapshot: %v", err)
	}

	if !f.labs.safety.creationBlocked() || state.preparedLease != nil || state.proxyPlane.Load() != nil {
		t.Fatal("a malformed snapshot was not contained")
	}
}

func TestProfileProxyLockedAdmission(t *testing.T) {
	f, _, _, lease := newTrafficWindowFixture(t)

	binding := profileProxyBinding(t, lease)
	state := f.labs.tunnelStates.publishedSingle()

	f.labs.mu.Lock()
	defer f.labs.mu.Unlock()

	bad := binding
	bad.TunnelGeneration = ipcGenerationB

	if _, _, created, err := f.labs.joinProxyPlaneLocked(context.Background(), profileProxyRequest(t, f, bad), 1001); !errors.Is(err, errLabAuthorization) || created || state.proxyPlane.Load() != nil {
		t.Fatalf("a foreign request created a plane: %v", err)
	}

	valid := profileProxyRequest(t, f, binding)

	owner, plane, created, err := f.labs.joinProxyPlaneLocked(context.Background(), valid, 1001)
	if err != nil || !created || owner != state || plane == nil || state.proxyPlane.Load() != plane {
		t.Fatalf("plane creation: %v", err)
	}
	t.Cleanup(func() { plane.close(errLabAuthorization) })

	if _, _, created, err := f.labs.joinProxyPlaneLocked(context.Background(), profileProxyRequest(t, f, bad), 1001); !errors.Is(err, errLabAuthorization) || created || plane.ctx.Err() != nil || state.proxyPlane.Load() != plane {
		t.Fatalf("a foreign request replaced the plane: %v", err)
	}

	if !plane.withdraw(valid) {
		t.Fatal("the first request was lost")
	}

	if _, _, created, err := f.labs.joinProxyPlaneLocked(context.Background(), profileProxyRequest(t, f, binding), 1002); !errors.Is(err, errLabUncertain) || created || plane.ctx.Err() != nil || state.proxyPlane.Load() != plane {
		t.Fatalf("another UID replaced the plane: %v", err)
	}

	// A plane that marked itself closing is replaced; one that does not serve the lease is refused.
	plane.mu.Lock()
	plane.closing = true
	plane.mu.Unlock()

	next := profileProxyRequest(t, f, binding)

	_, replacement, created, err := f.labs.joinProxyPlaneLocked(context.Background(), next, 1001)
	if err != nil || !created || replacement == plane || plane.ctx.Err() == nil || state.proxyPlane.Load() != replacement {
		t.Fatalf("a closing plane was not replaced: %v", err)
	}
	t.Cleanup(func() { replacement.close(errLabAuthorization) })

	foreignPlane := newPreparedTestPlane(t, state.preparedLease)
	foreignPlane.uid = 1001
	foreignPlane.revocationIntent.TunnelGeneration = ipcGenerationB
	state.proxyPlane.Store(foreignPlane)

	if _, _, created, err := f.labs.joinProxyPlaneLocked(context.Background(), profileProxyRequest(t, f, binding), 1001); !errors.Is(err, errLabUncertain) || created || foreignPlane.ctx.Err() != nil || state.proxyPlane.Load() != foreignPlane {
		t.Fatalf("a plane not serving the lease was replaced: %v", err)
	}
}

func TestProfileProxyAuthorizationRejectsStalePlane(t *testing.T) {
	f, _, _, lease := newTrafficWindowFixture(t)

	state := f.labs.tunnelStates.publishedSingle()
	p := state.preparedLease

	oldPlane, currentPlane := newPreparedTestPlane(t, p), newPreparedTestPlane(t, p)
	oldPlane.uid, currentPlane.uid = 1001, 1001
	state.proxyPlane.Store(currentPlane)

	r := profileProxyRequest(t, f, profileProxyBinding(t, lease))
	k := proxyKeeper{verifier: f.verifier, runtimeID: multiProbeTestRuntimeID, uid: 1001}

	f.labs.mu.Lock()
	defer f.labs.mu.Unlock()

	if _, err := f.labs.authorizeProxyRequestLocked(state, oldPlane, r.req, k); !errors.Is(err, errLabAuthorization) {
		t.Fatalf("a stale plane authorized a dial: %v", err)
	}

	if destination, err := f.labs.authorizeProxyRequestLocked(state, currentPlane, r.req, k); err != nil ||
		destination.String() != "93.184.216.34:443" {
		t.Fatalf("the current plane refused: %v", err)
	}
}

// A request for an attempt with no lease left still has a diverged copy contained, not just refused.
func TestProfileProxyDivergenceWithoutLeaseContains(t *testing.T) {
	f, _, _, lease := newTrafficWindowFixture(t)

	state := f.labs.tunnelStates.publishedSingle()
	req := profileProxyRequest(t, f, profileProxyBinding(t, lease))
	state.preparedLease = nil

	f.labs.tunnelStates.published.Store(&profileTunnelSnapshot{byProfile: map[string]*profileTunnelState{
		f.lab.ProfileID: {tunnelProfile: f.lab.ProfileID, namespace: f.lab.Namespace},
	}})

	f.labs.mu.Lock()
	_, _, created, err := f.labs.joinProxyPlaneLocked(context.Background(), req, 1001)
	f.labs.mu.Unlock()

	if !errors.Is(err, errLabUncertain) || created || !f.labs.safety.creationBlocked() || state.proxyPlane.Load() != nil {
		t.Fatalf("a diverged registry was only refused: %v", err)
	}
}

func TestLifecycleSafetyRefusesProxyFastPath(t *testing.T) {
	for _, mode := range []string{"closed", "blocked"} {
		t.Run(mode, func(t *testing.T) {
			f, _, _, lease := newTrafficWindowFixture(t)

			state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
			plane := newPreparedTestPlane(t, state.preparedLease)
			plane.uid = 1001
			state.proxyPlane.Store(plane)
			t.Cleanup(func() { plane.close(errLabAuthorization) })

			k := proxyKeeper{verifier: f.verifier, runtimeID: multiProbeTestRuntimeID, uid: 1001}
			r := profileProxyRequest(t, f, profileProxyBinding(t, lease))

			switch mode {
			case "closed":
				f.labs.safety.beginShutdown()
			case "blocked":
				f.labs.safety.blockNewCreation()
			}

			// Held, so that only the lock-free path can answer.
			f.labs.mu.Lock()
			got, err := f.labs.joinProxyPlane(context.Background(), r, k)
			f.labs.mu.Unlock()

			if got != nil || !errors.Is(err, errLabAuthorization) {
				t.Fatalf("unsafe admission: %v", err)
			}

			if !plane.idle() {
				t.Fatal("an unsafe request entered the queue")
			}
		})
	}
}

func TestLifecycleSafetyRefusesLockedProxyPaths(t *testing.T) {
	for _, mode := range []string{"closed", "blocked"} {
		t.Run(mode, func(t *testing.T) {
			f, _, _, lease := newTrafficWindowFixture(t)

			state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
			binding := profileProxyBinding(t, lease)
			k := proxyKeeper{verifier: f.verifier, runtimeID: multiProbeTestRuntimeID, uid: 1001}
			join, dial := profileProxyRequest(t, f, binding), profileProxyRequest(t, f, binding)

			plane := newPreparedTestPlane(t, state.preparedLease)
			plane.uid = 1001

			switch mode {
			case "closed":
				f.labs.safety.beginShutdown()
			case "blocked":
				f.labs.safety.blockNewCreation()
			}

			f.labs.mu.Lock()
			defer f.labs.mu.Unlock()

			if _, _, created, err := f.labs.joinProxyPlaneLocked(context.Background(), join, 1001); !errors.Is(err,
				errLabAuthorization) || created || state.proxyPlane.Load() != nil {
				t.Fatalf("an unsafe request created a plane: %v", err)
			}

			state.proxyPlane.Store(plane)

			if _, err := f.labs.authorizeProxyRequestLocked(state, plane, dial.req, k); !errors.Is(err, errLabAuthorization) {
				t.Fatalf("an unsafe request was authorized to dial: %v", err)
			}
		})
	}
}

func TestProxyReleaseBarrierHoldsBackItsOwnStreams(t *testing.T) {
	f, _, _, lease := newTrafficWindowFixture(t)

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	binding := profileProxyBinding(t, lease)
	k := proxyKeeper{verifier: f.verifier, runtimeID: multiProbeTestRuntimeID, uid: 1001}

	own, err := preparedRevocationIntent(state.preparedLease)
	if err != nil {
		t.Fatal(err)
	}

	queued := profileProxyRequest(t, f, binding)

	plane := newPreparedTestPlane(t, state.preparedLease)
	plane.uid = 1001
	state.proxyPlane.Store(plane)

	if !plane.submit(queued) {
		t.Fatal("the first request was not queued")
	}

	end := f.labs.proxyReleases.begin(own)
	defer end()

	f.labs.mu.Lock()
	defer f.labs.mu.Unlock()

	if got, err := f.labs.joinProxyPlane(context.Background(), profileProxyRequest(t, f, binding), k); got != nil ||
		!errors.Is(err, errLabBusy) {
		t.Fatalf("a live plane took a request beside its waiting release: %v", err)
	}

	if _, err := f.labs.authorizeProxyRequestLocked(state, plane, queued.req, k); !errors.Is(err, errLabBusy) {
		t.Fatalf("a request queued before the release was authorized to dial: %v", err)
	}

	if !plane.withdraw(queued) || !plane.idle() {
		t.Fatal("the queue changed")
	}

	state.proxyPlane.Store(nil)

	if _, _, created, err := f.labs.joinProxyPlaneLocked(context.Background(), profileProxyRequest(t, f, binding),
		1001); created || !errors.Is(err, errLabBusy) || state.proxyPlane.Load() != nil {
		t.Fatalf("a plane started beside its waiting release: %v", err)
	}
}

func TestProfileProxyJoinGuard(t *testing.T) {
	f, _, _, lease := newTrafficWindowFixture(t)

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	binding := profileProxyBinding(t, lease)
	k := proxyKeeper{verifier: f.verifier, runtimeID: multiProbeTestRuntimeID, uid: 1001}

	guard, ok := f.labs.profileOps.tryAcquire(f.lab.ProfileID)
	if !ok {
		t.Fatal("profile guard refused")
	}
	defer guard.release()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	if got, err := f.labs.joinProxyPlane(ctx, profileProxyRequest(t, f, binding), k); got != nil || !errors.Is(err, errLabBusy) ||
		state.proxyPlane.Load() != nil {
		t.Fatalf("a plane started past the profile guard: %v", err)
	}

	plane := newPreparedTestPlane(t, state.preparedLease)
	plane.uid = 1001
	state.proxyPlane.Store(plane)

	r := profileProxyRequest(t, f, binding)

	if got, err := f.labs.joinProxyPlane(context.Background(), r, k); err != nil || got != plane {
		t.Fatalf("the guard blocked the fast path: %v", err)
	}

	if !plane.withdraw(r) {
		t.Fatal("the request was not queued")
	}
}

// Plane creation is shared: with another profile's reader in, a divergent registry is only contained,
// and the finalization waits for that reader.
func TestProfileProxyDivergenceBesideReader(t *testing.T) {
	f, _, _, lease := newTrafficWindowFixture(t)

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	p := state.preparedLease
	k := proxyKeeper{verifier: f.verifier, runtimeID: multiProbeTestRuntimeID, uid: 1001}
	req := profileProxyRequest(t, f, profileProxyBinding(t, lease))

	reader, ok := f.labs.tryLockProfileOperationMode(tunnelTestProfile, profileOperationMetadata)
	if !ok {
		t.Fatal("foreign reader refused")
	}

	var once sync.Once

	release := func() { once.Do(reader) }
	defer release()

	f.labs.tunnelStates.dropForTest(f.lab.ProfileID)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if got, err := f.labs.joinProxyPlane(ctx, req, k); got != nil || !errors.Is(err, errLabUncertain) {
		t.Fatalf("a plane beside a divergent registry: %v", err)
	}

	if !f.labs.safety.hasPendingContainment() || state.preparedLease != p || state.proxyPlane.Load() != nil {
		t.Fatal("plane creation finalized under a foreign reader")
	}

	release()

	if f.labs.safety.hasPendingContainment() || state.preparedLease != nil {
		t.Fatal("the last reader did not finalize")
	}
}

func TestMultiProfileProxyRouting(t *testing.T) {
	f, a, b := newTwoPreparedProfiles(t)

	planeA := newPreparedTestPlane(t, a.state.preparedLease)
	planeB := newPreparedTestPlane(t, b.state.preparedLease)
	planeA.uid, planeB.uid = 1001, 1001

	a.state.proxyPlane.Store(planeA)
	b.state.proxyPlane.Store(planeB)

	k := proxyKeeper{verifier: f.verifier, runtimeID: multiProbeTestRuntimeID, uid: 1001}

	// The lock held: only the lock-free fast path can route.
	f.labs.mu.Lock()
	defer f.labs.mu.Unlock()

	rA := profileProxyRequest(t, f, profileProxyBinding(t, a.info))
	rB := profileProxyRequest(t, f, profileProxyBinding(t, b.info))

	if got, err := f.labs.joinProxyPlane(context.Background(), rA, k); err != nil || got != planeA {
		t.Fatalf("A routed incorrectly: %v", err)
	}

	if got, err := f.labs.joinProxyPlane(context.Background(), rB, k); err != nil || got != planeB {
		t.Fatalf("B routed incorrectly: %v", err)
	}

	if !planeA.withdraw(rA) || !planeB.withdraw(rB) {
		t.Fatal("the requests did not reach their own queues")
	}

	foreign := profileProxyBinding(t, a.info)
	foreign.ProfileID = b.info.ProfileID

	if got, err := f.labs.joinProxyPlane(context.Background(), profileProxyRequest(t, f, foreign), k); got != nil ||
		!errors.Is(err, errLabAuthorization) {
		t.Fatalf("a foreign binding was accepted: %v", err)
	}

	if !planeA.idle() || !planeB.idle() {
		t.Fatal("a foreign request reached a queue")
	}
}
