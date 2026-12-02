package helperipc

import (
	"context"
	"errors"
	"testing"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

// A recovery without a capability is an authorization refusal, like every other signed operation;
// one the helper is not configured for is unavailable.
func TestRecoveredGenerationRefusals(t *testing.T) {
	f, _, preparation := newPreparedLeaseFixture(t)

	revocation, err := helperauth.NewRevokeEgressLeaseIntent(*preparation.Intent)
	if err != nil {
		t.Fatal(err)
	}

	intent, err := helperauth.NewRecoverRetiredGenerationIntent(revocation, "helper_ffffffffffffffffffffffffffffffff")
	if err != nil {
		t.Fatal(err)
	}

	read := func(string, string, string, string) (string, string, error) {
		return "", "", errors.New("not reached")
	}

	req := f.mint(intent)
	unsigned := req
	unsigned.Capability = nil

	if _, err := recoverRetiredGeneration(context.Background(), unsigned, f.verifier, multiProbeTestRuntimeID,
		read); !errors.Is(err, errLabAuthorization) {
		t.Fatalf("an unsigned recovery: %v", err)
	}

	if _, err := recoverRetiredGeneration(context.Background(), req, f.verifier, multiProbeTestRuntimeID,
		nil); !errors.Is(err, errLabUnavailable) {
		t.Fatalf("a recovery without its reader: %v", err)
	}
}
