package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"

	"github.com/VanChung369/egresslab/services/network-agent/internal/strictjson"
)

var ErrHopProbePolicy = errors.New("entry probe firewall policy not verified")

type hopProbePolicyState struct {
	permits hopPermitState
	probe   probeRuleHandles
}

// verifyHopProbePolicy reads a combined policy. Each chain contains the sealed baseline, its exit
// permit and its temporary probe permit in that order. This check grants no probe authorization.
func verifyHopProbePolicy(data []byte, permits hopPermits, destination netip.Addr, requireActive bool) (
	[]byte, hopProbePolicyState, error,
) {
	if !permits.valid() {
		return nil, hopProbePolicyState{}, ErrHopProbePolicy
	}
	if _, err := parseCandidateIPv4(destination.String()); err != nil {
		return nil, hopProbePolicyState{}, errors.Join(ErrHopProbePolicy, err)
	}
	if err := validateHopProbeRulesetDocument(data); err != nil {
		return nil, hopProbePolicyState{}, err
	}

	remaining, probe, err := stripTimedWindow(data, managedProbeSet, expectedProbeRules, func(raw []byte) error {
		return verifyManagedProbeSetFor(raw, requireActive, destination)
	})
	if err != nil {
		return nil, hopProbePolicyState{}, errors.Join(ErrHopProbePolicy, err)
	}
	sealed, hop, err := stripHopPermits(remaining, permits)
	if err != nil {
		return nil, hopProbePolicyState{}, errors.Join(ErrHopProbePolicy, err)
	}
	if err := verifySealedPolicy(sealed); err != nil {
		return nil, hopProbePolicyState{}, errors.Join(ErrHopProbePolicy, err)
	}

	seen := make(map[uint64]struct{}, 4)
	for _, handle := range [...]uint64{hop.input, hop.output, probe.input, probe.output} {
		if handle == 0 {
			return nil, hopProbePolicyState{}, ErrHopProbePolicy
		}
		if _, exists := seen[handle]; exists {
			return nil, hopProbePolicyState{}, fmt.Errorf("%w: duplicate rule handle", ErrHopProbePolicy)
		}
		seen[handle] = struct{}{}
	}
	return sealed, hopProbePolicyState{permits: hop, probe: probe}, nil
}

func validateHopProbeRulesetDocument(data []byte) error {
	if err := strictjson.RejectRepeatedKeys(data); err != nil {
		return errors.Join(ErrHopProbePolicy, err)
	}
	var doc struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := decodeProbeJSON(data, &doc); err != nil || len(doc.Nftables) == 0 {
		return ErrHopProbePolicy
	}
	return nil
}

// sameRules compares rule identities while allowing the exit permit's counter to change.
func (s hopProbePolicyState) sameRules(other hopProbePolicyState) bool {
	return s.permits.input == other.permits.input && s.permits.output == other.permits.output && s.probe == other.probe
}

// The caller holds manager.mu exclusively, or holds its read lock and the associated lab guard.
func (f *LabFirewall) requireHopProbePolicyLocked(
	ctx context.Context, hop string, permits hopPermits, destination netip.Addr, requireActive bool,
) (hopProbePolicyState, error) {
	if err := f.requireSessionHop(hop, permits); err != nil {
		return hopProbePolicyState{}, err
	}
	if f.isDrifted(hop) {
		return hopProbePolicyState{}, ErrFirewallDrift
	}
	if err := ctx.Err(); err != nil {
		return hopProbePolicyState{}, err
	}

	data, err := f.readRulesetLocked(ctx, hop)
	if err != nil {
		f.markDrifted(hop)
		return hopProbePolicyState{}, errors.Join(ErrFirewallDrift, err)
	}
	sealed, state, err := verifyHopProbePolicy(data, permits, destination, requireActive)
	if err == nil {
		err = f.requireBaselineRuleset(hop, sealed)
	}
	if err != nil {
		f.markDrifted(hop)
		return hopProbePolicyState{}, errors.Join(ErrFirewallDrift, err)
	}
	return state, nil
}
