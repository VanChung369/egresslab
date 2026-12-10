package agent

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/strictjson"
)

const (
	probeExecutionTimeout = 12 * time.Second
	probeCleanupTimeout   = 20 * time.Second
)

var ErrProbeCleanup = errors.New("managed probe cleanup not confirmed")

// The caller must hold manager.mu.
func (f *LabFirewall) readRulesetLocked(ctx context.Context, namespace string) ([]byte, error) {
	if f.list == nil {
		return nil, ErrProbePolicyDrift
	}

	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	data, err := f.list(commandCtx, namespace)
	if err == nil {
		err = strictjson.RejectRepeatedKeys(data)
	}

	return data, err
}

// closeProbeWindowForLocked removes, in one transaction, only destination's verified window and, when
// overlayUID is not 0, the monitor's overlay. The firewall is never rebuilt around a live tunnel.
// The caller must hold manager.mu.
func (f *LabFirewall) closeProbeWindowForLocked(ctx context.Context, namespace string, destination netip.Addr,
	overlayUID uint32) error {
	if _, err := parseCandidateIPv4(destination.String()); err != nil {
		return ErrProbePolicyDrift
	}

	data, err := f.readRulesetLocked(ctx, namespace)
	if err != nil {
		return err
	}

	// The opening transaction may have failed without changing anything.
	if verifySealedPolicy(data) == nil {
		return f.requireSealedPolicyLocked(ctx, namespace)
	}

	var script string

	if overlayUID == 0 {
		handles, err := verifyManagedProbePolicyFor(data, false, destination)
		if err != nil {
			return err
		}

		script = fmt.Sprintf("delete rule inet %[1]s input handle %[2]d\n"+
			"delete rule inet %[1]s output handle %[3]d\n"+
			"delete set inet %[1]s %[4]s\n",
			labNFTTable, handles.input, handles.output, managedProbeSet)
	} else {
		probe, traffic, err := verifyMonitorOverlay(data, overlayUID, destination, false, false)
		if err != nil {
			return err
		}

		script = fmt.Sprintf("delete rule inet %[1]s input handle %[2]d\n"+
			"delete rule inet %[1]s output handle %[3]d\n"+
			"delete rule inet %[1]s input handle %[4]d\n"+
			"delete rule inet %[1]s output handle %[5]d\n"+
			"delete set inet %[1]s %[6]s\n"+
			"delete set inet %[1]s %[7]s\n",
			labNFTTable, probe.input, probe.output, traffic.input, traffic.output, managedProbeSet, managedTrafficSet)
	}

	if err := f.apply(ctx, namespace, script); err != nil {
		return err
	}

	return f.requireSealedPolicyLocked(ctx, namespace)
}

func (f *LabFirewall) withManagedProbeWindowLocked(
	ctx context.Context,
	namespace string,
	probe func(context.Context) error,
) error {
	return f.withManagedProbeWindowForLocked(ctx, namespace, netip.MustParseAddr(managedProbeIP), probe)
}

// withManagedProbeWindowForLocked always closes the window with its own context. The window is never
// recorded as a session script or baseline, so a Reconcile cannot bring it back. An unconfirmed close
// marks the namespace drifted; the caller must then fault the tunnel, discard the result and open no
// further window. The caller must hold manager.mu, must have verified the tunnel and take
// destination only from trusted, authorized source policy; probe must not take manager.mu.
func (f *LabFirewall) withManagedProbeWindowForLocked(
	ctx context.Context,
	namespace string,
	destination netip.Addr,
	probe func(context.Context) error,
) error {
	return f.withMonitoredProbeWindowLocked(ctx, namespace, destination, nil, probe)
}

// withMonitoredProbeWindowLocked adds the monitor's overlay, if eligible as the window opens, in the
// same transaction. Its element expires after the gate's kernel timeout, which may pause the streams
// before the probe ends; it is never renewed within the window.
func (f *LabFirewall) withMonitoredProbeWindowLocked(
	ctx context.Context,
	namespace string,
	destination netip.Addr,
	overlay *MonitorTrafficOverlay,
	probe func(context.Context) error,
) (resultErr error) {
	if !labNamePattern.MatchString(namespace) || probe == nil {
		return ErrProbePolicyDrift
	}

	script, err := managedProbeRulesFor(destination)
	if err != nil {
		return err
	}

	if err := f.requireSealedPolicyLocked(ctx, namespace); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	var overlayUID uint32

	openCtx := ctx
	openDeadline := time.Time{}

	if overlay.eligible(time.Now()) {
		traffic, err := managedMonitorTrafficRules(overlay.UID)
		if err != nil {
			return err
		}

		script = traffic + script
		overlayUID = overlay.UID

		openDeadline = overlay.HealthUntil.Add(-trafficGateTTL - trafficGateCloseBudget)

		var cancelOpen context.CancelFunc

		openCtx, cancelOpen = context.WithDeadline(ctx, openDeadline)
		defer cancelOpen()
	}

	verify := func(data []byte, trafficActive bool) error {
		if overlayUID == 0 {
			_, err := verifyManagedProbePolicyFor(data, true, destination)
			return err
		}

		_, _, err := verifyMonitorOverlay(data, overlayUID, destination, true, trafficActive)

		return err
	}

	// Registered before the firewall is touched.
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), probeCleanupTimeout)
		defer cancel()

		if err := f.closeProbeWindowForLocked(cleanupCtx, namespace, destination, overlayUID); err != nil {
			f.markDrifted(namespace)
			resultErr = errors.Join(resultErr, ErrProbeCleanup, err)
		}
	}()

	// Not applyVerifiedLocked: that would record the permits as permanent session state.
	if err := f.apply(openCtx, namespace, script); err != nil {
		return err
	}

	before, err := f.readRulesetLocked(openCtx, namespace)
	if err != nil {
		return err
	}

	if err := verify(before, true); err != nil {
		return err
	}

	if overlayUID != 0 && (openCtx.Err() != nil || !time.Now().Before(openDeadline)) {
		return ErrTrafficGate
	}

	probeCtx, cancel := context.WithTimeout(ctx, probeExecutionTimeout)
	defer cancel()

	probeErr := probe(probeCtx)
	if err := probeCtx.Err(); err != nil {
		probeErr = errors.Join(probeErr, err)
	}

	// The probe window must still be exactly as opened, with time left, when the probe returns; the
	// overlay's element may have expired.
	after, err := f.readRulesetLocked(ctx, namespace)
	if err != nil {
		return errors.Join(probeErr, err)
	}

	return errors.Join(probeErr, verify(after, false))
}
