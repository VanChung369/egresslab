package agent

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
)

// readClosedHopPolicyLocked verifies the ordinary hop policy without changing drift state.
func (f *LabFirewall) readClosedHopPolicyLocked(ctx context.Context, hop string, permits hopPermits) (hopPermitState, error) {
	if err := f.requireSessionHop(hop, permits); err != nil {
		return hopPermitState{}, err
	}
	data, err := f.readIdentifiedHopRulesetLocked(ctx, hop)
	if err != nil {
		return hopPermitState{}, err
	}
	return f.verifyClosedHopReadback(hop, data, permits)
}

func (f *LabFirewall) readIdentifiedHopRulesetLocked(ctx context.Context, hop string) ([]byte, error) {
	if err := f.manager.requireSameLocked(ctx, hop, true); err != nil {
		return nil, err
	}
	data, err := f.readRulesetLocked(ctx, hop)
	if err != nil {
		return nil, err
	}
	if err := f.manager.requireSameLocked(ctx, hop, true); err != nil {
		return nil, err
	}
	return data, nil
}

func (f *LabFirewall) verifyClosedHopReadback(hop string, data []byte, permits hopPermits) (hopPermitState, error) {
	if err := validateHopProbeRulesetDocument(data); err != nil {
		return hopPermitState{}, err
	}
	sealed, state, err := stripHopPermits(data, permits)
	if err != nil {
		return hopPermitState{}, err
	}
	if err := f.requireBaselineRuleset(hop, sealed); err != nil {
		return hopPermitState{}, err
	}
	return state, nil
}

func sameHopPermitHandles(a, b hopPermitState) bool {
	return a.input != 0 && a.output != 0 && a.input == b.input && a.output == b.output
}

func (f *LabFirewall) applyHopProbeRulesLocked(ctx context.Context, hop, script string) error {
	if err := f.manager.requireSameLocked(ctx, hop, true); err != nil {
		return err
	}
	if f.runHopProbe != nil {
		return applyLabNFT(ctx, f.runHopProbe, hop, script)
	}
	return f.apply(ctx, hop, script)
}

// closeHopProbeWindowLocked verifies the full readback before deleting any rules. The caller holds
// manager.mu exclusively, or its read lock and the associated lab guard.
func (f *LabFirewall) closeHopProbeWindowLocked(
	ctx context.Context, hop string, permits hopPermits, destination netip.Addr,
	original hopPermitState, opened hopProbePolicyState,
) error {
	if err := f.requireSessionHop(hop, permits); err != nil {
		return err
	}
	data, err := f.readIdentifiedHopRulesetLocked(ctx, hop)
	if err != nil {
		return err
	}
	// The opening transaction may have failed before it reached the kernel.
	if closed, err := f.verifyClosedHopReadback(hop, data, permits); err == nil {
		if !sameHopPermitHandles(original, closed) {
			return ErrHopProbePolicy
		}
		return nil
	}

	sealed, current, err := verifyHopProbePolicy(data, permits, destination, false)
	if err != nil {
		return err
	}
	if err := f.requireBaselineRuleset(hop, sealed); err != nil {
		return err
	}
	if !sameHopPermitHandles(original, current.permits) ||
		(opened.probe != (probeRuleHandles{}) && !opened.sameRules(current)) {
		return ErrHopProbePolicy
	}

	script := fmt.Sprintf("delete rule inet %[1]s input handle %[2]d\n"+
		"delete rule inet %[1]s output handle %[3]d\n"+
		"delete set inet %[1]s %[4]s\n",
		labNFTTable, current.probe.input, current.probe.output, managedProbeSet)
	applyErr := f.applyHopProbeRulesLocked(ctx, hop, script)

	// A reported transaction error can follow a successful commit. Confirm the actual state.
	closed, readErr := f.readClosedHopPolicyLocked(ctx, hop, permits)
	if readErr != nil {
		return errors.Join(applyErr, readErr)
	}
	if !sameHopPermitHandles(original, closed) {
		return errors.Join(applyErr, ErrHopProbePolicy)
	}
	return nil
}

// withHopProbeWindowLocked is only called by tests until the entry worker is reviewed. The caller
// holds manager.mu exclusively, or its read lock and the associated lab guard. The callback must
// honor its context and wait for any processes it starts before returning.
func (f *LabFirewall) withHopProbeWindowLocked(
	ctx context.Context, hop string, permits hopPermits, destination netip.Addr, probe func(context.Context) error,
) (resultErr error) {
	if probe == nil || !hopNamePattern.MatchString(hop) || !permits.valid() {
		return ErrHopProbePolicy
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.isDrifted(hop) {
		return ErrFirewallDrift
	}
	script, err := managedProbeRulesFor(destination)
	if err != nil {
		return err
	}
	original, err := f.readClosedHopPolicyLocked(ctx, hop, permits)
	if err != nil {
		f.markDrifted(hop)
		return errors.Join(ErrFirewallDrift, err)
	}
	if err := f.requireIdleHopProbeNamespaceLocked(ctx, hop); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	var opened hopProbePolicyState
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), probeCleanupTimeout)
		defer cancel()

		err := f.closeHopProbeWindowLocked(cleanupCtx, hop, permits, destination, original, opened)
		if err == nil {
			err = f.requireIdleHopProbeNamespaceLocked(cleanupCtx, hop)
		}
		if err != nil {
			f.markDrifted(hop)
			resultErr = errors.Join(resultErr, ErrProbeCleanup, err)
		}
		if resultErr == nil {
			resultErr = ctx.Err()
		}
	}()

	// Apply without recording the temporary rules in the session baseline.
	if err := f.applyHopProbeRulesLocked(ctx, hop, script); err != nil {
		return err
	}
	opened, err = f.requireHopProbePolicyLocked(ctx, hop, permits, destination, true)
	if err != nil {
		return err
	}
	if !sameHopPermitHandles(original, opened.permits) {
		f.markDrifted(hop)
		return ErrHopProbePolicy
	}
	if err := f.manager.requireSameLocked(ctx, hop, true); err != nil {
		return err
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeExecutionTimeout)
	defer cancel()
	if err := probeCtx.Err(); err != nil {
		return err
	}
	probeErr := probe(probeCtx)
	if err := probeCtx.Err(); err != nil {
		probeErr = errors.Join(probeErr, err)
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(probeErr, err)
	}
	if err := f.manager.requireSameLocked(ctx, hop, true); err != nil {
		return errors.Join(probeErr, err)
	}
	after, err := f.requireHopProbePolicyLocked(ctx, hop, permits, destination, true)
	if err != nil {
		return errors.Join(probeErr, err)
	}
	if !opened.sameRules(after) {
		f.markDrifted(hop)
		return errors.Join(probeErr, ErrHopProbePolicy)
	}
	return probeErr
}

func (f *LabFirewall) requireIdleHopProbeNamespaceLocked(ctx context.Context, hop string) error {
	if err := f.manager.requireSameLocked(ctx, hop, true); err != nil {
		return err
	}
	busy, err := f.manager.hasProcessesLocked(ctx, hop)
	if err != nil {
		return err
	}
	if busy {
		return ErrNetNSBusy
	}
	return f.manager.requireSameLocked(ctx, hop, true)
}
