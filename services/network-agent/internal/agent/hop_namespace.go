package agent

import (
	"context"
	"errors"
	"regexp"
	"strings"
)

// A hop namespace sits between the VM namespace and a double-hop route's lab and holds lo and the entry
// tunnel only (docs/ROUTE-TOPOLOGY.md). Its name is its lab's with "hop" for "lab": recovery pairs the
// two, and every check that names a lab (probes, traffic gate, proxy dial, IPC) refuses it by pattern.
const (
	labNamespacePrefix = "egresslab-lab-"
	hopNamespacePrefix = "egresslab-hop-"
)

var hopNamePattern = regexp.MustCompile(`^egresslab-hop-[0-9a-f]{16}$`)

var errHopNamespace = errors.New("invalid hop namespace")

// managedNamespace reports a name the helper creates, seals and deletes: a lab or a hop namespace.
func managedNamespace(name string) bool {
	return labNamePattern.MatchString(name) || hopNamePattern.MatchString(name)
}

func hopNamespaceFor(lab string) (string, error) {
	if !labNamePattern.MatchString(lab) {
		return "", errors.New("invalid lab namespace")
	}

	return hopNamespacePrefix + strings.TrimPrefix(lab, labNamespacePrefix), nil
}

// labOfHop returns the lab a hop namespace belongs to; ok is false for any other name.
func labOfHop(hop string) (string, bool) {
	if !hopNamePattern.MatchString(hop) {
		return "", false
	}

	return labNamespacePrefix + strings.TrimPrefix(hop, hopNamespacePrefix), true
}

// createHopLocked creates and seals the hop namespace of an owned lab: marker, namespace, lo only,
// the lab's sealed firewall, IPv6 off. A failure after the namespace exists deletes it when it can;
// otherwise it stays owned, for the caller's cleanup or recovery.
// The caller must hold manager.mu exclusively.
func (b *SealedLabBackend) createHopLocked(ctx context.Context, lab string) (string, error) {
	hop, err := hopNamespaceFor(lab)
	if err != nil {
		return "", err
	}

	if _, owned := b.manager.owned[lab]; !owned {
		return "", errors.New("the lab of a hop namespace must be owned")
	}

	if err := b.manager.createLocked(ctx, hop); err != nil {
		return "", err
	}

	// Each step of the rollback has its own timeout: the request's context may be what failed the seal.
	if err := b.sealHopLocked(ctx, hop); err != nil {
		return "", errors.Join(err, b.deleteHopLocked(context.WithoutCancel(ctx), hop))
	}

	return hop, nil
}

// The caller must hold manager.mu exclusively.
func (b *SealedLabBackend) sealHopLocked(ctx context.Context, hop string) error {
	if err := b.requireOnlyLoopbackLocked(ctx, hop); err != nil {
		return err
	}

	if err := b.firewall.sealLocked(ctx, hop, false); err != nil {
		return err
	}

	if err := b.firewall.requireSealedPolicyLocked(ctx, hop); err != nil {
		return err
	}

	return b.disableIPv6Locked(ctx, hop, false)
}

// verifyHopSealedLocked reads back a hop namespace before its entry tunnel exists.
// The caller must hold manager.mu.
func (b *SealedLabBackend) verifyHopSealedLocked(ctx context.Context, hop string) error {
	if !hopNamePattern.MatchString(hop) {
		return errHopNamespace
	}

	if err := b.requireOnlyLoopbackLocked(ctx, hop); err != nil {
		return err
	}

	if err := b.firewall.requireSealedPolicyLocked(ctx, hop); err != nil {
		return err
	}

	return b.verifyIPv6Locked(ctx, hop, false)
}

// deleteHopLocked refuses a hop namespace still holding a link besides lo, as a lab's Delete does.
// The caller must hold manager.mu exclusively.
func (b *SealedLabBackend) deleteHopLocked(ctx context.Context, hop string) error {
	if !hopNamePattern.MatchString(hop) {
		return errHopNamespace
	}

	return b.deleteSealedLocked(ctx, hop)
}
