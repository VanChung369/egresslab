package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
)

const managedTunnelGenerationPrefix = "tunnelgen_"

var (
	ErrManagedStickyIPChanged          = errors.New("managed tunnel public IPv4 differs from its generation pin")
	ErrManagedTunnelGenerationMismatch = errors.New("managed tunnel generation mismatch")
)

// newManagedTunnelGeneration names one managed tunnel lifetime with 128 random bits. It is an
// identifier, not a secret: a reconnect of the same profile, namespace and config gets a new one.
func newManagedTunnelGeneration() (string, error) {
	var id [16]byte

	if _, err := rand.Read(id[:]); err != nil {
		return "", fmt.Errorf("create tunnel generation: %w", err)
	}

	return managedTunnelGenerationPrefix + hex.EncodeToString(id[:]), nil
}

// CurrentTunnelGeneration names the tracked, healthy tunnel of a multi-source backend in namespace.
// It is metadata, not proof of egress. It waits, without a deadline as before, for namespace's guard
// only: another namespace's operations never hold it back, and it answers no new busy error.
func (b *ManagedTunnelBackend) CurrentTunnelGeneration(namespace string) (string, error) {
	release, err := b.sealed.manager.lockProbeNamespace(context.Background(), namespace)
	if err != nil {
		return "", err
	}
	defer release()

	if b.multiProbe == nil || b.multiProbe.run == nil {
		return "", ErrManagedProbeUnavailable
	}

	t := b.trackedTunnel(namespace)
	if t == nil {
		return "", ErrNoManagedTunnel
	}

	if _, owned := b.sealed.manager.owned[namespace]; !owned || t.faulted || t.linkRemoved || t.generation == "" {
		return "", ErrManagedTunnelUncertain
	}

	return t.generation, nil
}

// acceptStickyConsensusLocked pins the generation's expected IPv4 at its first complete
// verification, and requires every later one to match it; the pin is never replaced. It takes
// only consensus from the current attempt on its namespace's tracked tunnel, and activates nothing.
// The caller must hold manager.mu, or its read lock with the namespace's window guard.
func (b *ManagedTunnelBackend) acceptStickyConsensusLocked(t *managedTunnel, consensus managedProbeConsensus) error {
	if t == nil || b.trackedTunnel(t.namespace) != t || t.generation == "" || t.faulted || t.linkRemoved {
		return ErrManagedTunnelUncertain
	}

	ip, err := parseCandidateIPv4(consensus.ipv4.String())
	if err != nil {
		return err
	}

	if consensus.observedAt.IsZero() ||
		len(consensus.sourceIDs) < minManagedProbeSources || len(consensus.sourceIDs) > maxManagedProbeSources {
		return ErrManagedProbeEvidenceIncomplete
	}

	if !t.expectedIPv4.IsValid() {
		t.expectedIPv4 = ip
		return nil
	}

	if t.expectedIPv4 != ip {
		return ErrManagedStickyIPChanged
	}

	return nil
}
