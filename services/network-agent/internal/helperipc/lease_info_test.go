package helperipc

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

func leaseInfoIntent(lab LabInfo) helperauth.Intent {
	return helperauth.Intent{Operation: OpLeaseInfo, ProfileID: lab.ProfileID, Namespace: lab.Namespace}
}

func readLeaseInfoOf(t *testing.T, f *tunnelFixture, lab LabInfo) LeaseInfo {
	t.Helper()

	intent := leaseInfoIntent(lab)

	info, err := f.labs.readLeaseInfo(context.Background(), &intent)
	if err != nil {
		t.Fatal(err)
	}

	return info
}

func TestReadLeaseInfo(t *testing.T) {
	sealed := newTunnelFixture(t)
	if info := readLeaseInfoOf(t, sealed, sealed.lab); info != (LeaseInfo{ProfileID: sealed.lab.ProfileID,
		Namespace: sealed.lab.Namespace}) || sealed.labs.labs.peek(sealed.lab.ProfileID).State != LabSealed {
		t.Fatalf("sealed lab: %+v", info)
	}

	f, backend, req := newPreparedLeaseFixture(t)

	if info := readLeaseInfoOf(t, f, f.lab); info != (LeaseInfo{ProfileID: f.lab.ProfileID, Namespace: f.lab.Namespace}) {
		t.Fatalf("tunnel without a lease: %+v", info)
	}

	prepared, err := runPrepareLease(f, req)
	if err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.current()
	lease := state.preparedLease
	calls, verifies := backend.calls, backend.verifies

	info := readLeaseInfoOf(t, f, f.lab)
	if info != (LeaseInfo{ProfileID: f.lab.ProfileID, Namespace: f.lab.Namespace, Prepared: true,
		AuthorityID: prepared.AuthorityID, ReservationID: prepared.ReservationID, Healthy: true}) {
		t.Fatalf("prepared lease: %+v", info)
	}

	lease.monitor.expiresAt = time.Now().Add(-time.Second)

	if info := readLeaseInfoOf(t, f, f.lab); !info.Prepared || info.Healthy || info.ReservationID != testLeaseReservation ||
		info.AuthorityID != testLeaseAuthority {
		t.Fatalf("expired health: %+v", info)
	}

	if state.preparedLease != lease || state.candidateGenerationContradicted || backend.calls != calls ||
		backend.verifies != verifies || f.labs.labs.peek(f.lab.ProfileID).State != LabTunnelConfigured ||
		!f.labs.safety.allowsAuthorization() {
		t.Fatal("a lease read changed the helper")
	}
}

func TestReadLeaseInfoRefusals(t *testing.T) {
	f, backend, req := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, req); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	intent := leaseInfoIntent(f.lab)
	state := f.labs.tunnelStates.current()
	lease := state.preparedLease
	generation := lease.info.TunnelGeneration
	calls := backend.calls

	cancelled, cancel := context.WithCancel(ctx)
	cancel()

	waited := func() context.Context {
		waiting, stop := context.WithTimeout(ctx, 60*time.Millisecond)
		t.Cleanup(stop)

		return waiting
	}

	setState := func(s string) func() {
		return func() {
			lab := f.labs.labs.peek(f.lab.ProfileID)
			lab.State = s
			f.labs.labs.set(f.lab.ProfileID, lab)
		}
	}

	var guard *profileOperationGuard

	edit := func(change func(*profileTunnelState, *PreparedLeaseInfo)) func() {
		return func() { change(state, &lease.info) }
	}

	withIntent := func(change func(*helperauth.Intent)) helperauth.Intent {
		edited := intent
		change(&edited)

		return edited
	}

	for name, tt := range map[string]struct {
		setup, undo func()
		intent      helperauth.Intent
		cancelled   bool
		waits       bool
		nilLabs     bool
		code        string
	}{
		"profile busy": {setup: func() { guard, _ = f.labs.profileOps.tryAcquire(f.lab.ProfileID) },
			undo: func() { guard.release() }, waits: true, code: CodeLabBusy},
		"lifecycle busy": {setup: func() { f.labs.mu.Lock() }, undo: func() { f.labs.mu.Unlock() }, waits: true,
			code: CodeLabBusy},
		"closed": {setup: func() { f.labs.safety.setClosedForTest(true) }, undo: func() { f.labs.safety.setClosedForTest(false) },
			code: CodeRuntimeUnavailable},
		"cancelled":    {cancelled: true, code: CodeRuntimeUnavailable},
		"no lifecycle": {nilLabs: true, code: CodeRuntimeUnavailable},
		"kernel uncertain": {setup: func() { f.labs.safety.blockNewCreation() }, undo: func() { f.labs.safety.setBlockedForTest(false) },
			code: CodeStateUncertain},
		"faulted lab": {setup: setState(LabFaulted), undo: setState(LabTunnelConfigured), code: CodeLabFaulted},
		"no tunnel state": {setup: func() { f.labs.tunnelStates.dropForTest(f.lab.ProfileID) },
			undo: func() { f.labs.tunnelStates.setForTest(f.lab.ProfileID, state) }, code: CodeStateUncertain},
		"tunnel elsewhere": {setup: edit(func(s *profileTunnelState, _ *PreparedLeaseInfo) { s.namespace = "egresslab-lab-ffffffffffffffff" }),
			undo: edit(func(s *profileTunnelState, _ *PreparedLeaseInfo) { s.namespace = f.lab.Namespace }), code: CodeStateUncertain},
		"lease of another profile": {setup: edit(func(_ *profileTunnelState, p *PreparedLeaseInfo) { p.ProfileID = tunnelTestProfile }),
			undo: edit(func(_ *profileTunnelState, p *PreparedLeaseInfo) { p.ProfileID = f.lab.ProfileID }), code: CodeStateUncertain},
		"lease of another namespace": {
			setup: edit(func(_ *profileTunnelState, p *PreparedLeaseInfo) { p.Namespace = "egresslab-lab-ffffffffffffffff" }),
			undo:  edit(func(_ *profileTunnelState, p *PreparedLeaseInfo) { p.Namespace = f.lab.Namespace }), code: CodeStateUncertain},
		// What a CONNECT refuses is not reported as prepared.
		"lease of another generation": {
			setup: edit(func(_ *profileTunnelState, p *PreparedLeaseInfo) { p.TunnelGeneration = generation + "0" }),
			undo:  edit(func(_ *profileTunnelState, p *PreparedLeaseInfo) { p.TunnelGeneration = generation }), code: CodeStateUncertain},
		"contradicted generation": {setup: func() { state.candidateGenerationContradicted = true },
			undo: func() { state.candidateGenerationContradicted = false }, code: CodeStateUncertain},
		"malformed reservation": {setup: edit(func(_ *profileTunnelState, p *PreparedLeaseInfo) { p.ReservationID = "reservation_x" }),
			undo: edit(func(_ *profileTunnelState, p *PreparedLeaseInfo) { p.ReservationID = testLeaseReservation }),
			code: CodeStateUncertain},
		"no lab": {intent: withIntent(func(i *helperauth.Intent) { i.ProfileID = "profile_ffffffffffffffff" }),
			code: CodeLabNotFound},
		"another namespace": {intent: withIntent(func(i *helperauth.Intent) { i.Namespace = "egresslab-lab-ffffffffffffffff" }),
			code: CodeOwnershipMismatch},
		"another operation": {intent: withIntent(func(i *helperauth.Intent) { i.Operation = OpMultiProbeTarget }),
			code: CodeInvalidRequest},
		"invalid profile":   {intent: withIntent(func(i *helperauth.Intent) { i.ProfileID = "profile_x" }), code: CodeInvalidRequest},
		"invalid namespace": {intent: withIntent(func(i *helperauth.Intent) { i.Namespace = "../default" }), code: CodeInvalidRequest},
		"intent with a stage": {intent: withIntent(func(i *helperauth.Intent) { i.StageID = tunnelTestStage }),
			code: CodeInvalidRequest},
		"intent with a generation": {intent: withIntent(func(i *helperauth.Intent) { i.TunnelGeneration = ipcGenerationA }),
			code: CodeInvalidRequest},
		"intent with a reservation": {intent: withIntent(func(i *helperauth.Intent) { i.ReservationID = testLeaseReservation }),
			code: CodeInvalidRequest},
		"intent with a destination": {intent: withIntent(func(i *helperauth.Intent) { i.DestinationPort = 443 }),
			code: CodeInvalidRequest},
	} {
		callIntent, callCtx, labs := intent, ctx, f.labs
		if tt.intent.Operation != "" {
			callIntent = tt.intent
		}

		if tt.cancelled {
			callCtx = cancelled
		}

		if tt.waits {
			callCtx = waited()
		}

		if tt.nilLabs {
			labs = nil
		}

		if tt.setup != nil {
			tt.setup()
		}

		info, err := labs.readLeaseInfo(callCtx, &callIntent)

		if tt.undo != nil {
			tt.undo()
		}

		if labCode(err) != tt.code || info != (LeaseInfo{}) {
			t.Errorf("%s: %+v %v", name, info, err)
		}
	}

	if state.preparedLease != lease || backend.calls != calls || f.labs.labs.peek(f.lab.ProfileID).State != LabTunnelConfigured ||
		!f.labs.safety.allowsAuthorization() {
		t.Fatal("a refused lease read changed the helper")
	}

	if info := readLeaseInfoOf(t, f, f.lab); !info.Prepared || info.ReservationID != testLeaseReservation {
		t.Fatalf("lease after the refusals: %+v %v", info, f.labs.safety.creationBlocked())
	}
}

func TestReadLeaseInfoWaitsForTheGuard(t *testing.T) {
	f, _, req := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, req); err != nil {
		t.Fatal(err)
	}

	guard, acquired := f.labs.profileOps.tryAcquire(f.lab.ProfileID)
	if !acquired {
		t.Fatal("guard taken")
	}

	time.AfterFunc(150*time.Millisecond, func() { guard.release() })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	intent := leaseInfoIntent(f.lab)
	started := time.Now()

	info, err := f.labs.readLeaseInfo(ctx, &intent)
	if err != nil || !info.Prepared || info.ReservationID != testLeaseReservation {
		t.Fatalf("lease after the guard was let go: %+v %v", info, err)
	}

	if waited := time.Since(started); waited < 100*time.Millisecond {
		t.Fatalf("read while the guard was held, after %v", waited)
	}
}

func TestLeaseInfoResponseValidation(t *testing.T) {
	intent := helperauth.Intent{Operation: OpLeaseInfo, ProfileID: lifecycleProfile, Namespace: "egresslab-lab-0123456789abcdef"}
	req := Request{Version: Version, Operation: OpLeaseInfo, Intent: &intent}

	prepared := LeaseInfo{ProfileID: intent.ProfileID, Namespace: intent.Namespace, Prepared: true,
		AuthorityID: testLeaseAuthority, ReservationID: testLeaseReservation, Healthy: true}
	unprepared := LeaseInfo{ProfileID: intent.ProfileID, Namespace: intent.Namespace}

	ok := func(p *LeaseInfo) Response {
		return Response{Version: Version, Operation: OpLeaseInfo, OK: true, Lease: p}
	}

	for _, valid := range []LeaseInfo{prepared, unprepared} {
		if !validLeaseInfoResponse(req, ok(&valid)) {
			t.Fatalf("valid lease refused: %+v", valid)
		}
	}

	for name, bad := range map[string]LeaseInfo{
		"another profile":        {ProfileID: "profile_ffffffffffffffff", Namespace: intent.Namespace},
		"another namespace":      {ProfileID: intent.ProfileID, Namespace: "egresslab-lab-ffffffffffffffff"},
		"invalid profile":        {ProfileID: "profile_x", Namespace: intent.Namespace},
		"unprepared authority":   {ProfileID: intent.ProfileID, Namespace: intent.Namespace, AuthorityID: testLeaseAuthority},
		"unprepared reservation": {ProfileID: intent.ProfileID, Namespace: intent.Namespace, ReservationID: testLeaseReservation},
		"unprepared but healthy": {ProfileID: intent.ProfileID, Namespace: intent.Namespace, Healthy: true},
		"prepared without IDs":   {ProfileID: intent.ProfileID, Namespace: intent.Namespace, Prepared: true},
		"invalid authority": {ProfileID: intent.ProfileID, Namespace: intent.Namespace, Prepared: true,
			AuthorityID: "authority_x", ReservationID: testLeaseReservation},
		"invalid reservation": {ProfileID: intent.ProfileID, Namespace: intent.Namespace, Prepared: true,
			AuthorityID: testLeaseAuthority, ReservationID: "reservation_x"},
	} {
		if validLeaseInfoResponse(req, ok(&bad)) {
			t.Errorf("%s accepted", name)
		}
	}

	for _, bad := range []LeaseInfo{{ProfileID: "profile_x", Namespace: intent.Namespace},
		{ProfileID: intent.ProfileID, Namespace: "egresslab-lab-x"}} {
		if bad.valid() {
			t.Errorf("invalid identity accepted: %+v", bad)
		}
	}

	withCapability := req
	withCapability.Capability = &helperauth.SignedCapability{}

	extra := intent
	extra.AuthorityID = testLeaseAuthority

	for name, tt := range map[string]struct {
		req  Request
		resp Response
	}{
		"capability in the request":  {withCapability, ok(&prepared)},
		"lease fields in the intent": {Request{Version: Version, Operation: OpLeaseInfo, Intent: &extra}, ok(&prepared)},
		"success without lease":      {req, ok(nil)},
		"failure with lease": {req, Response{Version: Version, Operation: OpLeaseInfo, Code: CodeLabBusy,
			Lease: &prepared}},
		"unsolicited lease": {Request{Version: Version, Operation: OpPing},
			Response{Version: Version, Operation: OpPing, OK: true, Lease: &prepared}},
		"lease on a target": {Request{Version: Version, Operation: OpMultiProbeTarget, Intent: &intent},
			Response{Version: Version, Operation: OpMultiProbeTarget, OK: true, Lease: &prepared}},
		"lease on a preparation": {Request{Version: Version, Operation: helperauth.OpPrepareEgressLease},
			Response{Version: Version, Operation: helperauth.OpPrepareEgressLease, OK: true, Lease: &prepared}},
	} {
		if validLeaseInfoResponse(tt.req, tt.resp) {
			t.Errorf("%s accepted", name)
		}
	}

	legacy := Response{Version: Version, Code: CodeOperationDisabled, Lease: &prepared}
	if olderHelperDisabled(Request{Version: Version, Operation: helperauth.OpPermitMultiProbe}, legacy) {
		t.Fatal("legacy refusal with a lease accepted")
	}

	// Neither nonces nor times: nothing in it can be replayed or compared across clocks.
	raw, err := json.Marshal(prepared)
	if err != nil {
		t.Fatal(err)
	}

	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}

	keys := slices.Sorted(maps.Keys(fields))
	if !slices.Equal(keys, []string{"authority_id", "healthy", "namespace", "prepared", "profile_id", "reservation_id"}) {
		t.Fatalf("lease fields: %v", keys)
	}

	if d := operationResponseTimeout(OpLeaseInfo); d <= leaseInfoWait || d >= lifecycleResponseTimeout {
		t.Fatalf("a lease read answers within %v", d)
	}
}

func TestReadLeaseInfoClientRefusesBeforeDialing(t *testing.T) {
	for _, args := range [][2]string{{"profile_x", "egresslab-lab-0123456789abcdef"}, {lifecycleProfile, "../default"}} {
		if _, err := ReadLeaseInfo(context.Background(), "/nonexistent/helper.sock", args[0], args[1]); ErrorCode(err) !=
			CodeInvalidRequest {
			t.Errorf("%v: %v", args, err)
		}
	}
}
