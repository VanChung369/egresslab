package helperipc

import (
	"context"
	"testing"
	"time"
)

// The server's shutdown ends a topology operation's wait, although the operation's own context lives on.
func TestTopologyServerShutdownEndsWait(t *testing.T) {
	f, other := newTopologyFixture(t)
	holdTopologyReader(t, f.labs, f.lab.ProfileID)

	ctx, shutdown := context.WithCancel(context.Background())
	defer shutdown()

	result := make(chan Response, 1)

	go func() {
		result <- respond(ctx, existingLabRequest(OpDeleteLab, other), ServerOptions{Verifier: f.verifier, Labs: f.labs})
	}()

	waitTopologyTicket(t, f.labs, nil, anyTicket)
	shutdown()

	select {
	case resp := <-result:
		if resp.OK || resp.Code != CodeRuntimeUnavailable {
			t.Fatalf("waiting delete at shutdown: %+v", resp)
		}
	case <-time.After(topologyPrompt):
		t.Fatal("the shutdown did not end the wait")
	}

	if !topologyIdle(f.labs) || f.backend.deleted != 0 {
		t.Fatal("the shutdown left a ticket or deleted the lab")
	}
}
