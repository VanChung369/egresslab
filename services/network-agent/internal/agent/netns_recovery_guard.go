package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

var (
	ErrRecoveryUnsafeLinks    = errors.New("recovery cannot prove the namespace contains only safe lab links")
	ErrRecoveryLiveTunnel     = fmt.Errorf("%w: WireGuard interface remains", ErrRecoveryUnsafeLinks)
	ErrRecoveryMarkerNotStale = errors.New("marker is not provably stale")
)

// requireRecoverableLinksLocked accepts only loopback and, in a lab, the known veth ends (ev-a, ev-b). Any
// WireGuard interface, even down, blocks automatic deletion: its encrypted socket may live in the root
// namespace, so a dead owner process is not enough to call it safe.
// The caller must hold r.manager.mu.
func (r *LabRecovery) requireRecoverableLinksLocked(ctx context.Context, namespace string, identity netnsIdentity) error {
	var data []byte
	var err error
	switch {
	case r.manager.listLinks != nil:
		commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
		defer cancel()
		data, err = r.manager.listLinks(commandCtx, namespace, identity)
	case r.env.inspectLinks != nil:
		data, err = r.env.inspectLinks(ctx, namespace)
	default:
		return fmt.Errorf("%w: link inspector unavailable", ErrRecoveryUnsafeLinks)
	}

	if err != nil {
		return fmt.Errorf("%w: read links: %w", ErrRecoveryUnsafeLinks, err)
	}

	var links []struct {
		Name     string `json:"ifname"`
		LinkInfo struct {
			Kind string `json:"info_kind"`
		} `json:"linkinfo"`
	}

	if err := json.Unmarshal(data, &links); err != nil || len(links) == 0 {
		return fmt.Errorf("%w: empty or malformed link listing", ErrRecoveryUnsafeLinks)
	}

	seen := make(map[string]bool)
	loopback := false

	for _, link := range links {
		if link.Name == "" || seen[link.Name] {
			return fmt.Errorf("%w: missing or duplicate interface", ErrRecoveryUnsafeLinks)
		}

		seen[link.Name] = true

		if link.Name == labWGInterface || link.LinkInfo.Kind == "wireguard" {
			return fmt.Errorf("%w: %s", ErrRecoveryLiveTunnel, link.Name)
		}

		switch link.Name {
		case "lo":
			loopback = true

		case labVethA, labVethB:
			if link.LinkInfo.Kind != "veth" || hopNamePattern.MatchString(namespace) {
				return fmt.Errorf("%w: %s is not a veth", ErrRecoveryUnsafeLinks, link.Name)
			}

		default:
			return fmt.Errorf("%w: unknown interface %s", ErrRecoveryUnsafeLinks, link.Name)
		}
	}

	if !loopback {
		return fmt.Errorf("%w: loopback not present", ErrRecoveryUnsafeLinks)
	}

	return nil
}

// removeStaleMarker re-checks staleness under the manager lock: no name, no live owner, and the
// namespace it records proven dead. The caller must not hold r.manager.mu.
func (r *LabRecovery) removeStaleMarker(ctx context.Context, name string) error {
	if !managedNamespace(name) {
		return fmt.Errorf("%w: invalid name", ErrRecoveryMarkerNotStale)
	}

	r.manager.mu.Lock()
	defer r.manager.mu.Unlock()

	unlock, err := r.manager.lockNameChanges(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	if _, owned := r.manager.owned[name]; owned {
		return fmt.Errorf("%w: owned by this session", ErrRecoveryMarkerNotStale)
	}

	exists, err := r.manager.exists(name)
	if err != nil {
		return fmt.Errorf("%w: inspect namespace: %w", ErrRecoveryMarkerNotStale, err)
	}

	if exists {
		return fmt.Errorf("%w: namespace exists", ErrRecoveryMarkerNotStale)
	}

	// Another cleanup may already have removed it.
	if _, found, err := r.manager.markers.read(name); err == nil && !found {
		return nil
	}

	present, err := r.env.listNamespaces()
	if err != nil {
		return fmt.Errorf("%w: list namespaces: %w", ErrRecoveryMarkerNotStale, err)
	}

	if item := r.namelessMarkerLocked(ctx, name, present); item.State != LabStateStaleMarker {
		return fmt.Errorf("%w: %s: %s", ErrRecoveryMarkerNotStale, item.State, item.Detail)
	}

	return r.manager.removeMarker(name)
}
