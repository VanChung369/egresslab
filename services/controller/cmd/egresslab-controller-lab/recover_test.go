package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func shortRecoveryTimings(t *testing.T) {
	t.Helper()

	poll, backoff, maxBackoff, gap, releaseGap := recoveryPoll, recoveryBackoff, recoveryMaxBackoff, recoveryProbeGap,
		recoveryReleaseGap
	recoveryPoll, recoveryBackoff, recoveryMaxBackoff, recoveryProbeGap, recoveryReleaseGap = 10*time.Millisecond,
		10*time.Millisecond, 20*time.Millisecond, time.Millisecond, 30*time.Millisecond

	t.Cleanup(func() {
		recoveryPoll, recoveryBackoff, recoveryMaxBackoff, recoveryProbeGap, recoveryReleaseGap = poll, backoff,
			maxBackoff, gap, releaseGap
	})
}

// newRecoveringEndpoint serves an endpoint with policy; the second poll after start faults its lab
// and runs then, in the supervisor's goroutine: what then records is read only after the endpoint
// ended or stopped.
func newRecoveringEndpoint(t *testing.T, policy recoveryPolicy, then func(rt *fakeRuntime)) (*endpointHarness, *runningEndpoint) {
	t.Helper()
	shortRecoveryTimings(t)

	e := newEndpointHarness(t)
	e.policy = policy

	start := e.rt.listCalls
	e.rt.onListLabs = func(call int) {
		if call == start+2 {
			e.rt.fault(e.profile.ID)

			if then != nil {
				then(e.rt)
			}
		}
	}

	return e, e.serve(t)
}

// heldReservations lists the holds; a running endpoint may hold the journal's lock for a moment.
func heldReservations(t *testing.T, h *harness) []control.EgressReservation {
	t.Helper()

	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		err := h.run("list-reservations")
		if err == nil {
			var listed reservationListResult
			if err := json.Unmarshal(h.out.Bytes(), &listed); err != nil {
				t.Fatal(err)
			}

			return listed.Reservations
		}

		if labruntime.ErrorCode(err) != codeReservationBusy || time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
}

func waitForNewHold(t *testing.T, h *harness, old string) control.EgressReservation {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for time.Now().Before(deadline) {
		if holds := heldReservations(t, h); len(holds) == 1 && holds[0].ID != old {
			return holds[0]
		}

		// Not faster: each read takes the journal's lock, which a release then finds busy.
		time.Sleep(50 * time.Millisecond)
	}

	t.Fatal("no new hold")

	return control.EgressReservation{}
}

// waitForNewHoldWhileServing fails with the endpoint's own error if it ends before a new hold appears.
func waitForNewHoldWhileServing(t *testing.T, h *harness, running *runningEndpoint) control.EgressReservation {
	t.Helper()

	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		select {
		case err := <-running.done:
			t.Fatalf("the endpoint ended before a new hold: %v", err)
		case <-time.After(50 * time.Millisecond):
		}

		if holds := heldReservations(t, h); len(holds) == 1 && holds[0].ID != running.ReservationID {
			return holds[0]
		}
	}

	t.Fatal("no new hold")

	return control.EgressReservation{}
}

func waitForEnd(t *testing.T, running *runningEndpoint) error {
	t.Helper()

	select {
	case err := <-running.done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the endpoint did not stop")
		return nil
	}
}

// reportOtherAddress makes rt's tunnels come back at another address, on top of the fixture's
// clock stamps.
func reportOtherAddress(rt *fakeRuntime) {
	stamp := rt.multiProbeEdit
	ip := netip.MustParseAddr("8.8.8.8")

	rt.multiProbeEdit = func(info *control.LabMultiProbeInfo) {
		stamp(info)
		info.IPv4 = ip

		for i := range info.Sources {
			info.Sources[i].IPv4 = ip
		}
	}
}

// connectReplaced connects until the replaced route is served; the hold is in the journal shortly
// before the endpoint swaps to it.
func connectReplaced(t *testing.T, running *runningEndpoint) byte {
	t.Helper()

	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if code := running.connect(t); code != 2 || time.Now().After(deadline) {
			return code
		}
	}
}

// A fault is replaced by a new hold at the same address, and the endpoint mints for the new hold.
func TestServeEndpointRecoversAFault(t *testing.T) {
	e, running := newRecoveringEndpoint(t, recoveryPolicy{enabled: true, sameIP: true, attempts: 3}, nil)

	hold := waitForNewHold(t, e.harness, running.ReservationID)

	if code := connectReplaced(t, running); code != 1 {
		t.Fatalf("CONNECT after the recovery answered %d", code)
	}

	if err := running.stop(); err != nil {
		t.Fatal(err)
	}

	streams := e.rt.streamCalls
	if hold.IPv4.String() != "8.8.4.4" || len(streams) == 0 ||
		streams[len(streams)-1].Claims.Intent.ReservationID != hold.ID ||
		!slices.Contains(e.rt.calls, "DeleteLab") || e.rt.labs[e.profile.ID] != labNS || e.rt.faulted[e.profile.ID] {
		t.Fatalf("incorrect recovery: hold %s, streams %d, calls %v", hold.ID, len(streams), e.rt.calls)
	}

	// A journal read by this test can make a release busy, and the recovery then asks again.
	revokes := e.rt.revokeCalls
	if len(revokes) == 0 || len(revokes) > recoveryReleases {
		t.Fatalf("unexpected release count: %d", len(revokes))
	}

	seenNonces := make(map[string]bool)

	for _, revoke := range revokes {
		if revoke.Claims.Intent.ReservationID != running.ReservationID {
			t.Fatal("recovery revoked an unrelated reservation")
		}

		nonce := revoke.Claims.Nonce
		if nonce == "" || seenNonces[nonce] {
			t.Fatal("release reused a capability nonce")
		}

		seenNonces[nonce] = true
	}
}

// While the route is replaced, every CONNECT is refused, from the fault on, while the old hold is
// still in the journal and after it is released; afterwards they are minted again.
func TestServeEndpointRefusesDuringRecovery(t *testing.T) {
	for _, step := range []string{control.LabRevokeEgressLeaseOp, "StageInfo"} {
		t.Run(step, func(t *testing.T) {
			reached, resume := make(chan struct{}), make(chan struct{})

			var once sync.Once

			e, running := newRecoveringEndpoint(t, recoveryPolicy{enabled: true, sameIP: true, attempts: 3}, func(rt *fakeRuntime) {
				rt.onRecord = func(op string) {
					if op == step {
						once.Do(func() {
							close(reached)
							<-resume
						})
					}
				}
			})

			select {
			case <-reached:
			case <-time.After(10 * time.Second):
				t.Fatal("the recovery did not reach " + step)
			}

			if code := running.connect(t); code != 2 {
				t.Fatalf("CONNECT during the recovery answered %d", code)
			}

			close(resume)
			waitForNewHold(t, e.harness, running.ReservationID)

			if code := connectReplaced(t, running); code != 1 {
				t.Fatalf("CONNECT after the recovery answered %d", code)
			}

			if err := running.stop(); err != nil {
				t.Fatal(err)
			}

			// The CONNECT after the recovery reached the transport, minted for the new hold.
			holds := heldReservations(t, e.harness)
			streams := e.rt.streamCalls

			if len(holds) != 1 || len(streams) == 0 || streams[len(streams)-1].Claims.Intent.ReservationID != holds[0].ID {
				t.Fatal("the CONNECT after the recovery did not use the new hold")
			}
		})
	}
}

// Under the same-address policy, a tunnel that comes back elsewhere makes no hold; after its attempts
// the endpoint stops and leaves no lab.
func TestServeEndpointRecoveryKeepsTheAddress(t *testing.T) {
	var candidates int

	e, running := newRecoveringEndpoint(t, recoveryPolicy{enabled: true, sameIP: true, attempts: 2}, func(rt *fakeRuntime) {
		candidates = len(rt.candidateCalls)
		reportOtherAddress(rt)
	})

	if err := waitForEnd(t, running); !errors.Is(err, errRecoveryExceeded) {
		t.Fatalf("endpoint ended with %v", err)
	}

	if holds := heldReservations(t, e.harness); len(holds) != 0 || len(e.rt.candidateCalls) != candidates ||
		len(e.rt.multiProbeCalls) < 2 || e.rt.labs[e.profile.ID] != "" {
		t.Fatalf("holds %d, candidates %d, lab %q", len(holds), len(e.rt.candidateCalls), e.rt.labs[e.profile.ID])
	}
}

// With any address approved, the new address is reserved.
func TestServeEndpointRecoveryAnyAddress(t *testing.T) {
	e, running := newRecoveringEndpoint(t, recoveryPolicy{enabled: true, attempts: 1}, func(rt *fakeRuntime) {
		reportOtherAddress(rt)
	})

	hold := waitForNewHold(t, e.harness, running.ReservationID)

	// The hold is in the journal before its lease is prepared: wait until the route serves.
	if code := connectReplaced(t, running); code != 1 {
		t.Fatalf("CONNECT after the recovery answered %d", code)
	}

	if err := running.stop(); err != nil {
		t.Fatal(err)
	}

	if hold.IPv4.String() != "8.8.8.8" {
		t.Fatalf("reserved %s", hold.IPv4)
	}
}

// A release that does not confirm the old generation's retirement stops the endpoint: nothing is
// rebuilt and the hold stays.
func TestServeEndpointRecoveryStopsOnFailedRelease(t *testing.T) {
	var created int

	e, running := newRecoveringEndpoint(t, recoveryPolicy{enabled: true, sameIP: true, attempts: 3}, func(rt *fakeRuntime) {
		created = len(rt.created)
		rt.revokeErr = labruntime.Errorf(labruntime.CodeStateUncertain, "revocation unconfirmed")
	})

	if err := waitForEnd(t, running); err == nil || !strings.Contains(err.Error(), "release of the faulted hold") {
		t.Fatalf("endpoint ended with %v", err)
	}

	if holds := heldReservations(t, e.harness); len(holds) != 1 || holds[0].ID != running.ReservationID ||
		len(e.rt.created) != created {
		t.Fatal("a failed release went on with the recovery")
	}
}

// Anything but a fault of the served lab stops the endpoint without touching the hold: a lab that is
// gone, another helper epoch, or a lab another way than faulted.
func TestServeEndpointStopsWithoutAFault(t *testing.T) {
	for _, tt := range []struct {
		mode   string
		change func(e *endpointHarness)
		want   string
	}{
		{mode: "lab gone", change: func(e *endpointHarness) { delete(e.rt.labs, e.profile.ID) }, want: "gone"},
		{mode: "other helper", change: func(e *endpointHarness) {
			e.rt.mu.Lock()
			e.rt.info.HelperID = epoch2
			e.rt.mu.Unlock()
		}, want: "recover-egress"},
		{mode: "disconnected", change: func(e *endpointHarness) { e.rt.retireTunnel(e.profile.ID) }, want: "sealed"},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			shortRecoveryTimings(t)

			e := newEndpointHarness(t)
			e.policy = recoveryPolicy{enabled: true, sameIP: true, attempts: 3}

			start := e.rt.listCalls
			e.rt.onListLabs = func(call int) {
				if call == start+1 {
					tt.change(e)
				}
			}

			running := e.serve(t)

			if err := waitForEnd(t, running); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("endpoint ended with %v", err)
			}

			if holds := heldReservations(t, e.harness); len(holds) != 1 || len(e.rt.revokeCalls) != 0 {
				t.Fatal("the endpoint released or lost the hold")
			}
		})
	}
}

// The recovery flags belong to serve-endpoint, the tuning ones need -recover, and both are checked.
func TestRecoveryFlags(t *testing.T) {
	h := newHarness(t)
	endpoint := "proxy_0123456789abcdef"

	for _, args := range [][]string{
		{"-approve", "-recover", "create-lab", h.profile.ID},
		{"-approve", "-recover=false", "create-lab", h.profile.ID},
		{"-approve", "-recover-ip", "any", "serve-endpoint", endpoint},
		{"-approve", "-recover", "-recover-ip", "nearby", "serve-endpoint", endpoint},
		{"-approve", "-recover", "-recover-attempts", "0", "serve-endpoint", endpoint},
		{"-approve", "-recover", "-recover-attempts", "21", "serve-endpoint", endpoint},
		{"-approve", "-recover-window", "24h", "serve-endpoint", endpoint},
		{"-approve", "-recover", "-recover-window", "59m", "serve-endpoint", endpoint},
		{"-approve", "-recover", "-recover-window", "169h", "serve-endpoint", endpoint},
		{"-approve", "-recover", "-recover-window", "0s", "serve-endpoint", endpoint},
	} {
		if err := h.run(args...); err == nil || !strings.Contains(err.Error(), "recover") {
			t.Errorf("%q: %v", args, err)
		}
	}
}

// A release that release-egress documents as "confirm with a new release" is asked again, a bounded
// number of times; any other refusal is not.
func TestServeEndpointRecoveryConfirmsTheRelease(t *testing.T) {
	for _, tt := range []struct {
		code    string
		failing int
		ok      bool
	}{
		{codeReservationReleaseUnconfirmed, 2, true},
		{codeReservationBusy, 1, true},
		{codeLeaseRevocationUnconfirmed, 3, true},
		{codeReservationReleaseUnconfirmed, recoveryReleases, false},
		{labruntime.CodeAuthorizationDenied, 1, false},
	} {
		t.Run(fmt.Sprintf("%s x%d", tt.code, tt.failing), func(t *testing.T) {
			saved := releaseHold
			t.Cleanup(func() { releaseHold = saved })

			calls := 0
			releaseHold = func(s *session, id string, recovering bool) (reservationReleaseCommandResult, error) {
				if calls++; calls <= tt.failing {
					return reservationReleaseCommandResult{}, labruntime.Errorf(tt.code, "simulated")
				}

				return saved(s, id, recovering)
			}

			e, running := newRecoveringEndpoint(t, recoveryPolicy{enabled: true, sameIP: true, attempts: 1}, nil)

			if !tt.ok {
				if err := waitForEnd(t, running); err == nil || !strings.Contains(err.Error(), tt.code) {
					t.Fatalf("endpoint ended with %v", err)
				}

				if want := map[bool]int{true: recoveryReleases, false: 1}[releaseAgain[tt.code]]; calls != want {
					t.Fatalf("release asked %d times, want %d", calls, want)
				}

				return
			}

			waitForNewHold(t, e.harness, running.ReservationID)

			// At least: the test's own reads of the journal can keep a real release busy too.
			if err := running.stop(); err != nil || calls < tt.failing+1 {
				t.Fatalf("release calls %d: %v", calls, err)
			}
		})
	}
}

// An unavailable underlay changed nothing on the helper: the attempt drops its lab, and the next one
// goes ahead.
func TestServeEndpointRecoveryRetriesAnUnavailableUnderlay(t *testing.T) {
	var created int

	calls := make(map[string]int)

	e, running := newRecoveringEndpoint(t, recoveryPolicy{enabled: true, sameIP: true, attempts: 2}, func(rt *fakeRuntime) {
		created = len(rt.created)
		rt.tunnelErr = labruntime.Errorf(labruntime.CodeUnderlayUnavailable, "no route to the endpoint")

		rt.onRecord = func(op string) {
			calls[op]++

			if op == "ConnectTunnel" && calls[op] == 2 {
				rt.tunnelErr = nil
			}
		}
	})

	waitForNewHoldWhileServing(t, e.harness, running)

	if err := running.stop(); err != nil {
		t.Fatal(err)
	}

	// The faulted lab, then the first attempt's.
	if calls["ConnectTunnel"] != 2 || calls["DeleteLab"] != 2 || len(e.rt.created) != created+2 ||
		e.rt.labs[e.profile.ID] != labNS {
		t.Fatalf("calls %v, creates %d", calls, len(e.rt.created)-created)
	}
}

// An uncertain outcome during an attempt stops the endpoint at once, whatever attempts are left, and
// leaves the lab for an operator.
func TestServeEndpointRecoveryStopsWhenUncertain(t *testing.T) {
	var created int

	e, running := newRecoveringEndpoint(t, recoveryPolicy{enabled: true, sameIP: true, attempts: 3}, func(rt *fakeRuntime) {
		created = len(rt.created)
		rt.multiProbeErr = labruntime.Errorf(labruntime.CodeStateUncertain, "tunnel state unknown")
	})

	if err := waitForEnd(t, running); labruntime.ErrorCode(err) != labruntime.CodeStateUncertain {
		t.Fatalf("endpoint ended with %v", err)
	}

	if len(e.rt.created) != created+1 || e.rt.labs[e.profile.ID] == "" {
		t.Fatalf("labs created %d, lab %q", len(e.rt.created)-created, e.rt.labs[e.profile.ID])
	}
}

// With no attempt left, a later fault stops the endpoint without releasing or deleting anything.
func TestServeEndpointRecoveryBudgetLeavesTheNextFault(t *testing.T) {
	shortRecoveryTimings(t)

	e := newEndpointHarness(t)
	e.policy = recoveryPolicy{enabled: true, sameIP: true, attempts: 1}

	start := e.rt.listCalls
	faults := 0
	e.rt.onListLabs = func(call int) {
		// The first fault early; the second once the first recovery's hold is prepared.
		if (call == start+2 && faults == 0) || (faults == 1 && len(e.rt.prepareCalls) == 2) {
			faults++
			e.rt.fault(e.profile.ID)
		}
	}

	running := e.serve(t)

	if err := waitForEnd(t, running); !errors.Is(err, errRecoveryExceeded) {
		t.Fatalf("endpoint ended with %v", err)
	}

	holds := heldReservations(t, e.harness)
	if faults != 2 || len(e.rt.revokeCalls) != 1 || len(holds) != 1 || holds[0].ID == running.ReservationID ||
		!e.rt.faulted[e.profile.ID] {
		t.Fatalf("faults %d, releases %d, holds %d", faults, len(e.rt.revokeCalls), len(holds))
	}
}

// A helper restart, or the endpoint deleted, during a recovery stops it before a new lab is made. (A
// restart before the release already fails the release, which needs the original epoch.)
func TestServeEndpointRecoveryNeedsTheSameHelperAndEndpoint(t *testing.T) {
	for _, tt := range []struct {
		mode   string
		change func(e *endpointHarness)
		want   string
	}{
		{mode: "helper restarted", change: func(e *endpointHarness) {
			e.rt.mu.Lock()
			e.rt.info.HelperID = epoch2
			e.rt.mu.Unlock()
		}, want: "helper changed"},
		{mode: "endpoint deleted", change: func(e *endpointHarness) {
			if err := e.store.DeleteEndpoint(e.endpoint.ID); err != nil {
				t.Error(err)
			}
		}, want: "endpoint"},
		// The listener keeps its protocol and port: a route stored with others is not recovered.
		{mode: "protocol changed", change: func(e *endpointHarness) {
			editStoredEndpoint(t, e.dir, `"protocol": "socks5"`, `"protocol": "http-connect"`)
		}, want: "endpoint or its runtime changed"},
		{mode: "port changed", change: func(e *endpointHarness) {
			editStoredEndpoint(t, e.dir, fmt.Sprintf(`"port": %d`, e.endpoint.Port), fmt.Sprintf(`"port": %d`, e.endpoint.Port+1))
		}, want: "endpoint or its runtime changed"},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			shortRecoveryTimings(t)

			e := newEndpointHarness(t)
			e.policy = recoveryPolicy{enabled: true, sameIP: true, attempts: 3}

			// All set before serving: the hooks run in the supervisor's goroutine.
			var created int

			start := e.rt.listCalls
			e.rt.onListLabs = func(call int) {
				if call == start+2 {
					created = len(e.rt.created)
					e.rt.fault(e.profile.ID)

					// After the release, while the faulted lab is deleted: before the new lab.
					e.rt.onRecord = func(op string) {
						if op == "DeleteLab" {
							tt.change(e)
						}
					}
				}
			}

			running := e.serve(t)

			if err := waitForEnd(t, running); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("endpoint ended with %v", err)
			}

			if len(e.rt.created) != created {
				t.Fatal("a lab was made after the change")
			}
		})
	}
}

// An endpoint changed after the preflight, while the new route is built, is caught when that route
// is read: the recovery stops before it serves.
func TestServeEndpointRecoveryRereadsTheEndpoint(t *testing.T) {
	shortRecoveryTimings(t)

	e := newEndpointHarness(t)
	e.policy = recoveryPolicy{enabled: true, sameIP: true, attempts: 3}

	start := e.rt.listCalls
	e.rt.onListLabs = func(call int) {
		if call == start+2 {
			e.rt.fault(e.profile.ID)

			// The new lab exists; its tunnel is being connected.
			e.rt.onRecord = func(op string) {
				if op == "ConnectTunnel" {
					editStoredEndpoint(t, e.dir, `"protocol": "socks5"`, `"protocol": "http-connect"`)
				}
			}
		}
	}

	running := e.serve(t)

	if err := waitForEnd(t, running); err == nil || !strings.Contains(err.Error(), "endpoint or its runtime changed") {
		t.Fatalf("endpoint ended with %v", err)
	}
}

// A helper restarted right after the attempt's preflight is refused by the next signed step: no lab
// is made on the new epoch, so no hold can be left there either.
func TestServeEndpointRecoveryRefusesAHelperRestartedAfterThePreflight(t *testing.T) {
	shortRecoveryTimings(t)

	e := newEndpointHarness(t)
	e.policy = recoveryPolicy{enabled: true, sameIP: true, attempts: 3}

	var created int
	var once sync.Once

	start := e.rt.listCalls
	e.rt.onListLabs = func(call int) {
		if call != start+2 {
			return
		}

		created = len(e.rt.created)
		e.rt.fault(e.profile.ID)

		e.rt.onRecord = func(op string) {
			if op != "DeleteLab" {
				return
			}

			// The next read is the preflight's; it still sees epoch1, and the helper restarts after it.
			e.rt.mu.Lock()
			e.rt.onHelperInfo = func(int) {
				once.Do(func() {
					e.rt.mu.Lock()
					e.rt.info.HelperID = epoch2
					e.rt.mu.Unlock()
				})
			}
			e.rt.mu.Unlock()
		}
	}

	running := e.serve(t)

	if err := waitForEnd(t, running); labruntime.ErrorCode(err) != labruntime.CodeRuntimeUntrusted ||
		!strings.Contains(err.Error(), "helper changed") {
		t.Fatalf("endpoint ended with %v", err)
	}

	if len(e.rt.created) != created {
		t.Fatal("a lab was made on the restarted helper")
	}
}

// One supervisor per profile: a second -recover process for it is refused before it serves; one
// without -recover still serves.
func TestServeEndpointOneSupervisorPerProfile(t *testing.T) {
	e := newEndpointHarness(t)

	owner, err := control.LockProfileRecovery(e.dir, e.profile.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()

	// Bounded: an endpoint that is not refused serves until its context ends.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	s := &session{d: e.deps(), dataDir: e.dir, ctx: ctx}
	if err := s.serveEndpoint(e.endpoint.ID, recoveryPolicy{enabled: true, sameIP: true, attempts: 1}); !errors.Is(err, control.ErrProfileSupervised) {
		t.Fatalf("second supervisor: %v", err)
	}

	if len(e.rt.streamCalls) != 0 {
		t.Fatal("the refused endpoint served")
	}

	running := e.serve(t)

	if err := running.stop(); err != nil {
		t.Fatalf("endpoint without -recover: %v", err)
	}
}

// Without a window every attempt counts for good; with one, only those within it.
func TestRecoveryBudget(t *testing.T) {
	at := time.Unix(1795500000, 0)

	lifetime := &recoveryBudget{limit: 2}
	lifetime.spend(at)
	lifetime.spend(at.Add(time.Hour))

	if !lifetime.exhausted(at.Add(30 * 24 * time.Hour)) {
		t.Fatal("a lifetime budget refilled")
	}

	windowed := &recoveryBudget{limit: 2, window: 24 * time.Hour}
	windowed.spend(at)
	windowed.spend(at.Add(time.Hour))

	switch {
	case !windowed.exhausted(at.Add(23 * time.Hour)):
		t.Fatal("two attempts within the window left room")
	case windowed.exhausted(at.Add(24 * time.Hour)):
		t.Fatal("an attempt older than the window still counted")
	case windowed.used(at.Add(25*time.Hour)) != 0:
		t.Fatalf("used %d after the window", windowed.used(at.Add(25*time.Hour)))
	}
}

// A lab a failed attempt left is not deleted once a hold for the profile exists: that lab may carry
// another process's reservation.
func TestRecoveryLeavesALabWithAHold(t *testing.T) {
	e := newEndpointHarness(t)

	authority, _, err := (&session{d: e.deps(), dataDir: e.dir}).openReservationAuthority()
	if err != nil {
		t.Fatal(err)
	}

	s := &session{d: e.deps(), dataDir: e.dir, provider: e.rt}

	err = s.dropLeftover(context.Background(), authority, e.profile.ID, labNS)

	var stop *recoveryStop
	if !errors.As(err, &stop) || !strings.Contains(err.Error(), "hold for the profile exists") || e.rt.labs[e.profile.ID] != labNS {
		t.Fatalf("leftover with a hold: %v", err)
	}
}

// Busy readings of the route are contention, not unreadable reads: five in a row leave a healthy
// route alone.
func TestServeEndpointSurvivesBusySnapshots(t *testing.T) {
	shortRecoveryTimings(t)

	e := newEndpointHarness(t)
	e.policy = recoveryPolicy{enabled: true, sameIP: true, attempts: 3}

	start := e.rt.listCalls
	resumed := make(chan struct{})

	e.rt.onListLabs = func(call int) {
		switch {
		case call <= start+5:
			e.rt.listErr = labruntime.Errorf(labruntime.CodeLabBusy, "another profile is probing")
		case call == start+6:
			e.rt.listErr = nil
			close(resumed)
		}
	}

	running := e.serve(t)

	select {
	case <-resumed:
	case err := <-running.done:
		t.Fatalf("endpoint stopped on contention: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("supervisor did not resume")
	}

	if err := running.stop(); err != nil {
		t.Fatal(err)
	}

	if len(e.rt.revokeCalls) != 0 {
		t.Fatal("healthy route was recovered")
	}

	if holds := heldReservations(t, e.harness); len(holds) != 1 || holds[0].ID != running.ReservationID {
		t.Fatal("healthy reservation changed")
	}
}

// A route that stays busy past recoveryReadBusyLimit stops the endpoint, releasing nothing.
func TestServeEndpointStopsOnLongBusySnapshots(t *testing.T) {
	shortRecoveryTimings(t)

	limit := recoveryReadBusyLimit
	recoveryReadBusyLimit = 500 * time.Millisecond
	t.Cleanup(func() { recoveryReadBusyLimit = limit })

	e := newEndpointHarness(t)
	e.policy = recoveryPolicy{enabled: true, sameIP: true, attempts: 3}

	start := e.rt.listCalls
	e.rt.onListLabs = func(call int) {
		if call > start {
			e.rt.listErr = labruntime.Errorf(labruntime.CodeLabBusy, "another profile is probing")
		}
	}

	running := e.serve(t)

	err := waitForEnd(t, running)
	if !errors.Is(err, errRecoverySnapshotBusy) || !strings.Contains(err.Error(), "remained busy") {
		t.Fatalf("endpoint ended with %v", err)
	}

	if e.rt.listCalls-start <= recoveryUnreadable || len(e.rt.revokeCalls) != 0 {
		t.Fatalf("busy reads %d, releases %d", e.rt.listCalls-start, len(e.rt.revokeCalls))
	}

	if holds := heldReservations(t, e.harness); len(holds) != 1 || holds[0].ID != running.ReservationID {
		t.Fatal("the reservation changed")
	}
}

// Contention during a recovery is waited out inside the one attempt the policy allows: each step
// answers busy first, the faulted lab's delete and the new lab's create twice. A busy journal at the
// reserve's commit (this test reads it) runs the whole reserve again, so probes and candidates vary.
func TestServeEndpointRecoveryWaitsOutContention(t *testing.T) {
	shortContentionTimings(t)

	// Two creates or two reserves under -race can outlast the short deadline; its test is elsewhere.
	recoveryBusyWait = 10 * time.Second

	var created int

	calls := make(map[string]int)
	busy := labruntime.Errorf(labruntime.CodeLabBusy, "another lab operation is in progress")

	e, running := newRecoveringEndpoint(t, recoveryPolicy{enabled: true, sameIP: true, attempts: 1}, func(rt *fakeRuntime) {
		created = len(rt.created)
		rt.deleteBusy = 2
		rt.createErr, rt.tunnelErr, rt.multiProbeErr, rt.candidateErr = busy, busy, busy, busy

		// Runs before each call answers: the error is cleared for the call that should succeed.
		rt.onRecord = func(op string) {
			calls[op]++

			switch {
			case op == "CreateLab" && calls[op] == 3:
				rt.createErr = nil
			case op == "ConnectTunnel" && calls[op] == 2:
				rt.tunnelErr = nil
			case op == control.LabMultiProbeV2Op && calls[op] == 2:
				rt.multiProbeErr = nil
			case op == control.LabReserveEgressCandidateOp && calls[op] == 2:
				rt.candidateErr = nil
			}
		}
	})

	waitForNewHoldWhileServing(t, e.harness, running)

	if err := running.stop(); err != nil {
		t.Fatal(err)
	}

	if calls["DeleteLab"] != 3 || len(e.rt.created) != created+3 || calls["ConnectTunnel"] != 2 ||
		calls[control.LabMultiProbeV2Op] < 3 || calls[control.LabReserveEgressCandidateOp] < 2 ||
		e.rt.labs[e.profile.ID] != labNS {
		t.Fatalf("calls %v, creates %d", calls, len(e.rt.created)-created)
	}
}

// A hold for the profile that appears while the helper answers busy keeps its lab: the authority is
// read again before every try.
func TestRecoveryLeftoverHoldBetweenRetries(t *testing.T) {
	shortContentionTimings(t)

	h := newHarness(t)
	h.now = time.Now
	h.mustRun("-approve", "init-reservations")

	rt := setupReservationLab(t, h, "Ubuntu-A", h.profile.ID)

	s := &session{d: h.deps(), dataDir: h.dir, provider: rt}

	authority, _, err := s.openReservationAuthority()
	if err != nil {
		t.Fatal(err)
	}

	rt.deleteBusy = 1
	reserved := false

	rt.onRecord = func(op string) {
		if op == "DeleteLab" && !reserved {
			reserved = true
			h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "reserve-egress", h.profile.ID, labNS)
		}
	}

	err = s.dropLeftover(context.Background(), authority, h.profile.ID, labNS)

	var stop *recoveryStop
	if !errors.As(err, &stop) || !strings.Contains(err.Error(), "hold for the profile exists") || !reserved ||
		rt.labs[h.profile.ID] != labNS {
		t.Fatalf("a lab with a new hold was deleted: %v", err)
	}

	deletes := 0
	for _, call := range rt.calls {
		if call == "DeleteLab" {
			deletes++
		}
	}

	if deletes != 1 {
		t.Fatalf("DeleteLab called %d times", deletes)
	}
}

// The busy limit counts one uninterrupted stretch: busy readings separated by a successful one never
// add up to it.
func TestServeEndpointBusyLimitRestartsAfterARead(t *testing.T) {
	shortRecoveryTimings(t)

	limit := recoveryReadBusyLimit
	recoveryReadBusyLimit = 200 * time.Millisecond
	t.Cleanup(func() { recoveryReadBusyLimit = limit })

	e := newEndpointHarness(t)
	e.policy = recoveryPolicy{enabled: true, sameIP: true, attempts: 3}

	start := e.rt.listCalls
	done := make(chan struct{})

	var firstBusy time.Time

	e.rt.onListLabs = func(call int) {
		n := call - start

		switch {
		case n <= 30 && n%3 != 0:
			e.rt.listErr = labruntime.Errorf(labruntime.CodeLabBusy, "another profile is probing")

			if firstBusy.IsZero() {
				firstBusy = time.Now()
			}
		case n <= 30:
			e.rt.listErr = nil
		case n == 31:
			e.rt.listErr = nil
			close(done)
		}
	}

	running := e.serve(t)

	select {
	case <-done:
	case err := <-running.done:
		t.Fatalf("separate busy stretches stopped the endpoint: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("supervisor did not resume")
	}

	if err := running.stop(); err != nil {
		t.Fatal(err)
	}

	if time.Since(firstBusy) < recoveryReadBusyLimit || len(e.rt.revokeCalls) != 0 {
		t.Fatal("the busy readings did not outlast the limit together")
	}
}

// A busy answer to the preparation comes after the durable commit: it is never retried, and the new
// hold and its lab are left for an operator.
func TestServeEndpointRecoveryNeverRetriesAPreparation(t *testing.T) {
	shortContentionTimings(t)
	recoveryBusyWait = 10 * time.Second

	var prepared int

	e, running := newRecoveringEndpoint(t, recoveryPolicy{enabled: true, sameIP: true, attempts: 3}, func(rt *fakeRuntime) {
		prepared = len(rt.prepareCalls)
		rt.prepareErr = labruntime.Errorf(labruntime.CodeLabBusy, "another lab operation is in progress")
	})

	if err := waitForEnd(t, running); labruntime.ErrorCode(err) != codeLeasePreparationUnconfirmed {
		t.Fatalf("endpoint ended with %v", err)
	}

	holds := heldReservations(t, e.harness)
	if len(e.rt.prepareCalls) != prepared+1 || len(holds) != 1 || holds[0].ID == running.ReservationID ||
		e.rt.labs[e.profile.ID] == "" {
		t.Fatalf("preparations %d, holds %d", len(e.rt.prepareCalls)-prepared, len(holds))
	}
}

// A recovery that stops on contention, spaced as in production, ends the endpoint with that error,
// not with a clean exit.
func TestServeEndpointReportsAContentionStop(t *testing.T) {
	shortContentionTimings(t)
	recoveryBusyWait, recoveryBusyGap = 600*time.Millisecond, 250*time.Millisecond

	_, running := newRecoveringEndpoint(t, recoveryPolicy{enabled: true, sameIP: true, attempts: 3}, func(rt *fakeRuntime) {
		rt.createErr = labruntime.Errorf(labruntime.CodeLabBusy, "the managed tunnel slot is held")
	})

	err := waitForEnd(t, running)
	if err == nil || labruntime.ErrorCode(err) != labruntime.CodeLabBusy || !strings.Contains(err.Error(), "remained busy") {
		t.Fatalf("endpoint ended with %v", err)
	}
}

// A recovery step that runs out of its operation's time ends the endpoint with that error: a context
// error is an interruption only when the endpoint itself was stopped.
func TestServeEndpointReportsAnOperationTimeout(t *testing.T) {
	shortContentionTimings(t)
	recoveryBusyWait = time.Minute

	timeout := recoveryOpTimeout
	recoveryOpTimeout = 200 * time.Millisecond
	t.Cleanup(func() { recoveryOpTimeout = timeout })

	_, running := newRecoveringEndpoint(t, recoveryPolicy{enabled: true, sameIP: true, attempts: 3}, func(rt *fakeRuntime) {
		rt.createErr = labruntime.Errorf(labruntime.CodeLabBusy, "the managed tunnel slot is held")
	})

	if err := waitForEnd(t, running); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("endpoint ended with %v", err)
	}
}

// After the last attempt the endpoint stops at once, not after a backoff that no attempt follows.
func TestServeEndpointStopsAfterTheLastAttempt(t *testing.T) {
	for _, window := range []time.Duration{0, time.Hour} {
		t.Run(fmt.Sprint("window ", window), func(t *testing.T) {
			started := time.Now()

			// Set in the supervisor's goroutine, before the recovery reads it.
			e, running := newRecoveringEndpoint(t, recoveryPolicy{enabled: true, sameIP: true, attempts: 1, window: window},
				func(rt *fakeRuntime) {
					reportOtherAddress(rt)
					recoveryBackoff = time.Minute
				})

			if err := waitForEnd(t, running); !errors.Is(err, errRecoveryExceeded) || time.Since(started) > 5*time.Second {
				t.Fatalf("endpoint ended with %v after %s", err, time.Since(started))
			}

			if holds := heldReservations(t, e.harness); len(holds) != 0 {
				t.Fatal("a hold was left")
			}
		})
	}
}

// With a window, an attempt that ages out during the backoff makes room for the next one: the endpoint
// waits for it instead of stopping.
func TestServeEndpointRecoveryWaitsForAnAttemptToAgeOut(t *testing.T) {
	e, running := newRecoveringEndpoint(t,
		recoveryPolicy{enabled: true, sameIP: true, attempts: 1, window: 300 * time.Millisecond},
		func(rt *fakeRuntime) {
			recoveryBackoff, recoveryMaxBackoff = 400*time.Millisecond, 400*time.Millisecond

			created := len(rt.created)
			stamp := rt.multiProbeEdit
			other := netip.MustParseAddr("8.8.8.8")

			// The first attempt's tunnel comes back elsewhere, the second at the same address.
			rt.multiProbeEdit = func(info *control.LabMultiProbeInfo) {
				stamp(info)

				if len(rt.created) == created+1 {
					info.IPv4 = other

					for i := range info.Sources {
						info.Sources[i].IPv4 = other
					}
				}
			}
		})

	waitForNewHoldWhileServing(t, e.harness, running)

	if err := running.stop(); err != nil {
		t.Fatal(err)
	}
}
