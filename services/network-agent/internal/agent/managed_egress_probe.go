package agent

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"
)

// maxManagedHandshakeAge does not prove that the handshake happened for this particular request.
const maxManagedHandshakeAge = 180 * time.Second

var (
	ErrManagedProbeUnavailable = errors.New("managed probe runner unavailable")
	ErrManagedProbeFailed      = errors.New("managed egress probe failed")
	ErrManagedHandshake        = errors.New("recent WireGuard handshake not verified")

	// ErrManagedProbeNoAnswer: a source gave no usable answer and no claim about the egress: nothing
	// came back, or the verified host answered a service error (429, 5xx) or cut its reply short.
	ErrManagedProbeNoAnswer = errors.New("probe source gave no answer")

	// ErrManagedProbeSourceUnavailable: no answer, then the window closed, the worker gone and the
	// tunnel verified as staged. The attempt yields nothing and the tunnel stays.
	ErrManagedProbeSourceUnavailable = errors.New("probe source unavailable; tunnel unchanged")
)

// ManagedProbeObservation is not a lease and does not authorize any application traffic.
type ManagedProbeObservation struct {
	IPv4         netip.Addr `json:"ipv4"`
	ObservedAt   time.Time  `json:"observed_at"`
	HandshakeAt  time.Time  `json:"handshake_at"` // a route's older hop's
	Source       string     `json:"source"`
	NetworkReady bool       `json:"network_ready"`
}

// Nothing may share the probe window, and the worker must be gone once it closes.
// The caller must hold manager.mu.
func (b *ManagedTunnelBackend) requireIdleProbeNamespaceLocked(ctx context.Context, namespace string) error {
	if !labNamePattern.MatchString(namespace) {
		return ErrManagedProbeFailed
	}

	if _, owned := b.sealed.manager.owned[namespace]; !owned {
		return ErrManagedProbeFailed
	}

	busy, err := b.sealed.manager.hasProcessesLocked(ctx, namespace)
	if err != nil {
		return fmt.Errorf("%w: process inventory unavailable", ErrManagedProbeFailed)
	}

	if busy {
		return ErrNetNSBusy
	}

	return nil
}

// ProbeConfigured's caller must already have authorized the operation. Once the attempt starts, any
// failure faults and removes the tunnel and discards the result.
func (b *ManagedTunnelBackend) ProbeConfigured(
	ctx context.Context,
	namespace string,
) (observation ManagedProbeObservation, resultErr error) {
	release, err := b.sealed.manager.lockProbeNamespace(ctx, namespace)
	if err != nil {
		return ManagedProbeObservation{}, err
	}
	defer release()

	// Never on a multi-source backend, even if a single-source runner were set by mistake: its
	// evidence must not bypass the generation pin.
	if b.multiProbe != nil || b.vpn.probe == nil {
		return ManagedProbeObservation{}, ErrManagedProbeUnavailable
	}

	t := b.trackedTunnel(namespace)
	if t == nil {
		return ManagedProbeObservation{}, ErrNoManagedTunnel
	}

	if t.unusable() {
		return ManagedProbeObservation{}, ErrManagedTunnelUncertain
	}

	if err := ctx.Err(); err != nil {
		return ManagedProbeObservation{}, err
	}

	defer func() {
		if resultErr == nil {
			return
		}

		observation = ManagedProbeObservation{}
		t.faulted = true
		resultErr = errors.Join(ErrManagedProbeFailed, resultErr)

		if err := b.cleanupFailedProbe(t); err != nil {
			resultErr = errors.Join(resultErr, ErrManagedTunnelUncertain, err)
		}
	}()

	if err := b.verifyConfiguredLocked(ctx, t); err != nil {
		return ManagedProbeObservation{}, err
	}

	if err := b.requireIdleProbeNamespaceLocked(ctx, namespace); err != nil {
		return ManagedProbeObservation{}, err
	}

	var ip netip.Addr
	var observedAt time.Time

	err = b.sealed.firewall.withManagedProbeWindowLocked(ctx, namespace, func(probeCtx context.Context) error {
		body, err := b.vpn.probe(probeCtx, namespace, DefaultEgressProbeURL)
		if err != nil {
			return err
		}

		if len(body) > maxEgressProbeBytes {
			return ErrInvalidObservation
		}

		parsed, err := parseTraceIP(body)
		if err != nil {
			return err
		}

		if ip, err = parseCandidateIPv4(parsed.String()); err != nil {
			return err
		}

		observedAt = time.Now().UTC()

		return nil
	})
	if err != nil {
		return ManagedProbeObservation{}, err
	}

	// After the window: the worker has exited, and the sealed firewall and the whole tunnel are as staged.
	if err := b.requireIdleProbeNamespaceLocked(ctx, namespace); err != nil {
		return ManagedProbeObservation{}, err
	}

	if err := b.verifyConfiguredLocked(ctx, t); err != nil {
		return ManagedProbeObservation{}, err
	}

	read, err := b.readHandshakesLocked(ctx, t)
	if err != nil {
		return ManagedProbeObservation{}, err
	}

	handshake, err := oldestHandshake(read, time.Now())
	if err != nil {
		return ManagedProbeObservation{}, err
	}

	if err := b.requireExitCrossedEntryLocked(ctx, t); err != nil {
		return ManagedProbeObservation{}, err
	}

	if err := ctx.Err(); err != nil {
		return ManagedProbeObservation{}, err
	}

	return ManagedProbeObservation{
		IPv4:        ip,
		ObservedAt:  observedAt,
		HandshakeAt: handshake,
		Source:      "cloudflare_trace",
	}, nil
}
