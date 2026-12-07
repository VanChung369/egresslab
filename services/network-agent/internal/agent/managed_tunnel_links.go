package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
)

// A managed tunnel link carries an alias (ifalias) naming its namespace and creation name, which the
// kernel keeps across the move into the namespace and the rename to wg0. The alias tells EgressLab's
// own links apart from others; it is not a defence against root.
type managedLink struct {
	Name     string `json:"ifname"`
	Index    int    `json:"ifindex"`
	Type     string `json:"link_type"`
	Alias    string `json:"ifalias"`
	LinkInfo struct {
		Kind string `json:"info_kind"`
	} `json:"linkinfo"`
}

type managedTunnel struct {
	namespace string
	rootName  string
	alias     string

	// Chosen before the first kernel change: the fwmark derived from rootName, and the root
	// underlay table named after the namespace.
	mark  uint32
	table string

	// One managed tunnel lifetime; a reconnect gets a new generation with no pin. Immutable.
	generation string

	// Set only by a complete multi-source verification of this generation. It is not a lease.
	// expectedIPv4, faulted and linkRemoved: the namespace's window guard with manager.mu's read
	// lock, or the write lock. Membership in tunnels and vpn.underlay: the write lock, or the read
	// lock with the namespace's guard and managedRecordsMu.
	expectedIPv4 netip.Addr

	peer    managedPeerPolicy
	network managedNetworkPolicy

	// The ifindex read right after "link add", in the namespace it created the link in: it attributes
	// the link, still under its own name, until its alias is set. 0 otherwise.
	index int

	// nil for a single-hop tunnel. A route's tunnels share its generation and the lab's guard.
	route *managedRoute

	// linkSeen: the link was found or reported created. deleteIssued: a removal ran "link del" for it in
	// deletedIn, so a link gone afterwards from that namespace's inventory was removed, not lost.
	// tableIssued: its underlay table's creation ran. indexUnread: the inventory after "link add" failed.
	linkSeen     bool
	deleteIssued bool
	deletedIn    string
	tableIssued  bool
	indexUnread  bool

	linkRemoved bool
	faulted     bool
}

// isExit: the exit tunnel of a route, whose link is created from the hop namespace into the lab.
func (t *managedTunnel) isExit() bool {
	return t.route != nil && t.route.exit == t
}

// createdIn is the namespace "link add" creates t's link in: the VM namespace, or the lab for an exit.
func (t *managedTunnel) createdIn() string {
	if t.isExit() {
		return t.namespace
	}

	return ""
}

// unusable: faulted or removed, or part of a route that is incomplete or has a hop faulted or removed.
func (t *managedTunnel) unusable() bool {
	if t.faulted || t.linkRemoved {
		return true
	}

	r := t.route

	return r != nil && (!r.complete || r.entry == nil || r.exit == nil ||
		r.entry.faulted || r.entry.linkRemoved || r.exit.faulted || r.exit.linkRemoved)
}

// owns: a WireGuard link under t's name or wg0 carrying t's alias or, under t's name in the namespace
// it was created in, no alias and the ifindex read right after its creation.
func (t *managedTunnel) owns(link managedLink, namespace string) bool {
	if link.LinkInfo.Kind != "wireguard" || link.Name != t.rootName && link.Name != labWGInterface {
		return false
	}

	return link.Alias == t.alias || link.Alias == "" && t.index != 0 && link.Index == t.index &&
		link.Name == t.rootName && namespace == t.createdIn()
}

type managedLinkLocation struct {
	namespace string // empty for the root namespace
	name      string
}

// The caller must hold manager.mu.
func (b *ManagedTunnelBackend) listLinksLocked(ctx context.Context, namespace string) ([]managedLink, error) {
	return b.sealed.manager.listKernelLinksLocked(ctx, namespace)
}

// The caller must hold manager.mu.
func (m *NetNSLabManager) listKernelLinksLocked(ctx context.Context, namespace string) ([]managedLink, error) {
	args := []string{"-details", "-json", "link", "show"}
	if namespace != "" {
		args = append([]string{"-n", namespace}, args...)
	}

	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	var data []byte
	var err error
	if namespace != "" && m.listLinks != nil {
		data, err = m.listLinks(commandCtx, namespace, m.ids[namespace])
	} else {
		data, err = m.run(commandCtx, args...)
	}

	if err != nil {
		return nil, fmt.Errorf("inspect kernel links: %w", err)
	}

	var links []managedLink
	if err := json.Unmarshal(data, &links); err != nil {
		return nil, fmt.Errorf("parse kernel links: %w", err)
	}

	if len(links) == 0 {
		return nil, errors.New("empty link inventory")
	}

	names := make(map[string]bool)
	indexes := make(map[int]bool)

	for _, link := range links {
		if link.Name == "" || link.Index <= 0 || names[link.Name] || indexes[link.Index] {
			return nil, errors.New("invalid or duplicate kernel link")
		}

		names[link.Name] = true
		indexes[link.Index] = true
	}

	return links, nil
}

// locateManagedTunnel returns nil when the link is in neither inventory, and an error for anything it
// cannot attribute. Unexpected devices are never adopted.
func locateManagedTunnel(outside, inside []managedLink, t *managedTunnel) (*managedLinkLocation, error) {
	var found *managedLinkLocation

	record := func(link managedLink, namespace string) error {
		if !t.owns(link, namespace) || found != nil {
			return errors.New("cannot establish tunnel ownership")
		}

		found = &managedLinkLocation{namespace: namespace, name: link.Name}

		return nil
	}

	for _, link := range outside {
		if link.Name != t.rootName && link.Alias != t.alias {
			continue
		}

		if link.Name != t.rootName {
			return nil, errors.New("unexpected root tunnel name")
		}

		if err := record(link, ""); err != nil {
			return nil, err
		}
	}

	loopback := false

	for _, link := range inside {
		if link.Name == "lo" {
			if link.Type != "loopback" || link.Alias == t.alias {
				return nil, errors.New("unexpected loopback identity")
			}

			loopback = true

			continue
		}

		if link.Name != labWGInterface && link.Name != t.rootName {
			return nil, fmt.Errorf("unexpected namespace device %s", link.Name)
		}

		if err := record(link, t.namespace); err != nil {
			return nil, err
		}
	}

	if !loopback {
		return nil, errors.New("namespace loopback missing")
	}

	return found, nil
}

// The caller must hold manager.mu.
func (b *ManagedTunnelBackend) locateLocked(ctx context.Context, t *managedTunnel) (*managedLinkLocation, error) {
	outside, err := b.listLinksLocked(ctx, "")
	if err != nil {
		return nil, err
	}

	inside, err := b.listLinksLocked(ctx, t.namespace)
	if err != nil {
		return nil, err
	}

	return locateManagedTunnel(outside, inside, t)
}
