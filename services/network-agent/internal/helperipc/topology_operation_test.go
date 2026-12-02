package helperipc

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

const (
	topologyBuildProfile = "profile_00000000000000cc"
	topologyOtherProfile = "profile_00000000000000dd"

	// Far below every admission wait: an answer this late came from a timeout, not the event.
	topologyPrompt = 3 * time.Second
)

// newTopologyFixture: two tunnel slots, f.lab plus a second lab, and nothing held.
func newTopologyFixture(t *testing.T) (*tunnelFixture, LabInfo) {
	t.Helper()

	f := newTunnelFixture(t)
	f.labs.tunnelStates.maxSlots = 2

	return f, f.createLab(t, tunnelTestProfile)
}

// holdTopologyReader holds a shared operation on profileID until the returned release.
func holdTopologyReader(t *testing.T, l *LabLifecycle, profileID string) func() {
	t.Helper()

	release, ok := l.tryLockProfileOperationMode(profileID, profileOperationMetadata)
	if !ok {
		t.Fatal("reader refused")
	}

	var once sync.Once
	done := func() { once.Do(release) }
	t.Cleanup(done)

	return done
}

func startTopology(l *LabLifecycle, admissionCtx, ctx context.Context, req Request, v *helperauth.Verifier) <-chan error {
	done := make(chan error, 1)

	go func() {
		_, err := l.executeWithAdmission(admissionCtx, ctx, req, v)
		done <- err
	}()

	return done
}

// waitTopologyTicket waits until a ticket that matches want is current.
func waitTopologyTicket(t *testing.T, l *LabLifecycle, done <-chan error, want func(*topologyTicket) bool) {
	t.Helper()

	deadline := time.After(topologyPrompt)

	for {
		l.topology.mu.Lock()
		current := l.topology.current
		matched := current != nil && want(current)
		l.topology.mu.Unlock()

		if matched {
			return
		}

		select {
		case err := <-done:
			t.Fatalf("writer ended early: %v", err)
		case <-deadline:
			t.Fatal("writer did not register")
		case <-time.After(time.Millisecond):
		}
	}
}

func anyTicket(*topologyTicket) bool { return true }

func topologyResult(t *testing.T, done <-chan error) error {
	t.Helper()

	select {
	case err := <-done:
		return err
	case <-time.After(topologyPrompt):
		t.Fatal("writer did not answer promptly")
		return nil
	}
}

func topologyIdle(l *LabLifecycle) bool {
	l.topology.mu.Lock()
	defer l.topology.mu.Unlock()

	return l.topology.current == nil
}

func TestTopologyOperationWaitsForReader(t *testing.T) {
	f, other := newTopologyFixture(t)
	releaseReader := holdTopologyReader(t, f.labs, f.lab.ProfileID)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	done := startTopology(f.labs, ctx, ctx, existingLabRequest(OpDeleteLab, other), f.verifier)
	waitTopologyTicket(t, f.labs, done, anyTicket)

	req := f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: topologyBuildProfile})

	if _, err := f.labs.execute(ctx, req, f.verifier); !errors.Is(err, errLabBusy) {
		t.Fatalf("build bypassed teardown: %v", err)
	}

	for _, mode := range []profileOperationMode{profileOperationMetadata, profileOperationVerify,
		profileOperationDataPlane, profileOperationLease, profileOperationProbe} {
		if release, ok := f.labs.tryLockProfileOperationMode(topologyOtherProfile, mode); ok {
			release()
			t.Fatalf("new reader (mode %d) bypassed waiting writer", mode)
		}
	}

	// Only a monitor check enters beside a waiting writer.
	release, ok := f.labs.tryLockProfileOperationMode(topologyOtherProfile, profileOperationMonitor)
	if !ok {
		t.Fatal("monitor refused beside a waiting writer")
	}

	release()

	if _, err := f.labs.snapshot(); !errors.Is(err, errLabBusy) {
		t.Fatalf("lab list bypassed waiting writer: %v", err)
	}

	if f.backend.deleted != 0 {
		t.Fatal("writer ran beside a reader")
	}

	releaseReader()

	if err := topologyResult(t, done); err != nil {
		t.Fatal(err)
	}

	// The refused request has not consumed its capability.
	if _, err := f.labs.execute(ctx, req, f.verifier); err != nil {
		t.Fatalf("refused capability was lost: %v", err)
	}

	if _, exists := f.labs.labs.get(other.ProfileID); exists {
		t.Fatal("teardown did not remove its lab")
	}

	if _, exists := f.labs.labs.get(f.lab.ProfileID); !exists {
		t.Fatal("teardown removed another profile")
	}

	if !topologyIdle(f.labs) {
		t.Fatal("ticket left behind")
	}
}

func TestTopologyTeardownSupersedesWaitingBuild(t *testing.T) {
	f, other := newTopologyFixture(t)
	releaseReader := holdTopologyReader(t, f.labs, f.lab.ProfileID)
	ctx := context.Background()
	preflights := f.backend.preflights

	build := f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: topologyBuildProfile})
	buildDone := startTopology(f.labs, ctx, ctx, build, f.verifier)
	waitTopologyTicket(t, f.labs, buildDone, func(ticket *topologyTicket) bool { return !ticket.teardown })

	teardownDone := startTopology(f.labs, ctx, ctx, existingLabRequest(OpDeleteLab, other), f.verifier)

	if err := topologyResult(t, buildDone); !errors.Is(err, errLabBusy) {
		t.Fatalf("superseded build: %v", err)
	}

	// The build's ending did not remove the teardown's ticket.
	waitTopologyTicket(t, f.labs, teardownDone, func(ticket *topologyTicket) bool { return ticket.teardown })

	if f.backend.preflights != preflights {
		t.Fatal("superseded build reached its preflight")
	}

	releaseReader()

	if err := topologyResult(t, teardownDone); err != nil {
		t.Fatal(err)
	}

	if _, err := f.labs.execute(ctx, build, f.verifier); err != nil {
		t.Fatalf("superseded build lost its capability: %v", err)
	}
}

type gatedDeleteBackend struct {
	*fakeLifecycleBackend

	started chan struct{}
	release chan struct{}
}

func (b *gatedDeleteBackend) Delete(ctx context.Context, namespace string) error {
	b.started <- struct{}{}
	<-b.release

	return b.fakeLifecycleBackend.Delete(ctx, namespace)
}

func TestTopologyOperationDoesNotPreemptRunningWriter(t *testing.T) {
	f, other := newTopologyFixture(t)
	gated := &gatedDeleteBackend{fakeLifecycleBackend: f.backend, started: make(chan struct{}, 1), release: make(chan struct{})}
	f.labs.backend = gated
	ctx := context.Background()

	running := startTopology(f.labs, ctx, ctx, existingLabRequest(OpDeleteLab, other), f.verifier)

	select {
	case <-gated.started:
	case err := <-running:
		t.Fatalf("writer ended before its kernel work: %v", err)
	case <-time.After(topologyPrompt):
		t.Fatal("writer was not admitted")
	}

	started := time.Now()

	if _, err := f.labs.execute(ctx, existingLabRequest(OpDeleteLab, f.lab), f.verifier); !errors.Is(err, errLabBusy) {
		t.Fatalf("teardown beside a running writer: %v", err)
	}

	create := f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: topologyBuildProfile})
	if _, err := f.labs.execute(ctx, create, f.verifier); !errors.Is(err, errLabBusy) {
		t.Fatalf("build beside a running writer: %v", err)
	}

	if time.Since(started) > topologyPrompt {
		t.Fatal("a request waited behind a running writer")
	}

	if release, ok := f.labs.tryLockProfileOperationMode(topologyOtherProfile, profileOperationMetadata); ok {
		release()
		t.Fatal("reader beside a running writer")
	}

	close(gated.release)

	if err := topologyResult(t, running); err != nil {
		t.Fatal(err)
	}

	if _, exists := f.labs.labs.get(f.lab.ProfileID); !exists {
		t.Fatal("a refused teardown removed its lab")
	}
}

type gatedCreateBackend struct {
	*fakeLifecycleBackend

	started chan struct{}
	release chan struct{}
}

func (b *gatedCreateBackend) Create(ctx context.Context) (string, error) {
	b.started <- struct{}{}
	<-b.release

	return b.fakeLifecycleBackend.Create(ctx)
}

func TestTopologyTeardownDoesNotPreemptRunningBuild(t *testing.T) {
	f, other := newTopologyFixture(t)
	gated := &gatedCreateBackend{fakeLifecycleBackend: f.backend, started: make(chan struct{}, 1), release: make(chan struct{})}
	f.labs.backend = gated
	ctx := context.Background()

	create := f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: topologyBuildProfile})
	running := startTopology(f.labs, ctx, ctx, create, f.verifier)

	select {
	case <-gated.started:
	case err := <-running:
		t.Fatalf("build ended before its kernel work: %v", err)
	case <-time.After(topologyPrompt):
		t.Fatal("build was not admitted")
	}

	started := time.Now()

	if _, err := f.labs.execute(ctx, existingLabRequest(OpDeleteLab, other), f.verifier); !errors.Is(err, errLabBusy) {
		t.Fatalf("teardown beside a running build: %v", err)
	}

	if time.Since(started) > topologyPrompt {
		t.Fatal("teardown waited behind a running build")
	}

	close(gated.release)

	if err := topologyResult(t, running); err != nil {
		t.Fatal(err)
	}

	if _, exists := f.labs.labs.get(other.ProfileID); !exists || f.backend.deleted != 0 {
		t.Fatal("the refused teardown removed its lab")
	}
}

// A request that cannot go ahead is refused before it waits or takes a ticket.
func TestTopologyOperationRefusesBeforeWaiting(t *testing.T) {
	f, other := newTopologyFixture(t)
	holdTopologyReader(t, f.labs, f.lab.ProfileID)

	tampered := f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: topologyBuildProfile})
	signedDelete := existingLabRequest(OpDeleteLab, other)
	signedDelete.Capability = tampered.Capability
	intent := *tampered.Intent
	intent.ProfileID = topologyOtherProfile
	tampered.Intent = &intent

	for _, tc := range []struct {
		name string
		req  Request
		want error
	}{
		{name: "signed teardown", req: signedDelete, want: errLabAuthorization},
		{name: "no lab", req: existingLabRequest(OpDeleteLab, LabInfo{ProfileID: topologyOtherProfile, Namespace: other.Namespace}), want: errLabNotFound},
		{name: "another namespace", req: existingLabRequest(OpDeleteLab, LabInfo{ProfileID: other.ProfileID, Namespace: f.lab.Namespace}), want: errLabOwnership},
		{name: "unsigned build", req: existingLabRequest(helperauth.OpCreateLab, LabInfo{ProfileID: topologyBuildProfile}), want: errLabAuthorization},
		{name: "capability for another intent", req: tampered, want: errLabAuthorization},
		{name: "lab exists", req: f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: other.ProfileID}), want: errLabExists},
		{name: "connect without a lab", req: f.connectRequestFor(LabInfo{ProfileID: topologyOtherProfile, Namespace: other.Namespace}), want: errLabNotFound},
		{name: "connect to another namespace", req: f.connectRequestFor(LabInfo{ProfileID: other.ProfileID, Namespace: f.lab.Namespace}), want: errLabOwnership},
	} {
		started := time.Now()

		if _, err := f.labs.execute(context.Background(), tc.req, f.verifier); !errors.Is(err, tc.want) {
			t.Fatalf("%s: %v, want %v", tc.name, err, tc.want)
		}

		if time.Since(started) > topologyPrompt || !topologyIdle(f.labs) {
			t.Fatalf("%s waited or kept a ticket", tc.name)
		}
	}
}

func TestTopologyBuildRefusedBeforeWaitingWithEverySlotHeld(t *testing.T) {
	f, other := newTopologyFixture(t)
	sealed := f.createLab(t, topologyBuildProfile)

	for _, lab := range []LabInfo{f.lab, other} {
		if _, err := f.execute(f.connectRequestFor(lab)); err != nil {
			t.Fatal(err)
		}
	}

	holdTopologyReader(t, f.labs, f.lab.ProfileID)

	create := f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: topologyOtherProfile})

	for name, req := range map[string]Request{
		"create":           create,
		"connect again":    f.connectRequestFor(other),
		"connect a sealed": f.connectRequestFor(sealed),
	} {
		started := time.Now()

		if _, err := f.labs.execute(context.Background(), req, f.verifier); !errors.Is(err, errTunnelSlotBusy) {
			t.Fatalf("%s with every slot held: %v", name, err)
		}

		if time.Since(started) > topologyPrompt || !topologyIdle(f.labs) {
			t.Fatalf("%s waited or kept a ticket", name)
		}
	}
}

func TestTopologyOperationCancellation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		cancelWait bool // the server's shutdown; otherwise the operation's own context ends
	}{
		{name: "server shutdown", cancelWait: true},
		{name: "operation context"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, other := newTopologyFixture(t)
			releaseReader := holdTopologyReader(t, f.labs, f.lab.ProfileID)

			admissionCtx, cancelAdmission := context.WithCancel(context.Background())
			defer cancelAdmission()

			ctx, cancelOperation := context.WithTimeout(context.Background(), lifecycleTimeout)
			defer cancelOperation()

			done := startTopology(f.labs, admissionCtx, ctx, existingLabRequest(OpDeleteLab, other), f.verifier)
			waitTopologyTicket(t, f.labs, done, anyTicket)

			if tc.cancelWait {
				cancelAdmission()
			} else {
				cancelOperation()
			}

			if err := topologyResult(t, done); !errors.Is(err, errLabUnavailable) {
				t.Fatalf("cancelled wait: %v", err)
			}

			if !topologyIdle(f.labs) {
				t.Fatal("cancelled wait kept its ticket")
			}

			guard, ok := f.labs.profileOps.tryAcquire(other.ProfileID)
			if !ok {
				t.Fatal("cancelled wait kept its profile guard")
			}

			guard.release()

			if _, exists := f.labs.labs.get(other.ProfileID); !exists || f.backend.deleted != 0 {
				t.Fatal("cancelled wait deleted its lab")
			}

			releaseReader()

			holdTopologyReader(t, f.labs, topologyOtherProfile)()
		})
	}
}

func TestTopologyOperationWaitIsBounded(t *testing.T) {
	build, teardown := topologyBuildWait, topologyTeardownWait
	topologyBuildWait, topologyTeardownWait = 100*time.Millisecond, 200*time.Millisecond

	t.Cleanup(func() { topologyBuildWait, topologyTeardownWait = build, teardown })

	f, other := newTopologyFixture(t)
	holdTopologyReader(t, f.labs, f.lab.ProfileID)

	ctx := context.Background()
	req := f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: topologyBuildProfile})

	for _, tc := range []struct {
		name string
		req  Request
		wait time.Duration
	}{
		{name: "build", req: req, wait: topologyBuildWait},
		{name: "teardown", req: existingLabRequest(OpDeleteLab, other), wait: topologyTeardownWait},
	} {
		started := time.Now()

		if _, err := f.labs.execute(ctx, tc.req, f.verifier); !errors.Is(err, errLabBusy) {
			t.Fatalf("%s past its wait: %v", tc.name, err)
		}

		if elapsed := time.Since(started); elapsed < tc.wait || elapsed > tc.wait+topologyPrompt {
			t.Fatalf("%s waited %v, want about %v", tc.name, elapsed, tc.wait)
		}

		if !topologyIdle(f.labs) {
			t.Fatalf("%s kept its ticket", tc.name)
		}
	}

	if f.backend.preflights != 2 || f.backend.deleted != 0 {
		t.Fatal("a refused operation reached the backend")
	}
}

// A waiting build gives up, busy, while its capability still covers the preflight. One admitted at once
// is never refused for its capability's time.
func TestTopologyBuildCapabilityRunsLow(t *testing.T) {
	f, _ := newTopologyFixture(t)
	releaseReader := holdTopologyReader(t, f.labs, f.lab.ProfileID)
	preflights := f.backend.preflights
	ctx := context.Background()

	// One to two seconds more than the reserve.
	issuedAt := time.Unix(time.Now().Unix()-int64((helperauth.MaxTTL-topologyCapabilityReserve)/time.Second)+2, 0)
	req := f.mintAt(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: topologyBuildProfile}, issuedAt)

	done := startTopology(f.labs, ctx, ctx, req, f.verifier)
	waitTopologyTicket(t, f.labs, done, anyTicket)

	if err := topologyResult(t, done); !errors.Is(err, errLabBusy) {
		t.Fatalf("capability running low while waiting: %v", err)
	}

	if f.backend.preflights != preflights || !topologyIdle(f.labs) {
		t.Fatal("the refused build reached its preflight or kept its ticket")
	}

	releaseReader()

	// Less than the reserve is left now, but nothing is in the way.
	if _, err := f.labs.execute(ctx, req, f.verifier); err != nil {
		t.Fatalf("an immediate admission refused for its capability's time: %v", err)
	}
}

func TestTopologyConnectWaitsForItsProfileGuard(t *testing.T) {
	f, other := newTopologyFixture(t)

	// l.mu stays free: only the profile's guard holds the connect back.
	guard, ok := f.labs.profileOps.tryAcquire(other.ProfileID)
	if !ok {
		t.Fatal("guard refused")
	}

	ctx := context.Background()
	connect := f.connectRequestFor(other)

	done := startTopology(f.labs, ctx, ctx, connect, f.verifier)
	waitTopologyTicket(t, f.labs, done, anyTicket)

	select {
	case err := <-done:
		t.Fatalf("connect beside its profile's guard: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	if f.tunnels.connects != 0 {
		t.Fatal("connect ran beside its profile's guard")
	}

	// A teardown of another profile replaces the waiting connect.
	if _, err := f.labs.execute(ctx, existingLabRequest(OpDeleteLab, f.lab), f.verifier); err != nil {
		t.Fatalf("teardown beside a waiting connect: %v", err)
	}

	if err := topologyResult(t, done); !errors.Is(err, errLabBusy) {
		t.Fatalf("replaced connect: %v", err)
	}

	guard.release()

	if lab, err := f.labs.execute(ctx, connect, f.verifier); err != nil || lab.State != LabTunnelConfigured {
		t.Fatalf("replaced connect lost its capability: %+v %v", lab, err)
	}
}

func TestTopologyOperationContainmentWins(t *testing.T) {
	t.Run("ownership", func(t *testing.T) {
		f, other := newTopologyFixture(t)
		releaseReader := holdTopologyReader(t, f.labs, f.lab.ProfileID)
		ctx := context.Background()

		done := startTopology(f.labs, ctx, ctx, existingLabRequest(OpDeleteLab, other), f.verifier)
		waitTopologyTicket(t, f.labs, done, anyTicket)

		// The reader contains, under its read lock.
		if err := f.labs.requestOwnershipContainmentLocked(); !errors.Is(err, errLabUncertain) {
			t.Fatal(err)
		}

		if err := topologyResult(t, done); !errors.Is(err, errLabUncertain) {
			t.Fatalf("waiting teardown under containment: %v", err)
		}

		if !topologyIdle(f.labs) || !f.labs.safety.hasPendingContainment() {
			t.Fatal("waiter kept its ticket, or finalized under the reader")
		}

		releaseReader()

		if f.labs.safety.hasPendingContainment() {
			t.Fatal("the last reader did not finalize")
		}

		for _, lab := range f.labs.labs.list() {
			if lab.State != LabFaulted {
				t.Fatalf("lab %s not faulted: %s", lab.ProfileID, lab.State)
			}
		}

		if f.backend.deleted != 0 {
			t.Fatal("a lab was deleted under containment")
		}

		missing := existingLabRequest(OpDeleteLab, LabInfo{ProfileID: topologyOtherProfile, Namespace: other.Namespace})
		create := f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: topologyBuildProfile})

		for _, req := range []Request{existingLabRequest(OpDeleteLab, other), missing, create} {
			if _, err := f.labs.execute(ctx, req, f.verifier); !errors.Is(err, errLabUncertain) {
				t.Fatalf("%s after containment: %v", req.Operation, err)
			}
		}
	})

	t.Run("blocked creation", func(t *testing.T) {
		f, other := newTopologyFixture(t)
		releaseReader := holdTopologyReader(t, f.labs, f.lab.ProfileID)
		ctx := context.Background()

		build := f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: topologyBuildProfile})
		done := startTopology(f.labs, ctx, ctx, build, f.verifier)
		waitTopologyTicket(t, f.labs, done, anyTicket)

		f.labs.blockNewAuthorizationLocked()

		if err := topologyResult(t, done); !errors.Is(err, errLabUncertain) {
			t.Fatalf("waiting build under a block: %v", err)
		}

		// The block outranks the build's own refusals, as before.
		existing := f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: other.ProfileID})
		if _, err := f.labs.execute(ctx, existing, f.verifier); !errors.Is(err, errLabUncertain) {
			t.Fatalf("create for a lab that exists, under a block: %v", err)
		}

		// A teardown still goes ahead.
		teardown := startTopology(f.labs, ctx, ctx, existingLabRequest(OpDeleteLab, other), f.verifier)
		waitTopologyTicket(t, f.labs, teardown, anyTicket)
		releaseReader()

		if err := topologyResult(t, teardown); err != nil {
			t.Fatalf("teardown under a block: %v", err)
		}
	})
}

func TestTopologyOperationShutdownWhileWaiting(t *testing.T) {
	f, other := newTopologyFixture(t)
	releaseReader := holdTopologyReader(t, f.labs, f.lab.ProfileID)
	ctx := context.Background()

	done := startTopology(f.labs, ctx, ctx, existingLabRequest(OpDeleteLab, other), f.verifier)
	waitTopologyTicket(t, f.labs, done, anyTicket)

	closed := make(chan error, 1)
	go func() { closed <- f.labs.Close() }()

	if err := topologyResult(t, done); !errors.Is(err, errLabUnavailable) {
		t.Fatalf("waiting writer at shutdown: %v", err)
	}

	select {
	case err := <-closed:
		t.Fatalf("shutdown did not wait for the reader: %v", err)
	default:
	}

	releaseReader()

	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(topologyPrompt):
		t.Fatal("shutdown did not finish")
	}

	if f.backend.deleted != 2 {
		t.Fatalf("shutdown deleted %d labs, want 2", f.backend.deleted)
	}
}

func TestTopologyOperationSingleSlotRefusesAtOnce(t *testing.T) {
	f := newTunnelFixture(t)
	other := f.createLab(t, tunnelTestProfile)
	holdTopologyReader(t, f.labs, f.lab.ProfileID)
	ctx := context.Background()

	create := f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: topologyBuildProfile})
	started := time.Now()

	for _, req := range []Request{existingLabRequest(OpDeleteLab, other), create} {
		if _, err := f.labs.execute(ctx, req, f.verifier); !errors.Is(err, errLabBusy) {
			t.Fatalf("%s beside a reader: %v", req.Operation, err)
		}

		if !topologyIdle(f.labs) {
			t.Fatal("a single-slot operation took a ticket")
		}
	}

	if time.Since(started) > time.Second {
		t.Fatal("a single-slot operation waited")
	}
}

func TestTopologyOperationLeavesForeignProfile(t *testing.T) {
	f, other := newTopologyFixture(t)
	ctx := context.Background()

	for _, lab := range []LabInfo{f.lab, other} {
		if _, err := f.execute(f.connectRequestFor(lab)); err != nil {
			t.Fatal(err)
		}
	}

	foreign := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	releaseReader := holdTopologyReader(t, f.labs, f.lab.ProfileID)

	done := startTopology(f.labs, ctx, ctx, existingLabRequest(OpDeleteLab, other), f.verifier)
	waitTopologyTicket(t, f.labs, done, anyTicket)
	releaseReader()

	if err := topologyResult(t, done); err != nil {
		t.Fatal(err)
	}

	if lab, exists := f.labs.labs.get(f.lab.ProfileID); !exists || lab.State != LabTunnelConfigured {
		t.Fatalf("foreign lab changed: %+v", lab)
	}

	if foreign == nil || f.labs.tunnelStates.lookupPublished(f.lab.ProfileID) != foreign {
		t.Fatal("foreign tunnel state changed")
	}

	if f.tunnels.cleanups != 1 || f.backend.deleted != 1 || f.labs.safety.creationBlocked() {
		t.Fatalf("cleanups %d, deletes %d: the teardown reached past its own profile", f.tunnels.cleanups, f.backend.deleted)
	}
}

func TestTopologyAdmissionHoldsOffSharedReads(t *testing.T) {
	f, _ := newMultiProbeFixture(t)
	ctx := context.Background()

	ticket, ok := f.labs.topology.begin(true)
	if !ok {
		t.Fatal("ticket refused")
	}

	if _, err := f.labs.readMultiProbePolicy(ctx, f.verifier, multiProbeTestRuntimeID); !errors.Is(err, errLabBusy) {
		t.Fatalf("policy read beside a waiting ticket: %v", err)
	}

	if _, _, err := f.labs.resolveTrafficWindowState(testLeaseReservation); !errors.Is(err, errLabBusy) {
		t.Fatalf("window routing beside a waiting ticket: %v", err)
	}

	if release, ok := f.labs.tryLockProfileOperation(topologyOtherProfile); ok {
		release()
		t.Fatal("an exclusive lock beside a waiting ticket")
	}

	f.labs.topology.end(ticket)

	if _, err := f.labs.readMultiProbePolicy(ctx, f.verifier, multiProbeTestRuntimeID); err != nil {
		t.Fatalf("policy read after the ticket: %v", err)
	}

	if _, _, err := f.labs.resolveTrafficWindowState(testLeaseReservation); errors.Is(err, errLabBusy) {
		t.Fatal("window routing still busy after the ticket")
	}
}

// Safety operations still take l.mu while a topology operation waits.
func TestTopologyAdmissionLeavesSafetyOperations(t *testing.T) {
	t.Run("finalization", func(t *testing.T) {
		f, _ := newTopologyFixture(t)

		ticket, ok := f.labs.topology.begin(false)
		if !ok {
			t.Fatal("ticket refused")
		}
		defer f.labs.topology.end(ticket)

		f.labs.mu.RLock()
		_ = f.labs.requestOwnershipContainmentLocked()
		f.labs.mu.RUnlock()

		f.labs.tryFinalizeOwnershipContainment()

		if f.labs.safety.hasPendingContainment() {
			t.Fatal("a waiting ticket held the finalization off")
		}
	})

	t.Run("divergence", func(t *testing.T) {
		f, other := newTopologyFixture(t)

		ticket, ok := f.labs.topology.begin(true)
		if !ok {
			t.Fatal("ticket refused")
		}
		defer f.labs.topology.end(ticket)

		f.labs.tunnelStates.setForTest(f.lab.ProfileID, &profileTunnelState{tunnelProfile: f.lab.ProfileID, namespace: f.lab.Namespace})
		f.labs.tunnelStates.setForTest(other.ProfileID, &profileTunnelState{tunnelProfile: other.ProfileID, namespace: f.lab.Namespace})

		if err := f.labs.containMonitorRegistryDivergence(context.Background()); !errors.Is(err, errLabUncertain) {
			t.Fatalf("divergence beside a waiting ticket: %v", err)
		}

		if f.labs.safety.hasPendingContainment() || !f.labs.safety.hasLostOwnership() {
			t.Fatal("divergence not contained and finalized")
		}
	})
}
