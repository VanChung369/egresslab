package helperipc

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

func TestProxyReleaseBarrierBinding(t *testing.T) {
	f, _, preparation := newPreparedLeaseFixture(t)
	intent := *revokeRequest(t, f, preparation).Intent

	var barriers proxyReleaseBarriers

	end := barriers.begin(intent)
	defer end()

	if !barriers.waiting(intent) {
		t.Fatal("missing barrier")
	}

	for _, mode := range []string{"profile", "namespace", "generation", "reservation", "authority"} {
		other := intent

		switch mode {
		case "profile":
			other.ProfileID = tunnelTestProfile
		case "namespace":
			other.Namespace = "egresslab-lab-ffffffffffffffff"
		case "generation":
			other.TunnelGeneration = ipcGenerationB
		case "reservation":
			other.ReservationID = isolationReservationB
		case "authority":
			other.AuthorityID = "authority_ffffffffffffffffffffffffffffffff"
		}

		if barriers.waiting(other) {
			t.Fatalf("the barrier covers another %s", mode)
		}
	}
}

func TestProxyReleaseBarrierReferenceCount(t *testing.T) {
	f, _, preparation := newPreparedLeaseFixture(t)
	intent := *revokeRequest(t, f, preparation).Intent

	var barriers proxyReleaseBarriers

	first := barriers.begin(intent)
	second := barriers.begin(intent)

	first()
	first()

	if !barriers.waiting(intent) {
		t.Fatal("the first release removed the second barrier")
	}

	second()

	if barriers.waiting(intent) || len(barriers.waiters) != 0 {
		t.Fatal("barrier leaked")
	}
}

func TestProxyReleaseBarrierConcurrent(t *testing.T) {
	f, _, preparation := newPreparedLeaseFixture(t)
	intent := *revokeRequest(t, f, preparation).Intent

	var barriers proxyReleaseBarriers
	var wg sync.WaitGroup

	anchor := barriers.begin(intent)
	defer anchor()

	for range 32 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for range 100 {
				end := barriers.begin(intent)

				if !barriers.waiting(intent) {
					t.Error("barrier disappeared")
				}

				end()
			}
		}()
	}

	wg.Wait()

	if !barriers.waiting(intent) {
		t.Fatal("anchor barrier lost")
	}

	anchor()

	if barriers.waiting(intent) || len(barriers.waiters) != 0 {
		t.Fatal("concurrent barrier leaked")
	}
}

func TestProxyReleaseBarrierQueueAdmission(t *testing.T) {
	f, _, preparation := newPreparedLeaseFixture(t)
	intent := *revokeRequest(t, f, preparation).Intent

	plane := newProxyPlane(context.Background(), intent.ProfileID, intent.ReservationID)
	plane.revocationIntent = intent
	t.Cleanup(plane.cancel)

	var barriers proxyReleaseBarriers

	end := barriers.begin(intent)
	defer end()

	r := &proxyRequest{ctx: context.Background(), result: make(chan proxyAdmission, 1)}

	if submitted, err := barriers.submit(plane, r); submitted || !errors.Is(err, errLabBusy) || !plane.idle() {
		t.Fatal("a request entered a blocked queue")
	}

	end()

	other := intent
	other.ReservationID = isolationReservationB

	endOther := barriers.begin(other)
	defer endOther()

	if submitted, err := barriers.submit(plane, r); err != nil || !submitted {
		t.Fatalf("another reservation's barrier blocked the queue: %v", err)
	}

	if !plane.withdraw(r) {
		t.Fatal("the request was not queued")
	}
}

func TestProxyReleaseBarrierOwnTrafficWindow(t *testing.T) {
	f, windows, _, lease := newTrafficWindowFixture(t)

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)

	intent, err := preparedRevocationIntent(state.preparedLease)
	if err != nil {
		t.Fatal(err)
	}

	end := f.labs.proxyReleases.begin(intent)
	defer end()

	run := func(context.Context) error { return nil }

	err = f.labs.WithPreparedTrafficWindow(context.Background(), lease.ReservationID, 1001, run)
	if !errors.Is(err, errLabBusy) || windows.opened != 0 || f.labs.labs.peek(f.lab.ProfileID).State != LabTunnelConfigured {
		t.Fatalf("a window opened, or the lab faulted, beside its waiting release: %v", err)
	}

	end()

	other := intent
	other.TunnelGeneration = ipcGenerationB

	endOther := f.labs.proxyReleases.begin(other)
	defer endOther()

	if err := f.labs.WithPreparedTrafficWindow(context.Background(), lease.ReservationID, 1001, run); err != nil ||
		windows.opened != 1 {
		t.Fatalf("another generation's barrier blocked the window: %v", err)
	}
}

func TestProxyReleaseBarrierUncheckedRelease(t *testing.T) {
	var l LabLifecycle

	l.mu.Lock()
	defer l.mu.Unlock()

	if unlock := l.lockPreemptingProxyStreams(context.Background(), helperauth.Intent{}, false); unlock != nil {
		t.Fatal("an unchecked release took the lock")
	}

	if len(l.proxyReleases.waiters) != 0 {
		t.Fatal("an unchecked release raised a barrier")
	}
}

func TestProxyReleaseBarrierShutdownWhileWaiting(t *testing.T) {
	f, backend, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	req := revokeRequest(t, f, preparation)
	done := make(chan error, 1)

	f.labs.mu.Lock()
	defer f.labs.mu.Unlock()

	go func() {
		_, err := runRevokeLease(f, req)
		done <- err
	}()

	for deadline := time.Now().Add(2 * time.Second); !f.labs.proxyReleases.waiting(*req.Intent); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the release never waited")
		}
	}

	f.labs.safety.beginShutdown()

	select {
	case err := <-done:
		if !errors.Is(err, errLabUnavailable) || backend.cleanups != 0 || f.labs.proxyReleases.waiting(*req.Intent) {
			t.Fatalf("a release waiting at shutdown: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("a waiting release did not stop at shutdown")
	}
}
