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

// managedTunnelMTULocked derives the MTU as wg-quick does, when the config names none: the root route's
// MTU to the endpoint, or its device's, less the overhead, at most managedDefaultMTU. A larger MTU no
// longer fits a full-size packet once encrypted, and an underlay that loses fragments drops them all.
// Read once, before any kernel change.
// The caller must hold manager.mu.
func (b *ManagedTunnelBackend) managedTunnelMTULocked(ctx context.Context, endpoint netip.AddrPort, mark uint32) (int, error) {
	route, err := b.lookupUnderlayLocked(ctx, "", endpoint, mark)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrManagedUnderlayMTU, err)
	}

	return derivedTunnelMTU(route.mtu)
}

func derivedTunnelMTU(underlay int) (int, error) {
	mtu := min(managedDefaultMTU, underlay-managedUnderlayOverhead)
	if mtu < managedMinimumMTU {
		return 0, fmt.Errorf("%w: underlay MTU %d is too small", ErrManagedUnderlayMTU, underlay)
	}

	return mtu, nil
}

type underlayRoute struct {
	dev    string
	mtu    int        // the route's own MTU, at most its device's
	source netip.Addr // the lookup's prefsrc; invalid when it names none
}

// lookupUnderlayLocked looks the route up in namespace ("" for the VM namespace) as WireGuard's kernel
// socket (UID 0, UDP to the endpoint's port) with the tunnel's own fwmark will be routed. A route's own
// MTU, which includes a path MTU learnt for the endpoint, counts only up to its device's.
func (b *ManagedTunnelBackend) lookupUnderlayLocked(
	ctx context.Context,
	namespace string,
	endpoint netip.AddrPort,
	mark uint32,
) (underlayRoute, error) {
	if !endpoint.Addr().Is4() || endpoint.Port() == 0 || mark == 0 {
		return underlayRoute{}, errors.New("invalid underlay lookup")
	}

	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	run := func(args ...string) ([]byte, error) {
		if namespace != "" {
			args = append([]string{"-n", namespace}, args...)
		}

		return b.sealed.manager.run(commandCtx, args...)
	}

	data, err := run("-4", "-json", "route", "get", endpoint.Addr().String(),
		"mark", fmt.Sprintf("0x%x", mark), "ipproto", "udp", "dport", strconv.Itoa(int(endpoint.Port())), "uid", "0")
	if err != nil {
		return underlayRoute{}, fmt.Errorf("route lookup: %w", err)
	}

	route, routeMTU, err := parseRouteLookup(data)
	if err != nil {
		return underlayRoute{}, err
	}

	if data, err = run("-json", "link", "show", "dev", route.dev); err != nil {
		return underlayRoute{}, fmt.Errorf("underlay device: %w", err)
	}

	if route.mtu, err = parseDeviceMTU(data, route.dev); err != nil {
		return underlayRoute{}, err
	}

	if routeMTU > 0 {
		route.mtu = min(routeMTU, route.mtu)
	}

	return route, nil
}

// parseRouteLookup reads the one route's device and source, and its MTU metric, 0 when it has none.
func parseRouteLookup(data []byte) (underlayRoute, int, error) {
	var routes []struct {
		Dev     string          `json:"dev"`
		Prefsrc string          `json:"prefsrc"`
		Metrics json.RawMessage `json:"metrics"`
	}

	if err := json.Unmarshal(data, &routes); err != nil || len(routes) != 1 || routes[0].Dev == "" {
		return underlayRoute{}, 0, errors.New("unreadable route lookup")
	}

	routeMTU, _, err := routeMetricMTU(routes[0].Metrics)
	if err != nil {
		return underlayRoute{}, 0, err
	}

	route := underlayRoute{dev: routes[0].Dev}
	route.source, _ = netip.ParseAddr(routes[0].Prefsrc)

	return route, routeMTU, nil
}

func parseDeviceMTU(data []byte, dev string) (int, error) {
	var links []struct {
		Name string `json:"ifname"`
		MTU  int    `json:"mtu"`
	}

	if err := json.Unmarshal(data, &links); err != nil || len(links) != 1 || links[0].Name != dev || links[0].MTU <= 0 {
		return 0, errors.New("unreadable underlay device")
	}

	return links[0].MTU, nil
}

// routeMetricMTU reads "metrics":[{"mtu":N}]; a form it does not know is refused, not taken for none.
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
