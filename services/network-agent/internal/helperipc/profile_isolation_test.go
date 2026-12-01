package helperipc

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"
)

const isolationReservationB = "reservation_ffffffffffffffffffffffffffffffff"

// isolationWindowBackend records which namespace and generation a window was opened for.
type isolationWindowBackend struct {
	*fakeTrafficWindowBackend

	lastNamespace  string
	lastGeneration string
}

func (b *isolationWindowBackend) WithTrafficWindow(
	ctx context.Context,
	namespace, generation string,
	expectedIP netip.Addr,
	uid uint32,
	healthUntil time.Time,
	run func(context.Context) error,
) error {
	b.lastNamespace = namespace
	b.lastGeneration = generation

	return b.fakeTrafficWindowBackend.WithTrafficWindow(ctx, namespace, generation, expectedIP, uid, healthUntil, run)
}

// newProfileIsolationFixture connects A's tunnel, with B's lab created beside it and still sealed.
func newProfileIsolationFixture(t *testing.T) (*tunnelFixture, *isolationWindowBackend, LabInfo) {
	return newProfileIsolationFixtureWithLimit(t, 1)
}

func newProfileIsolationFixtureWithLimit(t *testing.T, limit int) (*tunnelFixture, *isolationWindowBackend, LabInfo) {
	t.Helper()

	f := newTunnelFixture(t)
	f.labs.tunnelStates.maxSlots = limit
	other := f.createLab(t, tunnelTestProfile)

	if _, err := f.execute(f.connectRequest()); err != nil {
		t.Fatal(err)
	}

	multi := &fakeMultiProbeTunnelBackend{fakeTunnelBackend: f.tunnels, pin: netip.MustParseAddr("9.9.9.9")}
	generation := &fakeGenerationProbeBackend{fakeMultiProbeTunnelBackend: multi, generation: ipcGenerationA}
	windows := &isolationWindowBackend{
		fakeTrafficWindowBackend: &fakeTrafficWindowBackend{fakeGenerationProbeBackend: generation},
	}

	f.labs.tunnels = generation
	f.labs.multiProbes = generation
	f.labs.generationProbes = windows

	return f, windows, other
}

type isolationLease struct {
	state       *profileTunnelState
	probe       Request
	reservation Request
	preparation Request
	info        PreparedLeaseInfo
}

// prepareIsolationLease probes lab's tunnel, reserves its candidate and prepares the lease.
func prepareIsolationLease(
	t *testing.T,
	f *tunnelFixture,
	backend GenerationProbeTunnelBackend,
	lab LabInfo,
	reservationID string,
) isolationLease {
	t.Helper()

	pin, err := backend.MultiProbePolicyPin()
	if err != nil {
		t.Fatal(err)
	}

	generation, err := backend.CurrentTunnelGeneration(lab.Namespace)
	if err != nil {
		t.Fatal(err)
	}

	probe := f.mint(generationProbeIntent(t, lab, pin.String(), generation))
	if _, err := f.labs.executeMultiProbe(context.Background(), probe, f.verifier); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(lab.ProfileID)
	if state == nil || state.verifiedEvidence == nil {
		t.Fatal("missing verified evidence")
	}

	intent, err := candidateIntentFromEvidence(state.verifiedEvidence)
	if err != nil {
		t.Fatal(err)
	}

	reservation := f.mint(intent)

	candidate, err := runCandidateRequest(f, reservation)
	if err != nil {
		t.Fatal(err)
	}

	binding, err := prepareLeaseIntent(candidate, testLeaseAuthority, reservationID)
	if err != nil {
		t.Fatal(err)
	}

	preparation := f.mint(binding)

	lease, err := runPrepareLease(f, preparation)
	if err != nil {
		t.Fatal(err)
	}

	return isolationLease{state: state, probe: probe, reservation: reservation, preparation: preparation, info: lease}
}

// The tunnel passes from profile A to profile B only once A's cleanup is confirmed, and nothing
// late from A reaches B.
func TestCrossProfileIsolationLifecycle(t *testing.T) {
	ctx := context.Background()

	f, backend, labB := newProfileIsolationFixture(t)
	labA := f.lab

	a := prepareIsolationLease(t, f, backend, labA, testLeaseReservation)

	planeA := newPreparedTestPlane(t, a.state.preparedLease)
	planeA.uid = 1001
	a.state.proxyPlane.Store(planeA)

	connectB := f.connectRequestFor(labB)

	if _, err := f.execute(connectB); !errors.Is(err, errTunnelSlotBusy) {
		t.Fatalf("B connected beside A: %v", err)
	}

	if backend.connects != 1 || a.state.preparedLease == nil || planeA.ctx.Err() != nil {
		t.Fatal("refusing B changed A")
	}

	backend.cleanupErr = errors.New("synthetic cleanup failure")

	if _, err := f.execute(existingLabRequest(OpDisconnect, labA)); !errors.Is(err, errLabUncertain) {
		t.Fatalf("uncertain cleanup: %v", err)
	}

	if f.labs.tunnelStates.lookupPublished(labA.ProfileID) != a.state {
		t.Fatal("a failed cleanup lost A's ownership")
	}

	if planeA.ctx.Err() == nil || a.state.preparedLease != nil {
		t.Fatal("a failed cleanup kept A's authorization")
	}

	recordA := f.labs.candidateRetirements[a.info.ReservationNonce]
	if recordA == nil || recordA.retired {
		t.Fatal("an uncertain cleanup proved A's retirement")
	}

	if _, err := f.execute(connectB); !errors.Is(err, errTunnelSlotBusy) {
		t.Fatalf("B connected beside an uncertain cleanup: %v", err)
	}

	backend.cleanupErr = nil

	if _, err := f.execute(existingLabRequest(OpDisconnect, labA)); err != nil {
		t.Fatal(err)
	}

	if !recordA.retired {
		t.Fatal("a confirmed cleanup did not retire A")
	}

	if f.labs.tunnelStates.lookupPublished(labA.ProfileID) != nil {
		t.Fatal("A is still published")
	}

	// The same capability: the refusals did not consume it.
	if _, err := f.execute(connectB); err != nil {
		t.Fatalf("B could not claim the released slot: %v", err)
	}

	b := prepareIsolationLease(t, f, backend, labB, isolationReservationB)

	if b.state == a.state || b.info.TunnelGeneration != ipcGenerationB || b.info.ProfileID != labB.ProfileID {
		t.Fatal("B inherited A's attempt")
	}

	p := b.state.preparedLease

	planeB := newPreparedTestPlane(t, p)
	planeB.uid = 1001
	b.state.proxyPlane.Store(planeB)

	calls, cleanups, verifies, health := backend.calls, backend.cleanups, backend.verifies, p.monitor

	if _, err := f.labs.executeMultiProbe(ctx, f.mint(*a.probe.Intent), f.verifier); err == nil {
		t.Fatal("a late probe of A accepted")
	}

	if _, err := runCandidateRequest(f, f.mint(*a.reservation.Intent)); err == nil {
		t.Fatal("a late reservation of A accepted")
	}

	if _, err := runPrepareLease(f, f.mint(*a.preparation.Intent)); err == nil {
		t.Fatal("a late preparation of A accepted")
	}

	err := f.labs.withProfileTrafficWindow(ctx, a.state, planeA, 1001, func(context.Context) error {
		t.Error("A's retired keeper opened a window")
		return nil
	})
	if !errors.Is(err, errLabAuthorization) {
		t.Fatalf("A's retired keeper: %v", err)
	}

	f.labs.mu.Lock()
	renewed, err := f.labs.monitorProfilePreparedLocked(ctx, a.state)
	f.labs.mu.Unlock()

	if err != nil || renewed != nil {
		t.Fatalf("A's retired monitor check: %v", err)
	}

	receipt, err := runRevokeLease(f, revokeRequest(t, f, a.preparation))
	if err != nil || !receipt.GenerationRetired || receipt.Intent.ProfileID != labA.ProfileID ||
		receipt.Intent.TunnelGeneration != ipcGenerationA {
		t.Fatalf("A's late revocation: %+v %v", receipt, err)
	}

	if _, err := f.execute(existingLabRequest(OpDeleteLab, labA)); err != nil {
		t.Fatal(err)
	}

	if backend.calls != calls || backend.cleanups != cleanups || backend.verifies != verifies || backend.opened != 0 ||
		f.labs.safety.creationBlocked() {
		t.Fatal("A's late operations reached B's tunnel")
	}

	if b.state.preparedLease != p || p.monitor != health || b.state.proxyPlane.Load() != planeB ||
		planeB.ctx.Err() != nil {
		t.Fatal("A's late operations changed B's authorization")
	}

	if recordB := f.labs.candidateRetirements[b.info.ReservationNonce]; recordB == nil || recordB.retired {
		t.Fatal("A's retirement also retired B")
	}

	if err := f.labs.withProfileTrafficWindow(ctx, b.state, planeB, 1001, func(context.Context) error {
		return nil
	}); err != nil {
		t.Fatalf("B's keeper refused: %v", err)
	}

	if backend.opened != 1 || backend.lastNamespace != labB.Namespace || backend.lastGeneration != ipcGenerationB {
		t.Fatal("B's window used another namespace or generation")
	}

	p.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

	if err := f.labs.monitorPreparedOnce(ctx); err != nil {
		t.Fatal(err)
	}

	if backend.calls != calls+1 || b.state.preparedLease != p || !p.monitor.checkedAt.After(health.checkedAt) {
		t.Fatal("B's monitor did not renew")
	}
}

// Two profiles connecting at once: one attempt is admitted, and the other's capability stays unused.
func TestCrossProfileConcurrentAdmission(t *testing.T) {
	f := newTunnelFixture(t)

	labs := []LabInfo{f.lab, f.createLab(t, tunnelTestProfile)}
	requests := []Request{f.connectRequestFor(labs[0]), f.connectRequestFor(labs[1])}

	type result struct {
		index int
		err   error
	}

	start := make(chan struct{})
	results := make(chan result, len(requests))

	for i := range requests {
		go func(index int) {
			<-start

			_, err := f.execute(requests[index])
			results <- result{index: index, err: err}
		}(i)
	}

	close(start)

	winner, loser := -1, -1

	for range requests {
		res := <-results

		if res.err == nil {
			if winner != -1 {
				t.Fatal("both profiles connected")
			}

			winner = res.index

			continue
		}

		if !errors.Is(res.err, errLabBusy) && !errors.Is(res.err, errTunnelSlotBusy) {
			t.Fatalf("unexpected refusal: %v", res.err)
		}

		loser = res.index
	}

	if winner == -1 || loser == -1 {
		t.Fatal("expected exactly one admitted profile")
	}

	if f.tunnels.connects != 1 {
		t.Fatal("both attempts reached the backend")
	}

	r := &f.labs.tunnelStates

	winnerState := r.lookupPublished(labs[winner].ProfileID)
	if winnerState == nil || len(r.byProfile) != 1 || r.lookupPublished(labs[loser].ProfileID) != nil {
		t.Fatal("inconsistent ownership after concurrent connects")
	}

	if _, err := f.execute(existingLabRequest(OpDisconnect, labs[winner])); err != nil {
		t.Fatal(err)
	}

	if _, err := f.execute(requests[loser]); err != nil {
		t.Fatalf("the losing capability was consumed: %v", err)
	}

	loserState := r.lookupPublished(labs[loser].ProfileID)
	if loserState == nil || loserState == winnerState || r.lookupPublished(labs[winner].ProfileID) != nil ||
		len(r.byProfile) != 1 || f.tunnels.connects != 2 {
		t.Fatal("the slot did not pass to the other profile")
	}
}

// newTwoPreparedProfiles prepares a lease on A's tunnel and on B's. For membership and routing only:
// the fake backend has one generation for both tunnels, so it does not carry two tunnels' traffic.
func newTwoPreparedProfiles(t *testing.T) (*tunnelFixture, isolationLease, isolationLease) {
	t.Helper()

	f, backend, other := newProfileIsolationFixtureWithLimit(t, 2)

	a := prepareIsolationLease(t, f, backend, f.lab, testLeaseReservation)

	if _, err := f.execute(f.connectRequestFor(other)); err != nil {
		t.Fatal(err)
	}

	backend.mutate = func(o *MultiProbeObservation) {
		ip := netip.MustParseAddr("8.8.8.8")
		o.IPv4 = ip

		for i := range o.Sources {
			o.Sources[i].IPv4 = ip
		}
	}

	b := prepareIsolationLease(t, f, backend, other, isolationReservationB)

	return f, a, b
}
