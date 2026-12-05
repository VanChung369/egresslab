//go:build linux

package helperipc

import (
	"context"
	"net"
	"os"
	"testing"
	"time"
)

// A real Unix socket, framing and dispatcher; the kernel backend is the fake one.
func TestLeaseInfoIPC(t *testing.T) {
	ctx := context.Background()
	f, _, req := newPreparedLeaseFixture(t)
	socket := serveCandidateTest(t, f)

	resp, err := ReadLeaseInfo(ctx, socket, f.lab.ProfileID, f.lab.Namespace)
	if err != nil || resp.Lease == nil || resp.NetworkReady || resp.Operation != OpLeaseInfo ||
		*resp.Lease != (LeaseInfo{ProfileID: f.lab.ProfileID, Namespace: f.lab.Namespace}) {
		t.Fatalf("lease before the preparation: %+v %v", resp, err)
	}

	prepared, err := PrepareEgressLease(ctx, socket, f.lab.ProfileID, f.lab.Namespace, *req.Capability)
	if err != nil {
		t.Fatal(err)
	}

	resp, err = ReadLeaseInfo(ctx, socket, f.lab.ProfileID, f.lab.Namespace)
	if err != nil || resp.Lease == nil || resp.NetworkReady || !resp.Lease.Prepared || !resp.Lease.Healthy ||
		resp.Lease.ReservationID != prepared.PreparedLease.ReservationID ||
		resp.Lease.AuthorityID != prepared.PreparedLease.AuthorityID {
		t.Fatalf("prepared lease: %+v %v", resp, err)
	}

	if _, err := ReadLeaseInfo(ctx, socket, f.lab.ProfileID, "egresslab-lab-ffffffffffffffff"); ErrorCode(err) !=
		CodeOwnershipMismatch {
		t.Fatalf("another namespace: %v", err)
	}

	intent := leaseInfoIntent(f.lab)

	withCapability := rawRequest(t, socket, Request{Version: Version, Operation: OpLeaseInfo, Intent: &intent,
		Capability: req.Capability})
	if withCapability.OK || withCapability.Code != CodeInvalidRequest || withCapability.Lease != nil {
		t.Fatalf("a lease read took a capability: %+v", withCapability)
	}

	extra := intent
	extra.ReservationID = prepared.PreparedLease.ReservationID

	if raw := rawRequest(t, socket, Request{Version: Version, Operation: OpLeaseInfo, Intent: &extra}); raw.OK ||
		raw.Code != CodeInvalidRequest || raw.Lease != nil {
		t.Fatalf("a lease read named a reservation: %+v", raw)
	}

	if raw := rawRequest(t, socket, Request{Version: Version, Operation: OpLeaseInfo}); raw.OK || raw.Code != CodeInvalidRequest {
		t.Fatalf("a lease read without a lab: %+v", raw)
	}

	if _, err := DeleteSealedLab(ctx, socket, f.lab.ProfileID, f.lab.Namespace); err != nil {
		t.Fatal(err)
	}

	if _, err := ReadLeaseInfo(ctx, socket, f.lab.ProfileID, f.lab.Namespace); ErrorCode(err) != CodeLabNotFound {
		t.Fatalf("deleted lab: %v", err)
	}
}

// A traffic window holds the profile past the connection's first deadline: the read waits for it,
// up to leaseInfoWait.
func TestLeaseInfoIPCWaitsForTheProfile(t *testing.T) {
	for name, tc := range map[string]struct {
		wait, held time.Duration
		code       string
	}{
		"past the request deadline": {requestTimeout + 2*time.Second, requestTimeout + time.Second, ""},
		"past the wait":             {200 * time.Millisecond, time.Hour, CodeLabBusy},
	} {
		t.Run(name, func(t *testing.T) {
			wait := leaseInfoWait
			t.Cleanup(func() { leaseInfoWait = wait })
			leaseInfoWait = tc.wait

			f, _, _ := newPreparedLeaseFixture(t)
			socket := serveCandidateTest(t, f)

			release, ok := f.labs.tryLockProfileOperation(f.lab.ProfileID)
			if !ok {
				t.Fatal("profile guard taken")
			}

			timer := time.AfterFunc(tc.held, release)
			t.Cleanup(func() {
				if timer.Stop() {
					release()
				}
			})

			started := time.Now()

			resp, err := ReadLeaseInfo(context.Background(), socket, f.lab.ProfileID, f.lab.Namespace)
			if (tc.code == "" && (err != nil || resp.Lease == nil)) || (tc.code != "" && ErrorCode(err) != tc.code) {
				t.Fatalf("lease read: %+v %v", resp, err)
			}

			if waited := time.Since(started); waited < min(tc.wait, tc.held) {
				t.Fatalf("answered after %v", waited)
			}
		})
	}
}

func TestLeaseInfoIPCDisabledWithoutLifecycle(t *testing.T) {
	requireUnprivileged(t)

	socket := serveWith(t, func(ctx context.Context, listener *net.UnixListener) error {
		return ServeWith(ctx, listener, uint32(os.Getuid()), ServerOptions{})
	})

	intent := leaseInfoIntent(LabInfo{ProfileID: lifecycleProfile, Namespace: "egresslab-lab-0123456789abcdef"})

	raw := rawRequest(t, socket, Request{Version: Version, Operation: OpLeaseInfo, Intent: &intent})
	if raw.OK || raw.Code != CodeOperationDisabled || raw.Lease != nil || raw.Operation != OpLeaseInfo {
		t.Fatalf("lease read without the lifecycle: %+v", raw)
	}

	extra := intent
	extra.ProbeIPv4 = "9.9.9.9"

	if invalid := rawRequest(t, socket, Request{Version: Version, Operation: OpLeaseInfo, Intent: &extra}); invalid.Code !=
		CodeInvalidRequest {
		t.Fatalf("an invalid lease read: %+v", invalid)
	}

	unknown := rawRequest(t, socket, Request{Version: Version, Operation: "SomethingNew", Intent: &intent})
	if unknown.Code != raw.Code || unknown.Error != raw.Error {
		t.Fatalf("an unknown operation answers otherwise: %+v", unknown)
	}

	if _, err := ReadLeaseInfo(context.Background(), socket, intent.ProfileID, intent.Namespace); ErrorCode(err) !=
		CodeOperationDisabled {
		t.Fatalf("client: %v", err)
	}
}

func TestClientValidatesLeaseInfo(t *testing.T) {
	requireUnprivileged(t)

	ctx := context.Background()
	lab := LabInfo{ProfileID: lifecycleProfile, Namespace: "egresslab-lab-0123456789abcdef"}

	valid := LeaseInfo{ProfileID: lab.ProfileID, Namespace: lab.Namespace, Prepared: true, AuthorityID: testLeaseAuthority,
		ReservationID: testLeaseReservation, Healthy: true}
	foreign := valid
	foreign.ProfileID = tunnelTestProfile

	answer := func(lease *LeaseInfo) func(Request) Response {
		return func(r Request) Response {
			return Response{Version: Version, Operation: r.Operation, OK: true, Lease: lease}
		}
	}

	for name, tt := range map[string]struct {
		op   string
		resp func(Request) Response
		code string
	}{
		"valid lease":   {OpLeaseInfo, answer(&valid), ""},
		"foreign lease": {OpLeaseInfo, answer(&foreign), CodeInternal},
		"missing lease": {OpLeaseInfo, answer(nil), CodeInternal},
		"failure with lease": {OpLeaseInfo, func(r Request) Response {
			return Response{Version: Version, Operation: r.Operation, Code: CodeLabBusy, Error: "busy", Lease: &valid}
		}, CodeInternal},
		"unsolicited lease": {OpPing, answer(&valid), CodeInternal},
		"earlier helper": {OpLeaseInfo, func(r Request) Response {
			return Response{Version: Version, Operation: r.Operation, Code: CodeOperationDisabled, Error: "operation not enabled"}
		}, CodeOperationDisabled},
	} {
		socket := fakeHelper(t, tt.resp)

		var (
			response Response
			err      error
		)

		if tt.op == OpLeaseInfo {
			response, err = ReadLeaseInfo(ctx, socket, lab.ProfileID, lab.Namespace)
		} else {
			response, err = Call(ctx, socket, tt.op)
		}

		if (tt.code == "") != (err == nil) || (err != nil && (ErrorCode(err) != tt.code || response.Lease != nil)) {
			t.Errorf("%s: %+v %v", name, response, err)
		}
	}
}
