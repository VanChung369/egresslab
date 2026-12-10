package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/VanChung369/egresslab/services/network-agent/internal/strictjson"
)

var ErrIPv6Isolation = errors.New("namespace IPv6 isolation not verified")

// Per-interface switches: conf/all says nothing about existing interfaces, so default (for links
// created or moved in later), lo and wg0 are each set and read on their own. disable_ipv6=1
// removes the interface's IPv6 addresses and routes and refuses new ones.
const (
	ipv6DefaultKey   = "net.ipv6.conf.default.disable_ipv6"
	ipv6LoopbackKey  = "net.ipv6.conf.lo.disable_ipv6"
	ipv6WireGuardKey = "net.ipv6.conf.wg0.disable_ipv6"
	ipv6MinimumMTU   = 1280
)

// runIPv6SysctlLocked runs sysctl only inside an owned lab or hop namespace, never in the VM namespace.
// The caller must hold manager.mu.
func (b *SealedLabBackend) runIPv6SysctlLocked(ctx context.Context, namespace string, args ...string) ([]byte, error) {
	if !managedNamespace(namespace) || b.sysctlPath == "" {
		return nil, ErrIPv6Isolation
	}

	if _, owned := b.manager.owned[namespace]; !owned {
		return nil, ErrIPv6Isolation
	}

	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	argv := append([]string{"netns", "exec", namespace, b.sysctlPath}, args...)

	output, err := b.manager.run(commandCtx, argv...)
	if err != nil {
		return nil, fmt.Errorf("%w: sysctl command failed: %w", ErrIPv6Isolation, err)
	}

	return output, nil
}

// disableIPv6Locked covers default and lo when sealing, or wg0 alone once the tunnel link is inside the
// lab, then reads every expected switch back.
// The caller must hold manager.mu.
func (b *SealedLabBackend) disableIPv6Locked(ctx context.Context, namespace string, withTunnel bool) error {
	keys := []string{ipv6DefaultKey, ipv6LoopbackKey}
	if withTunnel {
		keys = []string{ipv6WireGuardKey}
	}

	args := []string{"-q", "-w"}
	for _, key := range keys {
		args = append(args, key+"=1")
	}

	if _, err := b.runIPv6SysctlLocked(ctx, namespace, args...); err != nil {
		return err
	}

	return b.verifyIPv6Locked(ctx, namespace, withTunnel)
}

// verifyIPv6Locked only reads: drift is reported, never repaired.
// The caller must hold manager.mu.
func (b *SealedLabBackend) verifyIPv6Locked(ctx context.Context, namespace string, withTunnel bool) error {
	keys := []string{ipv6DefaultKey, ipv6LoopbackKey}
	if withTunnel {
		keys = append(keys, ipv6WireGuardKey)
	}

	output, err := b.runIPv6SysctlLocked(ctx, namespace, append([]string{"-n"}, keys...)...)
	if err != nil {
		return err
	}

	values := strings.Fields(string(output))
	if len(values) != len(keys) {
		return fmt.Errorf("%w: unexpected sysctl output", ErrIPv6Isolation)
	}

	for i, value := range values {
		if value != "1" {
			return fmt.Errorf("%w: %s is not 1", ErrIPv6Isolation, keys[i])
		}
	}

	return nil
}

// Linux removes a link's IPv6 configuration when its MTU drops below 1280, including the
// per-interface sysctl. For such a link, verify the installed MTU and the absence of IPv6
// state on wg0 directly. The namespace's default and loopback switches must still be disabled.
func (b *ManagedTunnelBackend) verifyManagedIPv6Locked(ctx context.Context, t *managedTunnel) error {
	if t.network.mtu >= ipv6MinimumMTU {
		return b.sealed.verifyIPv6Locked(ctx, t.namespace, true)
	}

	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	m := b.sealed.manager
	link, err := m.run(commandCtx, "-n", t.namespace, "-json", "link", "show", "dev", labWGInterface)
	if err != nil {
		return fmt.Errorf("%w: read tunnel MTU: %w", ErrIPv6Isolation, err)
	}
	mtu, err := parseDeviceMTU(link, labWGInterface)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrIPv6Isolation, err)
	}
	if mtu >= ipv6MinimumMTU {
		// An explicit lower MTU is applied after the pre-peer check. IPv6 must already be disabled.
		return b.sealed.verifyIPv6Locked(ctx, t.namespace, true)
	}
	if mtu != t.network.mtu {
		return fmt.Errorf("%w: unexpected tunnel MTU %d", ErrIPv6Isolation, mtu)
	}
	if err := b.sealed.verifyIPv6Locked(ctx, t.namespace, false); err != nil {
		return err
	}

	data, err := m.run(commandCtx, "-n", t.namespace, "-json", "-6", "netconf", "show")
	if err != nil {
		return fmt.Errorf("%w: read IPv6 interface configuration: %w", ErrIPv6Isolation, err)
	}
	if !ipv6ConfigHasOnlyLoopback(data) {
		return fmt.Errorf("%w: expected IPv6 configuration for loopback and namespace defaults only", ErrIPv6Isolation)
	}
	return nil
}

func ipv6ConfigHasOnlyLoopback(data []byte) bool {
	var entries []struct {
		Family    string `json:"family"`
		Interface string `json:"interface"`
	}
	if strictjson.RejectRepeatedKeys(data) != nil {
		return false
	}
	if err := json.Unmarshal(data, &entries); err != nil || len(entries) != 3 {
		return false
	}

	expected := map[string]bool{"all": true, "default": true, "lo": true}
	for _, entry := range entries {
		if entry.Family != "inet6" || !expected[entry.Interface] {
			return false
		}
		delete(expected, entry.Interface)
	}
	return true
}
