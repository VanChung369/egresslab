package helperipc

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// blockingMonitorBackend holds the probes of its blocked namespaces until finish.
type blockingMonitorBackend struct {
	*multiProfileTestBackend

	blocked      map[string]bool
	entered      chan string
	finish       chan struct{}
	ignoreCancel bool
	fault        error

	starts atomic.Int32

	probed         atomic.Bool
	generationRead func(namespace string, afterProbe bool)
}

func (b *blockingMonitorBackend) ProbeConfiguredMultiForGeneration(
	ctx context.Context,
	namespace, generation string,
) (MultiProbeObservation, error) {
	defer b.probed.Store(true)

	if b.blocked[namespace] {
		b.starts.Add(1)
		b.entered <- namespace

		select {
		case <-b.finish:
		case <-ctx.Done():
			if !b.ignoreCancel {
				return MultiProbeObservation{}, ctx.Err()
			}

			<-b.finish
		}

		if b.fault != nil {
			return MultiProbeObservation{}, b.fault
		}
	}

	return b.multiProfileTestBackend.ProbeConfiguredMultiForGeneration(ctx, namespace, generation)
}

func (b *blockingMonitorBackend) CurrentTunnelGeneration(namespace string) (string, error) {
	if b.generationRead != nil {
		b.generationRead(namespace, b.probed.Load())
	}

	return b.multiProfileTestBackend.CurrentTunnelGeneration(namespace)
}

type monitorTestResult struct {
	profileID string
	err       error
}

func makeMonitorDue(lease isolationLease) {
	lease.state.preparedLease.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)
}

func newConcurrentMonitorFixture(t *testing.T) (*tunnelFixture, *blockingMonitorBackend, isolationLease, isolationLease) {
	t.Helper()

	f, backend, a, b := newTwoAdmittedProfiles(t)

	gated := &blockingMonitorBackend{
		multiProfileTestBackend: backend,
		blocked:                 make(map[string]bool),
		entered:                 make(chan string, 8),
		finish:                  make(chan struct{}),
	}

	f.labs.generationProbes = gated

	makeMonitorDue(a)
	makeMonitorDue(b)

	return f, gated, a, b
}

func awaitMonitorStart(ctx context.Context, t *testing.T, gated *blockingMonitorBackend) string {
	t.Helper()

	select {
	case namespace := <-gated.entered:
		return namespace
	case <-ctx.Done():
		t.Fatal("a blocked check did not start")
		return ""
	}
}

func awaitMonitorResult(ctx context.Context, t *testing.T, results <-chan monitorTestResult) monitorTestResult {
	t.Helper()

	select {
	case result := <-results:
		return result
	case <-ctx.Done():
		t.Fatal("a check did not report")
		return monitorTestResult{}
	}
}

func TestConcurrentMonitorIndependentTicks(t *testing.T) {
	f, gated, a, b := newConcurrentMonitorFixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)

	var scheduler egressMonitorScheduler

	defer func() {
		cancel()
		scheduler.wait()
	}()

	gated.blocked[a.info.Namespace] = true
	gated.fault = errors.New("synthetic A probe failure")

	kb := gated.byNamespace[b.info.Namespace]
	beforeB := kb.calls

	results := make(chan monitorTestResult, 16)
	report := func(profileID string, err error) { results <- monitorTestResult{profileID, err} }

	dispatch := func() {
		t.Helper()

		if err := scheduler.dispatch(ctx, f.labs, report); err != nil {
			t.Fatal(err)
		}
	}

	waitB := func() {
		t.Helper()

		if result := awaitMonitorResult(ctx, t, results); result.profileID != b.info.ProfileID || result.err != nil {
			t.Fatalf("unexpected result: %+v", result)
		}
	}

	dispatch()
	awaitMonitorStart(ctx, t, gated)
	waitB()

	// Two more due checks of B while A's first is still running.
	for range 2 {
		release, ok := f.labs.tryLockProfileOperationMode(b.info.ProfileID, profileOperationLease)
		if !ok {
			t.Fatal("B remained busy")
		}

		makeMonitorDue(b)
		release()

		dispatch()
		waitB()
	}

	if gated.starts.Load() != 1 {
		t.Fatal("duplicate worker for A")
	}

	if kb.calls != beforeB+3 {
		t.Fatal("B did not renew independently")
	}

	close(gated.finish)

	if result := awaitMonitorResult(ctx, t, results); result.profileID != a.info.ProfileID ||
		!errors.Is(result.err, errLabFaulted) {
		t.Fatalf("incorrect A fault: %+v", result)
	}

	scheduler.wait()

	if b.state.preparedLease == nil || kb.cleanups != 0 || kb.generation != ipcGenerationB {
		t.Fatal("A fault affected B")
	}

	recordA := f.labs.candidateRetirementSnapshot(a.info.ReservationNonce)
	recordB := f.labs.candidateRetirementSnapshot(b.info.ReservationNonce)

	if recordA == nil || !recordA.retired || recordB == nil || recordB.retired {
		t.Fatal("incorrect retirement isolation")
	}
}

func TestConcurrentMonitorFaultIsolation(t *testing.T) {
	for _, bothFail := range []bool{false, true} {
		name := "A fails"
		if bothFail {
			name = "both fail"
		}

		t.Run(name, func(t *testing.T) {
			f, backend, a, b := newTwoAdmittedProfiles(t)

			makeMonitorDue(a)
			makeMonitorDue(b)

			ka := backend.byNamespace[a.info.Namespace]
			kb := backend.byNamespace[b.info.Namespace]

			ka.probeErr = errors.New("synthetic probe failure")
			if bothFail {
				kb.probeErr = errors.New("synthetic probe failure")
			}

			beforeB := kb.calls
			healthB := b.state.preparedLease.monitor

			err := f.labs.monitorPreparedOnce(context.Background())
			if !errors.Is(err, errLabFaulted) {
				t.Fatalf("A fault missing: %v", err)
			}

			if ka.cleanups != 1 || a.state.preparedLease != nil || kb.calls != beforeB+1 {
				t.Fatal("incorrect A fault")
			}

			recordB := f.labs.candidateRetirementSnapshot(b.info.ReservationNonce)

			if bothFail {
				if kb.cleanups != 1 || b.state.preparedLease != nil || recordB == nil || !recordB.retired {
					t.Fatal("concurrent faults were not both cleaned up")
				}

				return
			}

			if b.state.preparedLease == nil || !b.state.preparedLease.monitor.checkedAt.After(healthB.checkedAt) {
				t.Fatal("A fault prevented B renewal")
			}

			if kb.cleanups != 0 || recordB == nil || recordB.retired {
				t.Fatal("cleanup crossed profile boundary")
			}
		})
	}
}

func TestConcurrentMonitorBusyProfile(t *testing.T) {
	f, gated, a, b := newConcurrentMonitorFixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)

	var scheduler egressMonitorScheduler

	defer func() {
		cancel()
		scheduler.wait()
	}()

	ka, kb := gated.byNamespace[a.info.Namespace], gated.byNamespace[b.info.Namespace]
	beforeA, beforeB := ka.calls, kb.calls
	healthB := b.state.preparedLease.monitor

	results := make(chan monitorTestResult, 8)
	report := func(profileID string, err error) { results <- monitorTestResult{profileID, err} }

	guard, ok := f.labs.profileOps.tryAcquire(b.info.ProfileID)
	if !ok {
		t.Fatal("B's guard refused")
	}

	if err := scheduler.dispatch(ctx, f.labs, report); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if result := awaitMonitorResult(ctx, t, results); result.err != nil {
			t.Fatalf("unexpected result: %+v", result)
		}
	}

	busyHealth := b.state.preparedLease.monitor
	guard.release()

	if ka.calls != beforeA+1 || kb.calls != beforeB || busyHealth != healthB {
		t.Fatal("a busy profile was monitored, or blocked another")
	}

	if err := scheduler.dispatch(ctx, f.labs, report); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if result := awaitMonitorResult(ctx, t, results); result.err != nil {
			t.Fatalf("unexpected result: %+v", result)
		}
	}

	if ka.calls != beforeA+1 || kb.calls != beforeB+1 || !b.state.preparedLease.monitor.checkedAt.After(healthB.checkedAt) {
		t.Fatal("a skipped profile was not checked again")
	}
}

func TestConcurrentMonitorStaleWorker(t *testing.T) {
	f, gated, a, _ := newConcurrentMonitorFixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)

	var scheduler egressMonitorScheduler

	defer func() {
		cancel()
		scheduler.wait()
	}()

	p := a.state.preparedLease
	stale := &profileTunnelState{
		tunnelProfile:       a.state.tunnelProfile,
		namespace:           a.state.namespace,
		candidateGeneration: a.state.candidateGeneration,
		preparedLease:       p,
	}

	ka := gated.byNamespace[a.info.Namespace]
	before, health := ka.calls, p.monitor

	results := make(chan monitorTestResult, 8)
	scheduler.start(ctx, f.labs, stale, func(profileID string, err error) { results <- monitorTestResult{profileID, err} })

	if result := awaitMonitorResult(ctx, t, results); result.profileID != a.info.ProfileID || result.err != nil {
		t.Fatalf("unexpected result: %+v", result)
	}

	if ka.calls != before || ka.cleanups != 0 || p.monitor != health || a.state.preparedLease != p {
		t.Fatal("a stale worker changed the current attempt")
	}

	if err := f.labs.monitorPreparedOnce(ctx); err != nil || ka.calls != before+1 {
		t.Fatalf("the current attempt was not monitored: %v", err)
	}
}

func TestConcurrentMonitorContainment(t *testing.T) {
	f, gated, a, b := newConcurrentMonitorFixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)

	var scheduler egressMonitorScheduler

	defer func() {
		cancel()
		scheduler.wait()
	}()

	gated.blocked[a.info.Namespace] = true

	ka, kb := gated.byNamespace[a.info.Namespace], gated.byNamespace[b.info.Namespace]

	results := make(chan monitorTestResult, 8)
	report := func(profileID string, err error) { results <- monitorTestResult{profileID, err} }

	if err := scheduler.dispatch(ctx, f.labs, report); err != nil {
		t.Fatal(err)
	}

	awaitMonitorStart(ctx, t, gated)

	if result := awaitMonitorResult(ctx, t, results); result.profileID != b.info.ProfileID || result.err != nil {
		t.Fatalf("unexpected result: %+v", result)
	}

	release, ok := f.labs.tryLockProfileOperationMode(b.info.ProfileID, profileOperationLease)
	if !ok {
		t.Fatal("B remained busy")
	}

	makeMonitorDue(b)

	pA, pB := a.state.preparedLease, b.state.preparedLease
	healthA, healthB := pA.monitor, pB.monitor
	callsB := kb.calls

	if err := f.labs.requestOwnershipContainmentLocked(); !errors.Is(err, errLabUncertain) {
		t.Fatal(err)
	}

	release()

	if err := scheduler.dispatch(ctx, f.labs, report); err != nil {
		t.Fatal(err)
	}

	if result := awaitMonitorResult(ctx, t, results); result.profileID != b.info.ProfileID || result.err != nil {
		t.Fatalf("unexpected result: %+v", result)
	}

	close(gated.finish)

	if result := awaitMonitorResult(ctx, t, results); result.profileID != a.info.ProfileID ||
		!errors.Is(result.err, errLabUncertain) {
		t.Fatalf("incorrect A result: %+v", result)
	}

	scheduler.wait()

	if pA.monitor != healthA || pB.monitor != healthB || kb.calls != callsB {
		t.Fatal("a check renewed under containment")
	}

	if f.labs.safety.hasPendingContainment() || a.state.preparedLease != nil || b.state.preparedLease != nil ||
		ka.cleanups != 0 || kb.cleanups != 0 {
		t.Fatal("invalid containment finalization")
	}

	callsA := ka.calls

	if err := scheduler.dispatch(ctx, f.labs, report); err != nil {
		t.Fatal(err)
	}

	scheduler.wait()

	if ka.calls != callsA || kb.calls != callsB || gated.starts.Load() != 1 {
		t.Fatal("a check probed after containment")
	}
}

func TestConcurrentMonitorShutdownWaits(t *testing.T) {
	for _, mode := range []string{"context canceled", "ticks closed"} {
		t.Run(mode, func(t *testing.T) {
			f, gated, a, _ := newConcurrentMonitorFixture(t)

			gated.blocked[a.info.Namespace] = true
			gated.ignoreCancel = true

			ka := gated.byNamespace[a.info.Namespace]

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			ticks := make(chan time.Time)
			done := make(chan struct{})

			go func() {
				defer close(done)
				f.labs.runEgressMonitor(ctx, ticks)
			}()

			ticks <- time.Now()

			waitCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()

			awaitMonitorStart(waitCtx, t, gated)

			if mode == "ticks closed" {
				close(ticks)
			} else {
				cancel()
			}

			select {
			case <-done:
				t.Fatal("the monitor returned before its worker ended")
			case <-time.After(100 * time.Millisecond):
			}

			close(gated.finish)

			select {
			case <-done:
			case <-waitCtx.Done():
				t.Fatal("the monitor did not return")
			}

			// A cancelled probe faults its tunnel; the cleanup is done by the time the monitor returns.
			if ka.cleanups != 1 || a.state.preparedLease != nil {
				t.Fatal("the monitor returned before its worker's cleanup")
			}
		})
	}
}

func TestConcurrentMonitorCapacity(t *testing.T) {
	f, gated, a, b := newConcurrentMonitorFixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)

	var scheduler egressMonitorScheduler

	defer func() {
		cancel()
		scheduler.wait()
	}()

	gated.blocked[a.info.Namespace] = true
	gated.blocked[b.info.Namespace] = true

	results := make(chan monitorTestResult, 8)
	report := func(profileID string, err error) { results <- monitorTestResult{profileID, err} }

	if err := scheduler.dispatch(ctx, f.labs, report); err != nil {
		t.Fatal(err)
	}

	awaitMonitorStart(ctx, t, gated)
	awaitMonitorStart(ctx, t, gated)

	extra := &profileTunnelState{tunnelProfile: "profile_cccccccccccccccc", namespace: "egresslab-lab-cccccccccccccccc"}
	scheduler.start(ctx, f.labs, extra, report)

	if err := scheduler.dispatch(ctx, f.labs, report); err != nil {
		t.Fatal(err)
	}

	close(gated.finish)

	seen := make(map[string]bool)

	for range 2 {
		result := awaitMonitorResult(ctx, t, results)
		if result.err != nil || seen[result.profileID] {
			t.Fatalf("unexpected result: %+v", result)
		}

		seen[result.profileID] = true
	}

	scheduler.wait()

	if len(results) != 0 || gated.starts.Load() != 2 || !seen[a.info.ProfileID] || !seen[b.info.ProfileID] {
		t.Fatal("more checks ran than the tunnel capacity")
	}
}

// A context ended after a clean probe renews nothing and schedules nothing: the commit refuses it.
func TestConcurrentMonitorNoRenewalAfterCancel(t *testing.T) {
	for _, unanswered := range []bool{false, true} {
		name := "renewal"
		if unanswered {
			name = "unanswered"
		}

		t.Run(name, func(t *testing.T) {
			f, gated, a, _ := newConcurrentMonitorFixture(t)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			ka := gated.byNamespace[a.info.Namespace]
			if unanswered {
				ka.probeErr = ErrProbeSourceUnavailable
			}

			canceled := false
			gated.generationRead = func(namespace string, afterProbe bool) {
				if namespace == a.info.Namespace && afterProbe {
					canceled = true
					cancel()
				}
			}

			p := a.state.preparedLease
			health := p.monitor

			renewed, err := f.labs.monitorProfilePreparedOnce(ctx, a.state)
			if !canceled || renewed != nil || !errors.Is(err, context.Canceled) {
				t.Fatalf("unexpected check result: %v", err)
			}

			if p.monitor != health || a.state.preparedLease != p || ka.cleanups != 0 {
				t.Fatal("a cancelled check renewed or scheduled the health")
			}
		})
	}
}
