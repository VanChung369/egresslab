package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
)

const (
	// What wg-quick takes off the underlay's MTU: an outer IPv6 header at most, UDP, and WireGuard's
	// own header and tag.
	managedUnderlayOverhead = 80
	managedMinimumMTU       = 576
)

var ErrManagedUnderlayMTU = errors.New("managed tunnel underlay MTU unavailable")

// managedTunnelMTULocked is the MTU of a tunnel whose config names none, derived as wg-quick does:
// the MTU of the root route its encrypted packets take to the endpoint, or of that route's device,
// less the overhead, and never above managedDefaultMTU. With a larger MTU, a full-size packet no
// longer fits once encrypted: an underlay that loses fragments then drops every one of them while
// small packets pass. Read once, before any kernel change; a later change of the underlay is not
// followed. The caller must hold manager.mu.
func (b *ManagedTunnelBackend) managedTunnelMTULocked(ctx context.Context, endpoint netip.AddrPort, mark uint32) (int, error) {
	underlay, err := b.underlayMTULocked(ctx, endpoint, mark)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrManagedUnderlayMTU, err)
	}

	mtu := min(managedDefaultMTU, underlay-managedUnderlayOverhead)
	if mtu < managedMinimumMTU {
		return 0, fmt.Errorf("%w: underlay MTU %d is too small", ErrManagedUnderlayMTU, underlay)
	}

	return mtu, nil
}

// underlayMTULocked looks the route up as WireGuard's kernel socket (UID 0, UDP to the endpoint's
// port) with the tunnel's own fwmark will be routed. A route's own MTU, which includes a path MTU
// learnt for the endpoint, counts only up to its device's.
func (b *ManagedTunnelBackend) underlayMTULocked(ctx context.Context, endpoint netip.AddrPort, mark uint32) (int, error) {
	if !endpoint.Addr().Is4() || endpoint.Port() == 0 || mark == 0 {
		return 0, errors.New("invalid underlay lookup")
	}

	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	data, err := b.sealed.manager.run(commandCtx, "-4", "-json", "route", "get", endpoint.Addr().String(),
		"mark", fmt.Sprintf("0x%x", mark), "ipproto", "udp", "dport", strconv.Itoa(int(endpoint.Port())), "uid", "0")
	if err != nil {
		return 0, fmt.Errorf("route lookup: %w", err)
	}

	var routes []struct {
		Dev     string          `json:"dev"`
		Metrics json.RawMessage `json:"metrics"`
	}

	if err := json.Unmarshal(data, &routes); err != nil || len(routes) != 1 || routes[0].Dev == "" {
		return 0, errors.New("unreadable route lookup")
	}

	routeMTU, found, err := routeMetricMTU(routes[0].Metrics)
	if err != nil {
		return 0, err
	}

	data, err = b.sealed.manager.run(commandCtx, "-json", "link", "show", "dev", routes[0].Dev)
	if err != nil {
		return 0, fmt.Errorf("underlay device: %w", err)
	}

	var links []struct {
		Name string `json:"ifname"`
		MTU  int    `json:"mtu"`
	}

	if err := json.Unmarshal(data, &links); err != nil || len(links) != 1 || links[0].Name != routes[0].Dev ||
		links[0].MTU <= 0 {
		return 0, errors.New("unreadable underlay device")
	}

	if found {
		return min(routeMTU, links[0].MTU), nil
	}

	return links[0].MTU, nil
}

// routeMetricMTU reads a route's own mtu, which iproute2 prints as "metrics":[{"mtu":N}]. A form it
// does not know is refused, not taken for a route without one.
func routeMetricMTU(raw json.RawMessage) (int, bool, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return 0, false, nil
	}

	var metrics []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &metrics); err != nil {
		return 0, false, errors.New("unreadable route metrics")
	}

	for _, metric := range metrics {
		value, exists := metric["mtu"]
		if !exists {
			continue
		}

		var mtu int
		if err := json.Unmarshal(value, &mtu); err != nil || mtu <= 0 {
			return 0, false, errors.New("unreadable route MTU")
		}

		return mtu, true, nil
	}

	return 0, false, nil
}
