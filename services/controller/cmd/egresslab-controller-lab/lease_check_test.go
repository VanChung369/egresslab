//go:build windows || linux || darwin

package main

import (
	"bytes"
	"context"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

var recovering = recoveryPolicy{enabled: true, sameIP: true, attempts: 3}

func (e *endpointHarness) serveEndpointWith(policy recoveryPolicy) func(*session) error {
	return func(s *session) error { return s.serveEndpoint(e.endpoint.ID, policy) }
}

// startRefused holds the port, so a start that reached the listener fails there instead.
func (e *endpointHarness) startRefused(t *testing.T, port int, serve func(*session) error) error {
	t.Helper()

	held, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	var out bytes.Buffer

	d := e.deps()
	d.stdout = &out

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err = serve(&session{d: d, dataDir: e.dir, ctx: ctx})
	if err == nil || out.Len() != 0 {
		t.Fatalf("the start was not refused: %v %q", err, out.String())
	}

	return err
}

func (e *endpointHarness) reserveAgain(t *testing.T, change func(*endpointHarness)) error {
	t.Helper()

	holds := heldReservations(t, e.harness)
	if len(holds) != 1 {
		t.Fatalf("%d holds", len(holds))
	}

	e.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "release-egress", holds[0].ID)
	e.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "connect-tunnel", e.profile.ID, labNS, cliTestStage)

	change(e)

	return e.run("-approve", "-wsl-distro", "Ubuntu-A", "reserve-egress", e.profile.ID, labNS)
}

func TestServeEndpointRefusesAnUnpreparedHold(t *testing.T) {
	shortContentionTimings(t)
	recoveryBusyWait = 10 * time.Second

	e, running := newRecoveringEndpoint(t, recovering, func(rt *fakeRuntime) {
		rt.prepareErr = labruntime.Errorf(labruntime.CodeLabBusy, "another lab operation is in progress")
	})

	if err := waitForEnd(t, running); labruntime.ErrorCode(err) != codeLeasePreparationUnconfirmed {
		t.Fatalf("endpoint ended with %v", err)
	}

	holds := heldReservations(t, e.harness)
	if len(holds) != 1 || holds[0].ID == running.ReservationID {
		t.Fatalf("%d holds", len(holds))
	}

	calls, revokes := e.rt.leaseCalls, len(e.rt.revokeCalls)

	for _, policy := range []recoveryPolicy{{}, recovering} {
		err := e.startRefused(t, e.endpoint.Port, e.serveEndpointWith(policy))
		if labruntime.ErrorCode(err) != codeLeasePreparationUnconfirmed || !strings.Contains(err.Error(), holds[0].ID) {
			t.Fatalf("recover %t: %v", policy.enabled, err)
		}
	}

	if after := heldReservations(t, e.harness); len(after) != 1 || after[0].ID != holds[0].ID ||
		len(e.rt.revokeCalls) != revokes || e.rt.leaseCalls != calls+2 {
		t.Fatal("a refused start retried, released or lost the hold")
	}
}

func TestServeEndpointServesALostReceipt(t *testing.T) {
	for _, tt := range []struct {
		name string
		lose func(*endpointHarness)
		code string
	}{
		{"helper response", func(e *endpointHarness) { e.rt.losePrepareReceipt = true }, codeLeasePreparationUnconfirmed},
		{"printed receipt", func(e *endpointHarness) { e.stdout = failingWriter{} }, labruntime.CodeStateUncertain},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEndpointHarness(t)

			if err := e.reserveAgain(t, tt.lose); labruntime.ErrorCode(err) != tt.code {
				t.Fatalf("reserve: %v", err)
			}

			e.stdout, e.rt.losePrepareReceipt = nil, false

			holds := heldReservations(t, e.harness)
			running := e.serve(t)

			if len(holds) != 1 || running.ReservationID != holds[0].ID {
				t.Fatal("the endpoint serves another hold")
			}

			if code := running.connect(t); code != 1 {
				t.Fatalf("CONNECT answered %d", code)
			}

			if err := running.stop(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestServeEndpointRequiresTheHoldsLease(t *testing.T) {
	e := newEndpointHarness(t)

	for name, edit := range map[string]func(*control.LabLeaseInfo){
		"not prepared":        func(l *control.LabLeaseInfo) { l.Prepared = false },
		"another reservation": func(l *control.LabLeaseInfo) { l.ReservationID = "reservation_ffffffffffffffffffffffffffffffff" },
		"another authority":   func(l *control.LabLeaseInfo) { l.AuthorityID = "authority_ffffffffffffffffffffffffffffffff" },
		"another namespace":   func(l *control.LabLeaseInfo) { l.Namespace = "egresslab-lab-ffffffffffffffff" },
		"another profile":     func(l *control.LabLeaseInfo) { l.ProfileID = "profile_ffffffffffffffff" },
	} {
		e.rt.leaseEdit = edit

		err := e.startRefused(t, e.endpoint.Port, e.serveEndpointWith(recoveryPolicy{}))
		if labruntime.ErrorCode(err) != codeLeasePreparationUnconfirmed {
			t.Errorf("%s: %v", name, err)
		}
	}

	e.rt.leaseEdit = func(l *control.LabLeaseInfo) { l.Healthy = false }

	running := e.serve(t)
	if err := running.stop(); err != nil {
		t.Fatal(err)
	}
}

func TestServeEndpointLeaseCheckRetriesOnlyBusy(t *testing.T) {
	shortContentionTimings(t)

	e := newEndpointHarness(t)
	e.rt.leaseBusy = 3

	running := e.serve(t)
	if err := running.stop(); err != nil {
		t.Fatal(err)
	}

	if e.rt.leaseCalls != 4 {
		t.Fatalf("%d lease reads", e.rt.leaseCalls)
	}

	e.rt.leaseBusy, e.rt.leaseCalls = 1<<20, 0
	started := time.Now()

	err := e.startRefused(t, e.endpoint.Port, e.serveEndpointWith(recovering))
	if labruntime.ErrorCode(err) != labruntime.CodeLabBusy || e.rt.leaseCalls < 2 || time.Since(started) < recoveryBusyWait {
		t.Fatalf("busy for %s, %d reads: %v", time.Since(started), e.rt.leaseCalls, err)
	}

	e.rt.leaseBusy = 0

	for _, code := range []string{labruntime.CodeStateUncertain, labruntime.CodeRuntimeUnavailable, labruntime.CodeLabNotFound,
		labruntime.CodeOwnershipMismatch, labruntime.CodeInternal} {
		e.rt.leaseErr, e.rt.leaseCalls = labruntime.Errorf(code, "synthetic refusal"), 0

		err := e.startRefused(t, e.endpoint.Port, e.serveEndpointWith(recovering))
		if labruntime.ErrorCode(err) != code || e.rt.leaseCalls != 1 {
			t.Errorf("%s: %d reads, %v", code, e.rt.leaseCalls, err)
		}
	}
}

func TestServeEndpointStartsOnAFaultedLabOnlyToRecover(t *testing.T) {
	shortRecoveryTimings(t)

	e := newEndpointHarness(t)
	e.rt.fault(e.profile.ID)

	err := e.startRefused(t, e.endpoint.Port, e.serveEndpointWith(recoveryPolicy{}))
	if labruntime.ErrorCode(err) != labruntime.CodeLabFaulted {
		t.Fatalf("faulted lab without -recover: %v", err)
	}

	e.policy = recovering
	running := e.serve(t)

	waitForNewHoldWhileServing(t, e.harness, running)

	if code := connectReplaced(t, running); code != 1 {
		t.Fatalf("CONNECT after the recovery answered %d", code)
	}

	if err := running.stop(); err != nil {
		t.Fatal(err)
	}
}

func TestServeEndpointRefusesARuntimeWithoutLeaseInfo(t *testing.T) {
	e := newEndpointHarness(t)

	for name, answer := range map[string]error{
		"helperctl": labruntime.Errorf(labruntime.CodeInvalidRequest,
			"usage: egresslab-helperctl ping|helper-info|recover-scan|list-labs|multi-probe-policy"),
		"helper": labruntime.Errorf(labruntime.CodeOperationDisabled, "operation not enabled"),
	} {
		e.rt.leaseErr = answer

		for _, policy := range []recoveryPolicy{{}, recovering} {
			err := e.startRefused(t, e.endpoint.Port, e.serveEndpointWith(policy))
			if labruntime.ErrorCode(err) != labruntime.CodeOperationDisabled ||
				!strings.Contains(err.Error(), "the runtime's helper does not report leases; install the runtime from this build") {
				t.Errorf("%s, recover %t: %v", name, policy.enabled, err)
			}
		}
	}
}

func TestServeSocksRefusesAnUnpreparedHold(t *testing.T) {
	e := newEndpointHarness(t)

	err := e.reserveAgain(t, func(e *endpointHarness) {
		e.rt.prepareErr = labruntime.Errorf(labruntime.CodeEvidenceUnavailable, "candidate expired")
	})
	if labruntime.ErrorCode(err) != codeLeasePreparationUnconfirmed {
		t.Fatalf("reserve: %v", err)
	}

	holds := heldReservations(t, e.harness)
	port := freeLoopbackPort(t)

	serveSocks := func(s *session) error {
		s.provider = e.rt
		return s.serveSocks(holds[0].ID, strconv.Itoa(port))
	}

	if err := e.startRefused(t, port, serveSocks); labruntime.ErrorCode(err) != codeLeasePreparationUnconfirmed ||
		!strings.Contains(err.Error(), holds[0].ID) {
		t.Fatalf("unprepared hold: %v", err)
	}

	e.rt.fault(e.profile.ID)

	if err := e.startRefused(t, port, serveSocks); labruntime.ErrorCode(err) != labruntime.CodeLabFaulted {
		t.Fatalf("faulted lab: %v", err)
	}

	e.rt.leaseErr = labruntime.Errorf(labruntime.CodeOperationDisabled, "operation not enabled")

	if err := e.startRefused(t, port, serveSocks); labruntime.ErrorCode(err) != labruntime.CodeOperationDisabled {
		t.Fatalf("earlier helper: %v", err)
	}
}

func TestServeSocksChecksTheHelperBeforeTheLease(t *testing.T) {
	e := newEndpointHarness(t)
	holds := heldReservations(t, e.harness)
	port := freeLoopbackPort(t)

	serveSocks := func(s *session) error {
		s.provider = e.rt
		return s.serveSocks(holds[0].ID, strconv.Itoa(port))
	}

	leaseCalls := e.rt.leaseCalls

	e.rt.info.HelperID = epoch2

	if err := e.startRefused(t, port, serveSocks); labruntime.ErrorCode(err) != labruntime.CodeRuntimeUntrusted ||
		e.rt.leaseCalls != leaseCalls {
		t.Fatalf("another helper: %v, %d lease reads", err, e.rt.leaseCalls-leaseCalls)
	}

	e.rt.info.HelperID = epoch1
	if _, err := control.UpdateRuntimeState(e.dir, func(state *control.RuntimeState) error {
		return state.Untrust(runtimeA)
	}); err != nil {
		t.Fatal(err)
	}
	helperCalls := e.rt.helperInfoCalls

	if err := e.startRefused(t, port, serveSocks); labruntime.ErrorCode(err) != labruntime.CodeRuntimeUntrusted ||
		e.rt.leaseCalls != leaseCalls || e.rt.helperInfoCalls != helperCalls {
		t.Fatalf("untrusted runtime: %v, %d lease reads, %d helper reads", err, e.rt.leaseCalls-leaseCalls,
			e.rt.helperInfoCalls-helperCalls)
	}
}
