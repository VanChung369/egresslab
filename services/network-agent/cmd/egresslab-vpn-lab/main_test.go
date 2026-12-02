package main

import (
	"errors"
	"fmt"
	"testing"

	"github.com/VanChung369/egresslab/services/network-agent/internal/agent"
	"github.com/VanChung369/egresslab/services/network-agent/internal/labcli"
)

// An isolation failure that comes with an interruption still fails the run: Close clears only an
// interruption.
func TestIsolationFailureOutranksInterruption(t *testing.T) {
	isolation := fmt.Errorf("probe: %w", agent.ErrVPNIsolationNotVerified)

	for _, err := range []error{isolation, fmt.Errorf("step: %w", errors.Join(isolation, labcli.ErrInterrupted))} {
		cause := isolationFailure(err)

		if !errors.Is(cause, agent.ErrVPNIsolationNotVerified) || errors.Is(cause, labcli.ErrInterrupted) {
			t.Fatalf("isolation failure lost or cleared: %v", cause)
		}
	}
}
