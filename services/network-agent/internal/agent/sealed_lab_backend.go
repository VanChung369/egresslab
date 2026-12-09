package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

var ErrLabNotLoopbackOnly = errors.New("sealed lab must contain only a loopback interface")

// SealedLabBackend is the helper's narrow kernel API: it cannot attach a tunnel or open traffic.
type SealedLabBackend struct {
	manager     *NetNSLabManager
	firewall    *LabFirewall
	recovery    *LabRecovery
	kernelCheck func() error
	sysctlPath  string

	// labHeld, set by the managed tunnel backend, names what is still tracked in a lab: "a route",
	// "a tunnel", or "" for nothing.
	labHeld func(lab string) string
}

func NewSealedLabBackend() (*SealedLabBackend, error) {
	manager, err := NewNetNSLabManager()
	if err != nil {
		return nil, err
	}

	firewall, err := NewLabFirewall(manager)
	if err != nil {
		return nil, err
	}

	// Built on the backend's own manager, so the gate can tell this helper's labs from others.
	recovery, err := NewLabRecovery(manager)
	if err != nil {
		return nil, err
	}

	sysctlPath, err := findSystemBinary("sysctl")
	if err != nil {
		return nil, err
	}

	return &SealedLabBackend{
		manager:     manager,
		firewall:    firewall,
		recovery:    recovery,
		kernelCheck: CheckSealedLabKernel,
		sysctlPath:  sysctlPath,
	}, nil
}

func (b *SealedLabBackend) Create(ctx context.Context) (string, error) {
	return b.manager.Create(ctx)
}

func (b *SealedLabBackend) Seal(ctx context.Context, name string) error {
	if !labNamePattern.MatchString(name) {
		return errors.New("invalid lab namespace")
	}

	if err := b.requireOnlyLoopback(ctx, name); err != nil {
		return err
	}

	if err := b.firewall.Seal(ctx, name); err != nil {
		return err
	}

	b.manager.mu.Lock()
	defer b.manager.mu.Unlock()

	if err := b.requireOnlyLoopbackLocked(ctx, name); err != nil {
		return err
	}

	// IPv6 is disabled only once the firewall is sealed and matches the intended policy.
	if err := b.firewall.requireSealedPolicyLocked(ctx, name); err != nil {
		return err
	}

	return b.disableIPv6Locked(ctx, name, false)
}

// Verify only reads. It holds name's guard with the read lock, so other namespaces' operations go on.
func (b *SealedLabBackend) Verify(ctx context.Context, name string) error {
	if !labNamePattern.MatchString(name) {
		return errors.New("invalid lab namespace")
	}

	release, err := b.manager.lockProbeNamespace(ctx, name)
	if err != nil {
		return err
	}
	defer release()

	if err := b.requireOnlyLoopbackLocked(ctx, name); err != nil {
		return err
	}

	if err := b.firewall.requireSealedPolicyLocked(ctx, name); err != nil {
		return err
	}

	return b.verifyIPv6Locked(ctx, name, false)
}

func (b *SealedLabBackend) requireOnlyLoopback(ctx context.Context, name string) error {
	b.manager.mu.Lock()
	defer b.manager.mu.Unlock()

	return b.requireOnlyLoopbackLocked(ctx, name)
}

// requireOnlyLoopbackLocked accepts a lab or a hop namespace; the public methods name labs only.
// The caller must hold manager.mu.
func (b *SealedLabBackend) requireOnlyLoopbackLocked(ctx context.Context, name string) error {
	if !managedNamespace(name) {
		return errors.New("invalid lab namespace")
	}

	if _, owned := b.manager.owned[name]; !owned {
		return errors.New("namespace is not owned")
	}

	if err := b.manager.requireSameLocked(ctx, name, false); err != nil {
		return err
	}

	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	m := b.manager
	var output []byte
	var err error
	if m.listLinks != nil {
		output, err = m.listLinks(commandCtx, name, m.ids[name])
	} else {
		output, err = m.run(commandCtx, "-n", name, "-details", "-json", "link", "show")
	}

	if err != nil {
		return fmt.Errorf("%w: inspect kernel links: %w", ErrLabNotLoopbackOnly, err)
	}

	return validateLoopbackOnly(output)
}

func validateLoopbackOnly(data []byte) error {
	var links []struct {
		Name  string `json:"ifname"`
		Index int    `json:"ifindex"`
		Type  string `json:"link_type"`
	}

	if err := json.Unmarshal(data, &links); err != nil {
		return fmt.Errorf("%w: invalid link listing", ErrLabNotLoopbackOnly)
	}

	if len(links) != 1 || links[0].Name != "lo" || links[0].Index <= 0 || links[0].Type != "loopback" {
		return ErrLabNotLoopbackOnly
	}

	return nil
}

// Delete refuses a namespace holding any device besides lo, leaving it for recovery.
func (b *SealedLabBackend) Delete(ctx context.Context, name string) error {
	if !labNamePattern.MatchString(name) {
		return errors.New("invalid lab namespace")
	}

	b.manager.mu.Lock()
	defer b.manager.mu.Unlock()

	if b.labHeld != nil {
		if held := b.labHeld(name); held != "" {
			return fmt.Errorf("lab %s still has %s; clean it up first", name, held)
		}
	}

	return b.deleteSealedLocked(ctx, name)
}

// deleteSealedLocked deletes an owned lab or hop namespace holding only lo, or settles one already
// retiring. The caller must hold manager.mu exclusively.
func (b *SealedLabBackend) deleteSealedLocked(ctx context.Context, name string) error {
	if err := b.deleteNamespaceLocked(ctx, name); err != nil {
		return err
	}

	b.forgetFirewallLocked(name)

	return nil
}

// The caller must hold manager.mu exclusively.
func (b *SealedLabBackend) deleteNamespaceLocked(ctx context.Context, name string) error {
	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	unlock, err := b.manager.lockNameChanges(commandCtx)
	if err != nil {
		return err
	}
	defer unlock()

	if _, retiring := b.manager.retiring[name]; retiring {
		return b.manager.settleLocked(commandCtx, name)
	}

	if err := b.requireOnlyLoopbackLocked(ctx, name); err != nil {
		// "ip -n" also fails when the namespace lost its name outside the helper: it retires then.
		if _, owned := b.manager.owned[name]; !owned {
			return err
		}

		return b.manager.retireIfGoneLocked(commandCtx, name, err)
	}

	return b.manager.deleteLocked(commandCtx, name)
}

// The caller must hold manager.mu.
func (b *SealedLabBackend) forgetFirewallLocked(name string) {
	delete(b.firewall.sealed, name)
	delete(b.firewall.applied, name)
	delete(b.firewall.baseline, name)
	b.firewall.clearDrift(name)
}
