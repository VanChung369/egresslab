package agent

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
)

var ErrVPNIsolationNotVerified = errors.New("VPN egress isolation not verified")

// verifyProbeIsolation checks both the lab namespace's table and the host-side underlay table with
// wg0's fwmark: an accept in one nftables base chain does not bypass other base chains on the same
// hook, so neither boundary can stand in for the other.
func (l *VPNEgressLab) verifyProbeIsolation(ctx context.Context, namespace string) error {
	if err := l.firewall.Verify(ctx, namespace); err != nil {
		return fmt.Errorf("%w: namespace firewall: %w", ErrVPNIsolationNotVerified, err)
	}

	if err := l.VerifyUnderlay(ctx, namespace); err != nil {
		return fmt.Errorf("%w: WireGuard underlay: %w", ErrVPNIsolationNotVerified, err)
	}

	return nil
}

// ProbeVerified returns no IP unless both firewall boundaries match before and after the request. It
// is a before/after check, not continuous enforcement, and must not authorize a production proxy.
func (l *VPNEgressLab) ProbeVerified(
	ctx context.Context,
	namespace string,
	target EgressProbeTarget,
) (netip.Addr, error) {
	if l == nil || l.firewall == nil {
		return netip.Addr{}, fmt.Errorf("%w: uninitialized VPN lab", ErrVPNIsolationNotVerified)
	}

	if !labNamePattern.MatchString(namespace) {
		return netip.Addr{}, fmt.Errorf("%w: invalid lab namespace", ErrVPNIsolationNotVerified)
	}

	// The URL and the destination IP that nftables permits must name the same HTTPS endpoint.
	parsed, err := ParseEgressProbeURL(target.URL)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("%w: invalid probe target: %w", ErrVPNIsolationNotVerified, err)
	}

	if parsed.IP != target.IP {
		return netip.Addr{}, fmt.Errorf("%w: probe URL and permitted IP differ", ErrVPNIsolationNotVerified)
	}

	if err := l.verifyProbeIsolation(ctx, namespace); err != nil {
		return netip.Addr{}, err
	}

	observed, probeErr := l.Probe(ctx, namespace, target)

	// After the request, even if it failed, so drift during the probe is always seen.
	if err := l.verifyProbeIsolation(ctx, namespace); err != nil {
		return netip.Addr{}, err
	}

	if probeErr != nil {
		return netip.Addr{}, probeErr
	}

	return observed, nil
}
