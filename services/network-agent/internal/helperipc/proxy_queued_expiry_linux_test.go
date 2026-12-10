//go:build linux

package helperipc

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

func TestQueuedProxyRequestExpires(t *testing.T) {
	f, _, _, lease := newTrafficWindowFixture(t)

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	binding := profileProxyBinding(t, lease)
	k := proxyKeeper{verifier: f.verifier, runtimeID: multiProbeTestRuntimeID, uid: 1001}

	intent, err := helperauth.NewOpenProxyStreamIntent(binding, netip.MustParseAddrPort("93.184.216.34:443"))
	if err != nil {
		t.Fatal(err)
	}

	req := f.mintAt(intent, time.Now().Add(-helperauth.MaxTTL+time.Second))
	if err := consumeProxyRequest(req, f.verifier); err != nil {
		t.Fatalf("the capability was already expired on arrival: %v", err)
	}

	queued := &proxyRequest{ctx: context.Background(), req: req, result: make(chan proxyAdmission, 1)}
	fresh := profileProxyRequest(t, f, binding)

	plane := newPreparedTestPlane(t, state.preparedLease)
	plane.uid = 1001
	state.proxyPlane.Store(plane)

	if !plane.submit(queued) {
		t.Fatal("the request was not queued")
	}

	deadline := time.Now().Add(5 * time.Second)
	for f.verifier.Unexpired(*req.Capability) {
		if time.Now().After(deadline) {
			t.Fatal("the capability did not expire")
		}
		time.Sleep(50 * time.Millisecond)
	}

	f.labs.mu.Lock()
	defer f.labs.mu.Unlock()

	if _, err := f.labs.authorizeProxyRequestLocked(state, plane, queued.req, k); !errors.Is(err, errLabAuthorization) {
		t.Fatalf("a capability that expired in the queue was authorized to dial: %v", err)
	}

	if _, err := f.labs.authorizeProxyRequestLocked(state, plane, fresh.req, k); err != nil {
		t.Fatalf("a fresh request beside it was refused: %v", err)
	}
}
